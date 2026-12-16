package service

// T25 追加端到端红阶段（task=fix_red_e2e）：覆盖 10022 被删后的真实业务后果。
//
// 场景：T16 已把 10022 的员工重归属到 10024（user_id 保留、10022 空间已不存在），
// 单租户开启、default=10024、tenant_hr 仍是生产值 10022。跑一轮同步后该员工
// 不得被重复建号，随后云之家登录必须成功并保持 10024 原有成员角色（不得降为
// viewer / 受限会话）。
//
// 现状预期红：同步在 validateTargetTenants 处报「目标空间 10022 不存在」。

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	t25E2EOpenID   = "openid-e2e-t25"
	t25E2EUserName = "占位员工甲"
	t25E2EUserID   = "user-e2e-t25"
	t25E2ETenant   = uint64(10024)
)

// t25E2EEmployeeRepo 复用 T03 员工替身的存储与查询，补同步/登录路径需要的
// 写接口；UpsertByOpenID 按接口契约保留本地字段（user_id/blocked/disabled_by_sync）。
type t25E2EEmployeeRepo struct {
	*yzjT03EmployeeRepo
}

func (r *t25E2EEmployeeRepo) UpsertByOpenID(
	_ context.Context, employee *types.YunzhijiaEmployee,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing := r.byOpenID[employee.OpenID]
	if existing == nil {
		r.byOpenID[employee.OpenID] = cloneYZJT03Employee(employee)
		return nil
	}
	existing.Name = employee.Name
	existing.Department = employee.Department
	existing.TenantID = employee.TenantID
	existing.Status = employee.Status
	existing.LastSyncedAt = employee.LastSyncedAt
	if employee.Mobile != nil {
		mobile := *employee.Mobile
		existing.Mobile = &mobile
	} else {
		existing.Mobile = nil
	}
	return nil
}

func (r *t25E2EEmployeeRepo) GetByUserID(
	_ context.Context, userID string,
) (*types.YunzhijiaEmployee, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, employee := range r.byOpenID {
		if employee.UserID != nil && *employee.UserID == userID {
			return cloneYZJT03Employee(employee), nil
		}
	}
	return nil, nil
}

func (r *t25E2EEmployeeRepo) ListByStatus(
	_ context.Context, status types.YunzhijiaEmployeeStatus,
) ([]*types.YunzhijiaEmployee, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*types.YunzhijiaEmployee
	for _, employee := range r.byOpenID {
		if employee.Status == status {
			out = append(out, cloneYZJT03Employee(employee))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenID < out[j].OpenID })
	return out, nil
}

func (r *t25E2EEmployeeRepo) ListBlocked(
	_ context.Context,
) ([]*types.YunzhijiaEmployee, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*types.YunzhijiaEmployee
	for _, employee := range r.byOpenID {
		if employee.Blocked {
			out = append(out, cloneYZJT03Employee(employee))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenID < out[j].OpenID })
	return out, nil
}

func (r *t25E2EEmployeeRepo) SetDisabledBySync(
	_ context.Context, openID string, disabled bool,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if employee := r.byOpenID[openID]; employee != nil {
		employee.DisabledBySync = disabled
	}
	return nil
}

func (r *t25E2EEmployeeRepo) MarkBlocked(
	_ context.Context, openID, blockedBy string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if employee := r.byOpenID[openID]; employee != nil {
		employee.Blocked = true
		employee.BlockedBy = &blockedBy
	}
	return nil
}

func (r *t25E2EEmployeeRepo) Unblock(_ context.Context, openID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if employee := r.byOpenID[openID]; employee != nil {
		employee.Blocked = false
		employee.BlockedAt = nil
		employee.BlockedBy = nil
		employee.UserID = nil
	}
	return nil
}

// t25E2ETenantService 在 T03 空间替身上补批量查询；缺失的空间不出现在 map 中，
// 与真实仓储语义一致，让 validateTargetTenants 走正常错误分支而不是 panic。
type t25E2ETenantService struct {
	*yzjT03TenantService
}

func (s *t25E2ETenantService) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	out := make(map[uint64]*types.Tenant, len(ids))
	for _, id := range ids {
		if tenant, ok := s.tenants[id]; ok {
			cp := *tenant
			out[id] = &cp
		}
	}
	return out, nil
}

