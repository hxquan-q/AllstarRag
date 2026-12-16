package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const (
	// yunzhijiaEmailDomain 是员工账号的合成邮箱后缀；邮箱本身只用于
	// users.email 唯一约束，不接收任何邮件。
	yunzhijiaEmailDomain = "yunzhijia.local"
	// yunzhijiaUsernameMaxRunes 对齐 users.username varchar(100)。
	yunzhijiaUsernameMaxRunes = 100
	// yunzhijiaUsernameSuffixRunes 是唯一化后缀取 open_id 的字符数。
	yunzhijiaUsernameSuffixRunes = 6
	// yunzhijiaCreateAttempts 是用户名唯一冲突时的最大尝试次数。
	yunzhijiaCreateAttempts = 3
)

// ErrYunzhijiaEmployeeMarkerMissing 表示员工已绑定的 users 行缺少员工标记。
//
// 员工标记是密码守卫与管理钩子的唯一判据（AC-7）；缺失时无法确认账号
// 保护仍然生效，开号流程必须 fail-closed：不补成员、不回填 user_id、
// 不写任何数据，由部署巡检/管理员按员工表回填标记后恢复。
var ErrYunzhijiaEmployeeMarkerMissing = errors.New(
	"yunzhijia: 关联账号缺少员工标记，拒绝复用")

// YunzhijiaProvisioner 负责“员工目录行 → 本地 viewer 账号”的开号与修复。
//
// 它只创建 users 行与目标空间的 viewer 成员关系，不建租户、不调
// Register/ProvisionOwnerSpace、不写密码。登录与后续同步共用。
type YunzhijiaProvisioner struct {
	userRepo      interfaces.UserRepository
	memberService interfaces.TenantMemberService
	employeeRepo  interfaces.YunzhijiaEmployeeRepository
	remover       interfaces.NewlyCreatedUserRemover
	// mu 串行化本进程内的开号。open_id 唯一索引仍负责跨实例冲突回读。
	mu sync.Mutex
	// singleTenant 只用于「登录路径」的默认空间受限判断（C4）；同步/手工
	// 路径不读取，保持 P3 语义。nil 时按关闭处理。
	singleTenant interfaces.SingleTenantService
}

// NewYunzhijiaProvisioner 构造开号服务。cfg 参数为红阶段锁定的
// 构造签名保留位，开号逻辑不读取它。
func NewYunzhijiaProvisioner(
	_ *config.YunzhijiaSSOConfig,
	userRepo interfaces.UserRepository,
	memberService interfaces.TenantMemberService,
	employeeRepo interfaces.YunzhijiaEmployeeRepository,
	remover interfaces.NewlyCreatedUserRemover,
) *YunzhijiaProvisioner {
	return &YunzhijiaProvisioner{
		userRepo:      userRepo,
		memberService: memberService,
		employeeRepo:  employeeRepo,
		remover:       remover,
	}
}

// WithSingleTenantService 注入单租户外壳开关（C4）。仅登录路径的成员修复
// 会读取它；同步/手工路径行为不变。
func (p *YunzhijiaProvisioner) WithSingleTenantService(
	svc interfaces.SingleTenantService,
) *YunzhijiaProvisioner {
	p.singleTenant = svc
	return p
}

// EnsureAccount 返回员工对应的可用本地账号，必要时创建。
//
//   - 已有 user_id：加载用户并补齐目标空间 viewer 成员关系；不改角色/密码。
//     用户不存在或已停用时直接返回（不写成员关系），由调用方拒绝登录。
//   - 无 user_id：创建 users 行 + viewer 成员关系 + 回填 user_id；
//     入组失败时回滚刚建的用户行。
//
// blocked / disabled_by_sync 的员工不进入开号。
func (p *YunzhijiaProvisioner) EnsureAccount(
	ctx context.Context, employee *types.YunzhijiaEmployee,
) (*types.User, error) {
	return p.ensureAccount(ctx, employee, false)
}

// EnsureAccountForLogin 是登录专用入口（C4）：外壳开启且默认空间成员非
// active（含软删）时跳过成员修复，避免把 suspended/软删行复活后再签完整
// 会话。新员工开号与关闭外壳语义保持不变。
func (p *YunzhijiaProvisioner) EnsureAccountForLogin(
	ctx context.Context, employee *types.YunzhijiaEmployee,
) (*types.User, error) {
	return p.ensureAccount(ctx, employee, true)
}

