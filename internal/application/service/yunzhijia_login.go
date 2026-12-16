package service

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// 登录业务拒绝文案。均为中文、不含 ticket，也不区分账号是否存在。
const (
	yunzhijiaMsgInvalidTicket  = "登录凭证已失效，请从云之家重新打开"
	yunzhijiaMsgUpstream       = "云之家服务暂时不可用，请稍后再试"
	yunzhijiaMsgProvisioning   = "账号开通中，请明天再试"
	yunzhijiaMsgDuplicateName  = "在职员工存在同名，请联系管理员"
	yunzhijiaMsgAccountBlocked = "账号不可用，请联系管理员"
	yunzhijiaMsgConfig         = "系统暂不可用，请联系管理员"
)

// YunzhijiaLoginService 用云之家 ticket 换取员工姓名并完成免登录。
type YunzhijiaLoginService struct {
	cfg           *config.YunzhijiaSSOConfig
	client        yunzhijia.Client
	employeeRepo  interfaces.YunzhijiaEmployeeRepository
	provisioner   *YunzhijiaProvisioner
	userService   interfaces.UserService
	tenantService interfaces.TenantService
}

// NewYunzhijiaLoginService 构造登录服务。
func NewYunzhijiaLoginService(
	cfg *config.YunzhijiaSSOConfig,
	client yunzhijia.Client,
	employeeRepo interfaces.YunzhijiaEmployeeRepository,
	provisioner *YunzhijiaProvisioner,
	userService interfaces.UserService,
	tenantService interfaces.TenantService,
) *YunzhijiaLoginService {
	return &YunzhijiaLoginService{
		cfg:           cfg,
		client:        client,
		employeeRepo:  employeeRepo,
		provisioner:   provisioner,
		userService:   userService,
		tenantService: tenantService,
	}
}

// Login 校验配置 → 换名 → 姓名匹配 → 状态校验 → 开号/复用 → 签发 token。
//
// 业务拒绝返回 Success=false 的 LoginResponse 且 error=nil；状态校验
// （blocked / disabled_by_sync / 关联账号停用）全部发生在任何开号或
// 成员关系写入之前。
func (s *YunzhijiaLoginService) Login(
	ctx context.Context, ticket string,
) (*types.LoginResponse, error) {
	if s.cfg == nil || !s.cfg.Enabled {
		return yunzhijiaRejected(yunzhijiaMsgConfig), nil
	}
	if s.client == nil {
		return yunzhijiaRejected(yunzhijiaMsgConfig), nil
	}
	if err := s.cfg.Validate(); err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 登录配置非法: %v", err)
		return yunzhijiaRejected(yunzhijiaMsgConfig), nil
	}

	name, err := s.client.QueryUserName(ctx, ticket)
	if err != nil {
		if errors.Is(err, yunzhijia.ErrInvalidTicket) {
			return yunzhijiaRejected(yunzhijiaMsgInvalidTicket), nil
		}
		return yunzhijiaRejected(yunzhijiaMsgUpstream), nil
	}
	employees, err := s.employeeRepo.FindActiveByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(employees) == 0 {
		return yunzhijiaRejected(yunzhijiaMsgProvisioning), nil
	}
	if len(employees) > 1 {
		return yunzhijiaRejected(yunzhijiaMsgDuplicateName), nil
	}
	employee := employees[0]
	if employee.Blocked || employee.DisabledBySync {
		return yunzhijiaRejected(yunzhijiaMsgAccountBlocked), nil
	}

	// 目标空间必须在写任何账号数据之前确认存在，避免把员工开进错误空间。
	activeTenant, err := s.tenantService.GetTenantByID(ctx, employee.TenantID)
	if err != nil {
		return nil, err
	}

	// 已有账号先校验状态，停用/封禁的账号不得触发成员关系修复。
	var existingUser *types.User
	if employee.UserID != nil {
		user, userErr := s.userService.GetUserByID(ctx, *employee.UserID)
		if userErr != nil {
			return nil, userErr
		}
		if !user.IsActive {
			return yunzhijiaRejected(yunzhijiaMsgAccountBlocked), nil
		}
		existingUser = user
	}

	// C4：默认空间成员被暂停/软删时，登录必须先判状态再决定是否修复成员。
	// 否则 EnsureAccount 会先补成员（复活 suspended / 重建软删行），随后
	// 单租户会话看到的就是 active，等于绕过管理员移除操作。
	if existingUser != nil && s.defaultSpaceRestricted(ctx, existingUser.ID) {
		return s.restrictedSingleTenantLogin(ctx, existingUser)
	}

	user, err := s.provisioner.EnsureAccountForLogin(ctx, employee)
	if err != nil {
		return nil, err
	}
	if !user.IsActive {
		return yunzhijiaRejected(yunzhijiaMsgAccountBlocked), nil
	}

	// 单租户外壳：云之家入口与密码/OIDC 登录同口径，固定默认空间的
	// active_tenant / memberships / JWT；employee.TenantID 只在关闭时使用（A3）。
	if issuer, ok := s.userService.(singleTenantSessionIssuer); ok {
		tenant, memberships, accessToken, refreshToken, enabled, sessionErr := issuer.SingleTenantSession(ctx, user)
		if sessionErr != nil {
			return nil, sessionErr
		}
		if enabled {
			return yunzhijiaSessionResponse(user, tenant, memberships, accessToken, refreshToken), nil
		}
	}

	accessToken, refreshToken, err := s.userService.GenerateTokens(ctx, user)
	if err != nil {
		return nil, err
	}
	memberships := s.userService.BuildLoginMemberships(ctx, user, activeTenant)

	return yunzhijiaSessionResponse(user, activeTenant, memberships, accessToken, refreshToken), nil
}

