package handler

// P2 CP3 R6 A19 状态矩阵与放行守卫（由 p2_cp3_r6_a19_stale_home_test.go 拆分）。
//
// 场景与夹具说明见同目录 p2_cp3_r6_a19_stale_home_test.go（拒绝矩阵 + 共享
// helper）。本文件只放：
//   - active 成员 / 系统管理员 / 跨租户超管 / enabled=false / 通用 ACL 的
//     放行与拒绝守卫；
//   - invited / suspended / 软删 / 无行 × 旧 JWT / 伪造头的状态矩阵，断言
//     拒绝响应不回显默认空间 ID 或名称（不泄露 tenant 详情）。
//
// 用例名与断言保持不变；拆分仅为满足单文件 ≤500 行的约束。

import (
	"context"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// A19-3（守卫）：默认空间 active 成员，旧 JWT 与头路径都必须 200/10024。
func TestP2R6A19ActiveMemberBothRoutesAllowed(t *testing.T) {
	env := newP2R6A19Env(t, true, false, false)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-active", "p2-r6-a19-active@example.com",
		p2R4DefaultTenant, false, false)
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token))

	t.Run("old-jwt", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "")
		require.Equal(t, http.StatusOK, code, "active 成员旧 JWT 数据路由必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
	t.Run("header", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "10024")
		require.Equal(t, http.StatusOK, code, "active 成员头路径数据路由必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})

	data := p2R5A18Me(t, env, login.Token)
	require.NotNil(t, data["tenant"], "active 成员 /auth/me 必须带 tenant")
}

// A19-4（守卫）：系统管理员在成员行不可见时仍可访问默认空间。
func TestP2R6A19SystemAdminBypassRetained(t *testing.T) {
	env := newP2R6A19Env(t, true, false, false)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-sysadmin", "p2-r6-a19-sysadmin@example.com",
		p2R4DefaultTenant, true, false)
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token))
	p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

	t.Run("old-jwt", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "")
		require.Equal(t, http.StatusOK, code, "系统管理员旧 JWT 必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
	t.Run("header", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "10024")
		require.Equal(t, http.StatusOK, code, "系统管理员头路径必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
}

// A19-5（守卫）：跨租户超管（flag 开 + 属性真）仍可进入默认空间。
func TestP2R6A19CrossTenantSuperuserBypassRetained(t *testing.T) {
	env := newP2R6A19Env(t, true, false, true)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-cross", "p2-r6-a19-cross@example.com",
		p2R4OldTenant, false, true)
	// invited 行让登录保持受限会话，避免 auto-join 把用户变成默认空间 active。
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited)

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：默认空间 invited 行登录应是 tenant=0 受限会话")

	code, tenantID := p2R6A19Probe(t, env, login.Token, "10024")
	require.Equal(t, http.StatusOK, code, "跨租户超管头路径必须放行")
	require.Equal(t, p2R4DefaultTenant, tenantID)
}

// A19-6（守卫）：enabled=false 时保留 home 快捷放行的旧语义。
func TestP2R6A19DisabledShellHomeShortcutRetained(t *testing.T) {
	env := newP2R6A19Env(t, false, false, false)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-off", "p2-r6-a19-off@example.com",
		p2R4DefaultTenant, false, false)
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
		"enabled=false：登录保持 home 10024 旧语义")
	p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

	code, tenantID := p2R6A19Probe(t, env, login.Token, "")
	require.Equal(t, http.StatusOK, code,
		"enabled=false：home 快捷放行旧语义必须保留（当前 status=%d tenant=%d）", code, tenantID)
	require.Equal(t, p2R4DefaultTenant, tenantID)
}

// A19-7（守卫）：通用跨租户 ACL（非默认空间、无成员）仍拒绝，修复不得放宽。
func TestP2R6A19GenericCrossTenantACLStillRejected(t *testing.T) {
	env := newP2R6A19Env(t, true, false, false)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-acl", "p2-r6-a19-acl@example.com",
		p2R4OldTenant, false, false)

	// 单租户外壳登录可能把用户自动加入默认空间；这里只用 home=20000 的身份
	// 去访问无关的 30000，验证无成员时 IsTenantAccessible 仍拒绝。
	login := env.login(t, user.Email)
	code, tenantID := p2R6A19Probe(t, env, login.Token, "30000")
	require.Equal(t, http.StatusForbidden, code,
		"无成员访问无关空间必须 403（当前 status=%d tenant=%d）", code, tenantID)
}