func (p *YunzhijiaProvisioner) ensureAccount(
	ctx context.Context, employee *types.YunzhijiaEmployee, loginPath bool,
) (*types.User, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if employee.Blocked || employee.DisabledBySync {
		return nil, fmt.Errorf("yunzhijia: 员工 %s 不可开号", employee.OpenID)
	}
	if employee.UserID != nil {
		return p.ensureExistingAccount(ctx, employee, loginPath)
	}
	return p.ensureNewAccount(ctx, employee, loginPath)
}

// ensureExistingAccount 复用已有账号，只在账号可用时补成员关系。
func (p *YunzhijiaProvisioner) ensureExistingAccount(
	ctx context.Context, employee *types.YunzhijiaEmployee, loginPath bool,
) (*types.User, error) {
	user, err := p.userRepo.GetUserByID(ctx, *employee.UserID)
	if err != nil {
		return nil, err
	}
	// 先确认标记与密码闸，再决定是否修复/复用；任何一项失败都零写入。
	if err := checkReusableEmployeeAccount(user); err != nil {
		return nil, err
	}
	// 账号已停用时不得做任何修复写入，由登录侧 fail-closed 拒绝。
	if !user.IsActive {
		return user, nil
	}
	if loginPath {
		restricted, deferred := p.loginDefaultSpaceHandoff(ctx, user.ID, employee.TenantID)
		if restricted || deferred {
			return user, nil
		}
	}
	if err := p.ensureViewerMembership(ctx, user.ID, employee.TenantID); err != nil {
		return nil, err
	}
	return user, nil
}

// ensureNewAccount 创建新账号、入组并回填 user_id。
func (p *YunzhijiaProvisioner) ensureNewAccount(
	ctx context.Context, employee *types.YunzhijiaEmployee, loginPath bool,
) (*types.User, error) {
	email := fmt.Sprintf("yzj_%s@%s", employee.OpenID, yunzhijiaEmailDomain)

	// 先按合成邮箱回读：同一 open_id 的并发调用已在别处建号时直接复用，
	// 避免重复触发唯一冲突。仓储查不到时返回 ErrUserNotFound。
	existing, err := p.userRepo.GetUserByEmail(ctx, email)
	if err != nil && !isUserLookupNotFound(err) {
		return nil, err
	}
	if existing != nil {
		return p.reuseExistingAccount(ctx, existing, employee, loginPath)
	}

	isEmployee := true
	user := &types.User{
		ID:                  uuid.New().String(),
		Username:            yunzhijiaUsername(employee.Name, employee.OpenID, 1),
		Email:               email,
		PasswordHash:        "",
		TenantID:            employee.TenantID,
		IsActive:            true,
		IsSystemAdmin:       false,
		CanAccessAllTenants: false,
		// 员工标记只由服务端写入：前端据此隐藏改密入口（AC-7），密码守卫
		// 与封禁/删除钩子也只看这一标记，是员工身份的唯一判据；复用/收编
		// 已有账号时必须先确认标记存在（fail-closed）。
		Preferences: types.UserPreferences{YunzhijiaEmployee: &isEmployee},
	}
	if err := p.createWithUniqueUsername(ctx, user, employee); err != nil {
		// 并发 race 的另一种表现：创建失败但邮箱行已存在。
		if raceUser, readErr := p.userRepo.GetUserByEmail(ctx, email); readErr == nil {
			return p.reuseExistingAccount(ctx, raceUser, employee, loginPath)
		}
		return nil, err
	}

	if err := p.ensureViewerMembership(ctx, user.ID, employee.TenantID); err != nil {
		p.rollbackNewUser(ctx, user.ID)
		return nil, err
	}
	// SetUserID 失败时保留账号与成员关系：AddMember 已成功，回滚用户会
	// 留下指向不存在用户的成员行；下次登录按邮箱回读并重试回填。
	if err := p.employeeRepo.SetUserID(ctx, employee.OpenID, user.ID); err != nil {
		return nil, err
	}
	return user, nil
}