// defaultSpaceRestricted 判断已有账号是否应在单租户登录中被限为受限会话。
// 外壳未接线/关闭或会员服务不提供该探测能力时返回 false，保持旧开号语义；
// 成员状态检查失败时按受限处理（fail-closed），避免复活被移除成员。
func (s *YunzhijiaLoginService) defaultSpaceRestricted(
	ctx context.Context,
	userID string,
) bool {
	gate, ok := s.userService.(defaultSpaceLoginGate)
	if !ok {
		return false
	}
	restricted, err := gate.defaultSpaceLoginRestricted(ctx, userID)
	if err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 默认空间成员状态检查失败，按受限处理: user=%s err=%v", userID, err)
		return true
	}
	return restricted
}

// restrictedSingleTenantLogin 跳过成员修复，直接用现有成员状态签发单租户
// 会话（受限时 ActiveTenant 为 nil、memberships 为空、JWT tenant=0）。
func (s *YunzhijiaLoginService) restrictedSingleTenantLogin(
	ctx context.Context,
	user *types.User,
) (*types.LoginResponse, error) {
	// 与 EnsureAccount 的复用闸门保持一致：员工标记缺失/已有密码时 fail-closed。
	if err := checkReusableEmployeeAccount(user); err != nil {
		return nil, err
	}
	issuer, ok := s.userService.(singleTenantSessionIssuer)
	if !ok {
		return nil, errors.New("yunzhijia: 单租户会话能力不可用")
	}
	tenant, memberships, accessToken, refreshToken, enabled, err := issuer.SingleTenantSession(ctx, user)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, errors.New("yunzhijia: 单租户会话未启用")
	}
	return yunzhijiaSessionResponse(user, tenant, memberships, accessToken, refreshToken), nil
}

// yunzhijiaSessionResponse 统一构造登录成功响应，避免两处重复能力投影。
func yunzhijiaSessionResponse(
	user *types.User,
	tenant *types.Tenant,
	memberships []types.Membership,
	accessToken string,
	refreshToken string,
) *types.LoginResponse {
	return &types.LoginResponse{
		Success:      true,
		User:         user,
		ActiveTenant: tenant,
		Memberships:  memberships,
		Token:        accessToken,
		RefreshToken: refreshToken,
		Capabilities: &types.LoginCapabilities{
			CanCreateTenant: false,
			AccessRevoked:   false,
		},
	}
}

// yunzhijiaRejected 构造业务拒绝响应（Success=false，无 token）。
func yunzhijiaRejected(message string) *types.LoginResponse {
	return &types.LoginResponse{Success: false, Message: message}
}
