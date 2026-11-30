package middleware

// P2 CP3 修复轮红阶段（A9 补充 + A11 守卫）：成员行存在但非 active
// （suspended / invited）时，认证中间件不得把它当作「没有成员行」处理：
// 既不能 fail-open Admin，也不能走孤儿空间自愈升 Owner。
//
// 仅在 RBAC=false 时验证，因为 RBAC=true 本来 fail-closed；等价于
// 「enable_rbac=false 也不得 fail-open」。空行的原 fail-open 语义保留
// （现有 TestResolveTenantRole_FailOpenAdminWhenRBACDisabled 锁住）。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func p2SeedMember(
	f *fakeMemberService,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	status types.TenantMemberStatus,
) {
	f.members[memberKey(userID, tenantID)] = &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status,
	}
}

func TestP2A9NonActiveMembershipDoesNotFailOpen(t *testing.T) {
	for _, status := range []types.TenantMemberStatus{
		types.TenantMemberStatusSuspended, types.TenantMemberStatusInvited,
	} {
		status := status
		t.Run(string(status), func(t *testing.T) {
			svc := newFakeMemberService()
			p2SeedMember(svc, "p2-user", 10024, types.TenantRoleViewer, status)
			user := &types.User{ID: "p2-user", TenantID: 10024}

			role, ok := resolveTenantRole(
				context.Background(), svc, user, 10024, false, cfgWithRBAC(false))
			require.False(t, ok,
				"RBAC=false 时，%s 成员行也不得 fail-open 获得可用角色（got role=%q）", status, role)
		})
	}

	t.Run("没有任何成员行时保留原 fail-open 语义", func(t *testing.T) {
		svc := newFakeMemberService()
		user := &types.User{ID: "p2-absent", TenantID: 20000}
		role, ok := resolveTenantRole(
			context.Background(), svc, user, 10024, false, cfgWithRBAC(false))
		require.True(t, ok)
		require.Equal(t, types.TenantRoleAdmin, role)
	})
}