// reuseExistingAccount 复用按合成邮箱命中的账号：停用时原样返回（不写
// 成员关系，由登录侧拒绝），否则补齐成员关系并回填 user_id。
//
// 复用前先过统一闸门：必须有员工标记、且不得设置过密码。合成邮箱可被
// 猜到，注册模式开放时有人可能抢先用它注册；把有密码的账号拉进员工空间
// 会绕过 AC-15「不按邮箱匹配已有密码账号」。命中时按开号失败返回。
func (p *YunzhijiaProvisioner) reuseExistingAccount(
	ctx context.Context, user *types.User, employee *types.YunzhijiaEmployee, loginPath bool,
) (*types.User, error) {
	if err := checkReusableEmployeeAccount(user); err != nil {
		return nil, err
	}
	if !user.IsActive {
		return user, nil
	}
	// C4：登录路径先判默认空间成员，非 active（含软删）时不再补齐/复活成员。
	if loginPath {
		restricted, deferred := p.loginDefaultSpaceHandoff(ctx, user.ID, employee.TenantID)
		if restricted {
			return user, nil
		}
		if deferred {
			// M1：成员行交给 ensureDefaultSpaceMembership 补写（系统管理员
			// owner/admin / pending 受限 / 普通员工 viewer），但仍要回填员工绑定。
			if err := p.employeeRepo.SetUserID(ctx, employee.OpenID, user.ID); err != nil {
				return nil, err
			}
			return user, nil
		}
	}
	if err := p.ensureViewerMembership(ctx, user.ID, employee.TenantID); err != nil {
		return nil, err
	}
	if err := p.employeeRepo.SetUserID(ctx, employee.OpenID, user.ID); err != nil {
		return nil, err
	}
	return user, nil
}

// loginDefaultSpaceRestricted 判断登录路径下该用户是否应在默认空间受限。
// 外壳未接线/关闭或会员服务缺失时返回 false（保持原开号语义）；
// 成员查询失败时按受限处理（fail-closed），避免复活被移除成员。
func (p *YunzhijiaProvisioner) loginDefaultSpaceRestricted(
	ctx context.Context,
	userID string,
) bool {
	restricted, _ := p.loginDefaultSpaceHandoff(ctx, userID, 0)
	return restricted
}

// loginDefaultSpaceHandoff 判断登录路径是否应跳过本包的遗留 viewer 写入：
//   - restricted=true：默认空间已有非 active（含软删）成员行，直接签受限会话；
//   - deferred=true：尚无成员行且员工目标空间就是默认空间，写入交给
//     ensureDefaultSpaceMembership，由它决定系统管理员 owner/admin（无
//     owner → owner，有 owner → admin；refresh 不新建行，只提升已有 active
//     admin，云之家同一判定）、pending 邀请受限或普通员工 viewer（R12-R3
//     M1）。先写 viewer 会抢在这些分支之前把成员激活。
//
// 普通多空间路径（外壳关闭/未接线、员工目标空间非默认空间）两者皆 false，
// 调用方继续按 employee.TenantID 补 viewer，行为不变。
func (p *YunzhijiaProvisioner) loginDefaultSpaceHandoff(
	ctx context.Context,
	userID string,
	employeeTenantID uint64,
) (restricted, deferred bool) {
	member, applicable, err := p.loginDefaultSpaceMembership(ctx, userID)
	if !applicable {
		return false, false
	}
	if err != nil {
		logger.Warnf(ctx,
			"[Yunzhijia] 登录默认空间成员查询失败，按受限处理: user=%s err=%v", userID, err)
		return true, false
	}
	if member != nil {
		return member.DeletedAt.Valid || member.Status != types.TenantMemberStatusActive, false
	}
	return false, employeeTenantID != 0 && employeeTenantID == p.singleTenant.DefaultTenantID()
}

// loginDefaultSpaceMembership 读取登录路径下的默认空间成员行（含软删）。
// applicable=false 表示外壳未接线/关闭或默认空间未配置，调用方保持旧语义。
func (p *YunzhijiaProvisioner) loginDefaultSpaceMembership(
	ctx context.Context,
	userID string,
) (member *types.TenantMember, applicable bool, err error) {
	if p.singleTenant == nil || !p.singleTenant.IsEnabled() || p.memberService == nil {
		return nil, false, nil
	}
	tenantID := p.singleTenant.DefaultTenantID()
	if tenantID == 0 {
		return nil, false, nil
	}
	if reader, ok := p.memberService.(defaultSpaceMembershipReader); ok {
		member, err = reader.getMembershipIncludingDeleted(ctx, userID, tenantID)
	} else {
		member, err = p.memberService.GetMembership(ctx, userID, tenantID)
	}
	return member, true, err
}

// checkReusableEmployeeAccount 是复用已有 users 行前的统一闸门：
// 先确认员工标记（AC-7 唯一判据），再拒绝有密码的账号（L3）。
// 任一失败时调用方必须零写入，由登录/同步按错误暴露。
func checkReusableEmployeeAccount(user *types.User) error {
	if !isYunzhijiaEmployeeUser(user) {
		return fmt.Errorf("%w（user_id=%s）", ErrYunzhijiaEmployeeMarkerMissing, user.ID)
	}
	if user.PasswordHash != "" {
		return fmt.Errorf("yunzhijia: 账号 %s 已设置密码，拒绝收编", user.ID)
	}
	return nil
}

