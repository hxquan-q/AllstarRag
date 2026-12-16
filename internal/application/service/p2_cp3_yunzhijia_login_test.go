package service

// P2 CP3 修复轮红阶段（A3）：云之家登录接入单租户外壳。
//
// enabled 时响应 active_tenant / memberships / JWT 的 tenant_id 必须统一固定
// 到默认空间 10024；enabled=false 时保持 employee.TenantID 原语义（守卫）。
// 用例复用 yunzhijia_t03_fakes_test.go 的员工/客户端替身，并补 GetTenantsByIDs
// 与 JoinDefaultSpace，避免修复路径因替身缺方法而假失败。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type p2YZJTenantService struct {
	*yzjT03TenantService
}

func (s *p2YZJTenantService) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	out := map[uint64]*types.Tenant{}
	for _, id := range ids {
		if t, ok := s.tenants[id]; ok {
			cp := *t
			out[id] = &cp
		}
	}
	return out, nil
}

type p2JoinMemberService struct {
	*yzjT03MemberService
}

func (m *p2JoinMemberService) JoinDefaultSpace(
	ctx context.Context, userID string, tenantID uint64, role types.TenantRole,
) (*types.TenantMember, error) {
	if row, err := m.GetMembership(ctx, userID, tenantID); err != nil || row != nil {
		return row, err
	}
	return m.AddMember(ctx, userID, tenantID, role, nil)
}

func newP2YZJLoginEnv(t *testing.T, enabled bool, employeeTenant uint64) *yzjT03Env {
	t.Helper()
	employee := yzjT03Employee("openid-p2-a3", "测试员工甲", employeeTenant)
	env := newYZJT03Env(yzjT03Config(), employee)
	env.client.name = employee.Name

	tenants := &p2YZJTenantService{yzjT03TenantService: env.tenants}
	members := &p2JoinMemberService{yzjT03MemberService: env.members}
	userSvc := NewUserService(&config.Config{Auth: &config.AuthConfig{}},
		env.users, env.tokens, tenants, members, nil)
	userSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: enabled})
	provisioner := NewYunzhijiaProvisioner(
		env.cfg, env.users, members, env.employees, env.remover)
	env.userService = userSvc
	env.provisioner = provisioner
	env.login = NewYunzhijiaLoginService(
		env.cfg, env.client, env.employees, provisioner, userSvc, tenants)
	return env
}

func TestP2A3YunzhijiaLoginPinsDefaultSpaceWhenEnabled(t *testing.T) {
	ctx := context.Background()

	t.Run("enabled：active_tenant/memberships/token 均固定 10024", func(t *testing.T) {
		env := newP2YZJLoginEnv(t, true, yzjT03TenantHR)
		resp, err := env.login.Login(ctx, "ticket-p2-a3-enabled")
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Success, resp.Message)
		require.NotNil(t, resp.ActiveTenant)
		require.Equal(t, p2DefaultTenant, resp.ActiveTenant.ID,
			"云之家 enabled 时 active_tenant 必须是默认空间，不能沿用 employee.TenantID")

		require.NotEmpty(t, resp.Memberships)
		require.Equal(t, []uint64{p2DefaultTenant}, p2MembershipTenants(resp.Memberships),
			"memberships 只应包含默认空间")
		require.Equal(t, p2DefaultTenant, p2TokenTenant(t, resp.Token),
			"JWT 租户必须与 active_tenant 一致")
	})

	t.Run("disabled：保持 employee.TenantID 原语义", func(t *testing.T) {
		env := newP2YZJLoginEnv(t, false, yzjT03TenantHR)
		resp, err := env.login.Login(ctx, "ticket-p2-a3-disabled")
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.NotNil(t, resp.ActiveTenant)
		require.Equal(t, yzjT03TenantHR, resp.ActiveTenant.ID)
		require.Equal(t, yzjT03TenantHR, p2TokenTenant(t, resp.Token))
		require.Equal(t, []uint64{yzjT03TenantHR}, p2MembershipTenants(resp.Memberships))
	})
}