// T25 E2E：同步不得重复建号；员工保持 10024 与 user_id；随后登录成功且角色不降级。
func TestT25E2ESyncThenLoginKeepsEmployeeAccountAndRole(t *testing.T) {
	ctx := context.Background()
	cfg := yzjT05Config(2, true)
	require.Equal(t, uint64(10024), cfg.TenantDefault)
	require.Equal(t, uint64(10022), cfg.TenantHR, "必须保留生产值 10022 才能暴露旧校验")

	shell := &yzjT10SingleTenant{enabled: true, defaultID: t25E2ETenant}
	employees := &t25E2EEmployeeRepo{yzjT03EmployeeRepo: newYZJT03EmployeeRepo(
		&types.YunzhijiaEmployee{
			OpenID:       t25E2EOpenID,
			Name:         t25E2EUserName,
			Department:   "人力资源部/招聘组",
			TenantID:     t25E2ETenant,
			UserID:       ptr(t25E2EUserID),
			Status:       types.YunzhijiaEmployeeStatusActive,
			LastSyncedAt: time.Now(),
		},
	)}
	users := newYZJT03UserRepo(&types.User{
		ID:           t25E2EUserID,
		Username:     "employee-e2e",
		Email:        "employee-e2e@yunzhijia.local",
		PasswordHash: "",
		TenantID:     t25E2ETenant,
		IsActive:     true,
		Preferences:  yzjT03EmployeePreferences(),
	})
	members := newYZJT03MemberService()
	_, err := members.AddMember(ctx, t25E2EUserID, t25E2ETenant, types.TenantRoleAdmin, nil)
	require.NoError(t, err)

	// 关键前置：10022 空间已不存在。
	tenants := &t25E2ETenantService{yzjT03TenantService: newYZJT03TenantService(t25E2ETenant)}
	tokens := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	remover := &yzjT03Remover{repo: users}

	userService := NewUserService(&config.Config{}, users, tokens, tenants, members, nil).(*userService)
	userService.WithSingleTenantService(shell)
	provisioner := NewYunzhijiaProvisioner(
		cfg, users, members, employees, remover,
	).WithSingleTenantService(shell)
	lifecycle := NewYunzhijiaLifecycle(cfg, provisioner, users, members, employees)

	syncClient := newYZJT05Client()
	syncClient.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 2, 1,
		yzjT05Employee(t25E2EOpenID, t25E2EUserName, "人力资源部/招聘组")))
	syncClient.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 2, 0))
	runs := &yzjT05RunRepo{}
	syncSvc := NewYunzhijiaSyncService(
		cfg, syncClient, employees, runs, lifecycle,
	).WithSingleTenantService(shell)
	syncSvc.WithTenantService(tenants)

	usersBefore := users.count()
	createdBefore := users.created()
	require.Equal(t, 1, usersBefore, "前置应只有原员工账号")

	run, err := syncSvc.Run(ctx, types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err, "单租户开启且默认空间存在时同步不得因 10022 不存在失败")
	require.NotNil(t, run)
	require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
	require.Zero(t, run.CreatedCount, "已有 user_id 的员工不得被重复开号")

	require.Equal(t, usersBefore, users.count(), "同步前后 users 行数必须不变")
	require.Equal(t, createdBefore, users.created(), "同步不得新建 users 行")
	sameUser, err := users.GetUserByID(ctx, t25E2EUserID)
	require.NoError(t, err)
	require.Equal(t, t25E2EUserID, sameUser.ID, "原 user_id 仍是同一人")

	employee, err := employees.GetByOpenID(ctx, t25E2EOpenID)
	require.NoError(t, err)
	require.NotNil(t, employee)
	require.Equal(t, t25E2ETenant, employee.TenantID, "同步后员工必须归属 10024")
	require.NotNil(t, employee.UserID)
	require.Equal(t, t25E2EUserID, *employee.UserID, "同步必须保留 user_id 关联")

	loginClient := &yzjT03Client{name: t25E2EUserName}
	login := NewYunzhijiaLoginService(
		cfg, loginClient, employees, provisioner, userService, tenants)
	resp, err := login.Login(ctx, "ticket-e2e-t25")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, "云之家登录必须成功，实际 message=%s", resp.Message)
	require.NotEmpty(t, resp.Token)
	require.NotNil(t, resp.ActiveTenant, "不得是受限/待审会话（ActiveTenant 为空）")
	require.Equal(t, t25E2ETenant, resp.ActiveTenant.ID)
	require.Equal(t, t25E2EUserID, resp.User.ID)

	member, err := members.GetMembership(ctx, t25E2EUserID, t25E2ETenant)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role, "同步/登录不得把原有角色降成 viewer")

	var membership *types.Membership
	for i := range resp.Memberships {
		if resp.Memberships[i].TenantID == t25E2ETenant {
			membership = &resp.Memberships[i]
			break
		}
	}
	require.NotNil(t, membership, "登录响应必须包含 10024 成员关系")
	require.Equal(t, types.TenantRoleAdmin, membership.Role)

	require.Equal(t, usersBefore, users.count(), "登录前后 users 行数必须不变")
}