// A19-8（守卫）：旧 JWT / X-Tenant-ID 头两条路径下，invited / suspended /
// 软删 / 无行均 403，且拒绝响应不回显默认空间 ID 或名称；active 成员两条
// 路径都 200。补 A20 状态矩阵与「响应不泄露 tenant 详情」的回归锁。
func TestP2R6A19StatusMatrixNoTenantLeak(t *testing.T) {
	const (
		defaultID   = "10024"
		defaultName = "tenant-10024"
	)
	statuses := []string{"invited", "suspended", "soft-deleted", "no-row"}

	mutateStatus := func(t *testing.T, env *p2R5A18Env, userID, status string) {
		t.Helper()
		switch status {
		case "invited":
			p2R6A19SetMemberStatus(t, env, userID, p2R4DefaultTenant,
				types.TenantMemberStatusInvited)
		case "suspended":
			p2R6A19SetMemberStatus(t, env, userID, p2R4DefaultTenant,
				types.TenantMemberStatusSuspended)
		case "soft-deleted":
			p2R6A19SoftDeleteMember(t, env, userID, p2R4DefaultTenant)
		case "no-row":
			p2R6A19HardDeleteMember(t, env, userID, p2R4DefaultTenant)
		default:
			t.Fatalf("未知状态 %q", status)
		}
	}

	assertNoTenantLeak := func(t *testing.T, body, label string) {
		t.Helper()
		require.NotEmpty(t, body, "%s：403 响应体不应为空（保证泄露断言非空跑）", label)
		require.NotContains(t, body, defaultID, "%s：拒绝响应不得回显默认空间 ID，body=%s", label, body)
		require.NotContains(t, body, defaultName, "%s：拒绝响应不得回显默认空间名称，body=%s", label, body)
	}

	for _, status := range statuses {
		t.Run("old-jwt/"+status, func(t *testing.T) {
			env := newP2R6A19Env(t, true, false, false)
			p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
			user := p2R6A19SeedUser(t, env, "p2-r6-a19-matrix-old",
				"p2-r6-a19-matrix-old@example.com", p2R4DefaultTenant, false, false)
			env.seedMember(t, user.ID, p2R4DefaultTenant,
				types.TenantRoleAdmin, types.TenantMemberStatusActive)

			login := env.login(t, user.Email)
			require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
				"前置：active 成员登录应签发旧 home 10024 JWT")

			mutateStatus(t, env, user.ID, status)

			code, body := p2R6A19ProbeRaw(t, env, login.Token, "")
			require.Equal(t, http.StatusForbidden, code,
				"%s：旧 JWT 数据路由必须 403，body=%s", status, body)
			assertNoTenantLeak(t, body, "old-jwt/"+status)
		})

		t.Run("header/"+status, func(t *testing.T) {
			env := newP2R6A19Env(t, true, false, false)
			p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
			userID := "p2-r6-a19-matrix-hdr-" + status
			user := p2R6A19SeedUser(t, env, userID, userID+"@example.com",
				p2R4DefaultTenant, false, false)

			// 先以非 active 成员/待接受邀请登录拿到 tenant=0 受限会话，
			// 再切到目标状态，覆盖「受限 JWT + 伪造 X-Tenant-ID」路径。
			if status == "no-row" {
				env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant,
					types.TenantRoleViewer, "p2-r6-a19-matrix-"+status)
			} else {
				env.seedMember(t, user.ID, p2R4DefaultTenant,
					types.TenantRoleViewer, types.TenantMemberStatusInvited)
			}
			login := env.login(t, user.Email)
			require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
				"%s：前置受限会话必须是 tenant=0", status)

			if status == "no-row" {
				require.NoError(t, env.db.Unscoped().
					Where("tenant_id = ? AND invitee_user_id = ?", p2R4DefaultTenant, user.ID).
					Delete(&types.TenantInvitation{}).Error)
				row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
				require.NoError(t, err)
				require.Nil(t, row, "前置：默认空间不得有成员行")
			} else {
				mutateStatus(t, env, user.ID, status)
			}

			code, body := p2R6A19ProbeRaw(t, env, login.Token, defaultID)
			require.Equal(t, http.StatusForbidden, code,
				"%s：头路径数据路由必须 403，body=%s", status, body)
			assertNoTenantLeak(t, body, "header/"+status)
		})
	}

	t.Run("active/old-jwt", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-matrix-active",
			"p2-r6-a19-matrix-active@example.com", p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		code, tenantID := p2R6A19Probe(t, env, login.Token, "")
		require.Equal(t, http.StatusOK, code, "active 成员旧 JWT 必须 200")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})

	t.Run("active/header", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-matrix-active-hdr",
			"p2-r6-a19-matrix-active-hdr@example.com", p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		code, tenantID := p2R6A19Probe(t, env, login.Token, defaultID)
		require.Equal(t, http.StatusOK, code, "active 成员头路径必须 200")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
}