// createWithUniqueUsername 插入用户；用户名冲突时追加 open_id 短后缀重试。
func (p *YunzhijiaProvisioner) createWithUniqueUsername(
	ctx context.Context, user *types.User, employee *types.YunzhijiaEmployee,
) error {
	var lastErr error
	for attempt := 1; attempt <= yunzhijiaCreateAttempts; attempt++ {
		user.Username = yunzhijiaUsername(employee.Name, employee.OpenID, attempt)
		lastErr = p.userRepo.CreateUser(ctx, user)
		if lastErr == nil {
			return nil
		}
		if !isUniqueViolation(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

// ensureViewerMembership 确保用户是目标空间的 viewer；已有 active 成员
// 关系时不改角色。suspended 等非 active 行交给 AddMember：其内部会走
// ReactivateSuspended 恢复，不能把「有行」误当成「已补齐」（AC-6/AC-10）。
// 并发插入冲突视为成功（另一路已完成入组）。
func (p *YunzhijiaProvisioner) ensureViewerMembership(
	ctx context.Context, userID string, tenantID uint64,
) error {
	member, err := p.memberService.GetMembership(ctx, userID, tenantID)
	if err != nil {
		return err
	}
	if member != nil && member.Status == types.TenantMemberStatusActive {
		return nil
	}
	_, err = p.memberService.AddMember(ctx, userID, tenantID, types.TenantRoleViewer, nil)
	if err == nil {
		return nil
	}
	if isMembershipConflict(err) {
		return nil
	}
	return err
}

// rollbackNewUser 删除刚创建、尚未产生成员关系的用户行，避免占用
// 邮箱/用户名唯一索引。回滚失败只记日志，不覆盖原始入组错误。
func (p *YunzhijiaProvisioner) rollbackNewUser(ctx context.Context, userID string) {
	if err := p.remover.RemoveNewlyCreatedUser(ctx, userID); err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 新建用户回滚失败: %v", err)
	}
}

// NewYunzhijiaUserRemover 返回基于 users 仓储的工作实现。
func NewYunzhijiaUserRemover(
	userRepo interfaces.UserRepository,
) interfaces.NewlyCreatedUserRemover {
	return &yunzhijiaUserRemover{userRepo: userRepo}
}

type yunzhijiaUserRemover struct {
	userRepo interfaces.UserRepository
}

// RemoveNewlyCreatedUser 物理删除刚建的用户行。仓储刻意没把 HardDeleteUser
// 放进宽接口，这里按可选能力探测。
func (r *yunzhijiaUserRemover) RemoveNewlyCreatedUser(ctx context.Context, userID string) error {
	hardDeleter, ok := r.userRepo.(interface {
		HardDeleteUser(ctx context.Context, id string) error
	})
	if !ok {
		return errors.New("yunzhijia: 用户仓储不支持物理删除，无法回滚")
	}
	return hardDeleter.HardDeleteUser(ctx, userID)
}

// yunzhijiaUsername 生成员工用户名：姓名；冲突时追加 open_id 前 6 位，
// 仍冲突时追加尝试序号；整体不超过 users.username 列宽。
func yunzhijiaUsername(name, openID string, attempt int) string {
	base := strings.TrimSpace(name)
	if base == "" {
		base = "云之家员工"
	}
	if attempt <= 1 {
		return clampYunzhijiaUsername(base, "")
	}
	suffix := openID
	if len(suffix) > yunzhijiaUsernameSuffixRunes {
		suffix = suffix[:yunzhijiaUsernameSuffixRunes]
	}
	if attempt > 2 {
		return clampYunzhijiaUsername(base, fmt.Sprintf("-%s-%d", suffix, attempt))
	}
	return clampYunzhijiaUsername(base, "-"+suffix)
}

// clampYunzhijiaUsername 把姓名截到能容纳后缀的长度。
func clampYunzhijiaUsername(base, suffix string) string {
	limit := yunzhijiaUsernameMaxRunes - utf8.RuneCountInString(suffix)
	runes := []rune(base)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes) + suffix
}

// isMembershipConflict 识别“成员关系已存在”的并发冲突。
func isMembershipConflict(err error) bool {
	return errors.Is(err, ErrMembershipAlreadyExists)
}
