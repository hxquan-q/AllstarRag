package service

// P2 T08 票级验收（服务层，非 TDD，A10 拆分）：登录固定默认空间 /
// GenerateTokens 固定默认空间。复用同包替身与常量。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestT08LoginFixedToDefaultSpace(t *testing.T) {
	ctx := context.Background()

	t.Run("已在 10024：memberships 只含 10024，旧成员关系保留", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "both@example.com", nil)
		env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.NotNil(t, resp.ActiveTenant)
		require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1)
		require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
		require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role, "已有角色不能被降级")
		require.NotEmpty(t, resp.Token)
		join, _, _ := env.members.counts()
		require.Zero(t, join, "已有 10024 成员关系时不得重复加入")
		require.NotNil(t, env.members.get(user.ID, t08OtherTenant), "旧成员关系必须保留")
	})

	t.Run("只在其他空间：自动加入 10024 viewer，旧成员关系保留且幂等", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "other-only@example.com", nil)
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1)
		require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
		require.Equal(t, types.TenantRoleViewer, resp.Memberships[0].Role)
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
		require.NotNil(t, env.members.get(user.ID, t08OtherTenant), "旧空间成员关系不得删除")
		join, _, _ := env.members.counts()
		require.Equal(t, 1, join)

		// 第二次登录：幂等，不再补成员。
		_, err = env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		join, _, _ = env.members.counts()
		require.Equal(t, 1, join, "登录自动加入必须幂等")
	})

	t.Run("10024 已有 suspended 行：不复活，memberships 为空", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "suspended@example.com", nil)
		env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusSuspended)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Empty(t, resp.Memberships, "被移除的账号不得通过登录重新获得默认空间")
		join, _, _ := env.members.counts()
		require.Zero(t, join, "不得为 suspended 行补成员")
		require.Equal(t, types.TenantMemberStatusSuspended,
			env.members.get(user.ID, t08DefaultTenant).Status, "suspended 状态不得被改写")
	})

	t.Run("系统管理员：保留跨空间能力，memberships 仍只 10024", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "sysadmin@example.com", func(u *types.User) {
			u.IsSystemAdmin = true
			u.CanAccessAllTenants = true
		})
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1, "系统管理员的 memberships 也只展示 10024")
		require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
		require.True(t, resp.User.CanAccessAllTenants, "跨空间能力位必须保留")
		require.True(t, resp.User.IsSystemAdmin)
	})

	t.Run("开关关闭恢复上游：登录落在原空间，不自动加入", func(t *testing.T) {
		env := newT08Env(false)
		user := env.seedUser(t, "legacy@example.com", nil)
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Equal(t, t08OtherTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1)
		require.Equal(t, t08OtherTenant, resp.Memberships[0].TenantID)
		join, _, _ := env.members.counts()
		require.Zero(t, join, "关闭外壳后不得自动加入 10024")
		require.Nil(t, env.members.get(user.ID, t08DefaultTenant))
	})
}

// ---------------------------------------------------------------------------
// 3. 刷新/重新签发路径固定 10024（AC-4 的一部分）
// ---------------------------------------------------------------------------

func TestT08GenerateTokensFixedToDefaultSpaceWhenEnabled(t *testing.T) {
	ctx := context.Background()
	env := newT08Env(true)
	user := env.seedUser(t, "refresh@example.com", nil)
	env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

	_, _, err := env.svc.GenerateTokens(ctx, user)
	require.NoError(t, err)

	// 通过 Login 模拟 refresh 解析路径更直接；这里断言解析函数固定 10024。
	svc := env.svc.(*userService)
	require.Equal(t, t08DefaultTenant, svc.resolveLoginTenantID(ctx, user),
		"刷新/重新签发必须固定默认空间")
}
