package service

// P2 CP3 R2 红阶段（A4 软删+active 共存、A6 开关收口）。
//
// 红灯来源（R1）：
//   - A4：GetIncludingDeleted 用 Unscoped().First 取主键升序第一条；「移出 →
//     重新加入」会留下旧的软删行与新的 active 行，旧行 ID 更小，登录取到软删
//     行后误判为受限会话。
//   - A6：邀请接受的「非 home active 按邀请角色升级」没有按 single_tenant 开关
//     收口；enabled=false 时改写了旧幂等语义。同时登录自动补 viewer 会把
//     home 回填成 10024，导致非 home 判定失效、邀请 admin 被静默丢弃；且
//     允许把非 home admin 反向降级为 viewer。
//
// 这些用例只用真实 SQLite 仓储 + 真实 service；实现未修时必然失败。
// 外壳开关通过可选的 WithSingleTenantService 注入（未接线即未修，红灯）。

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2R2WireSingleTenant 用反射调用可选的 WithSingleTenantService setter。
// 之所以用反射：各服务的 setter 返回类型可能不同，红阶段测试要能在实现
// 采用「保持构造函数不变 + 可选 setter」的既有约定下自动接线；没有该
// 能力时保持未接线（用例红灯），不做任何放宽。
func p2R2WireSingleTenant(target any, shell interfaces.SingleTenantService) {
	rv := reflect.ValueOf(target)
	if !rv.IsValid() || rv.Kind() != reflect.Ptr || rv.IsNil() {
		return
	}
	method := rv.MethodByName("WithSingleTenantService")
	if !method.IsValid() {
		return
	}
	method.Call([]reflect.Value{reflect.ValueOf(shell)})
}

// ---------------------------------------------------------------------------
// A4：软删行与 active 行共存时，登录必须优先使用 active 行。
// ---------------------------------------------------------------------------

func TestP2R2A4LoginPrefersActiveOverSoftDeletedRow(t *testing.T) {
	ctx := context.Background()

	t.Run("软删 + active 共存：登录使用 active 行并签发 10024 会话", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		user := env.seedUser(t, "p2-r2-a4-coexist", "p2-r2-a4-coexist@example.com", p2DefaultTenant)

		// 先建 viewer active 行再软删（ID 更小），随后重新邀请/加入产生
		// 新的 active admin 行（ID 更大）。两行共存是 PG partial unique
		// index 允许的真实状态。
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		require.NoError(t, env.members.SoftDelete(ctx, user.ID, p2DefaultTenant))
		require.NoError(t, env.members.Create(ctx, &types.TenantMember{
			UserID: user.ID, TenantID: p2DefaultTenant,
			Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive,
			JoinedAt: time.Now(),
		}))
		require.Len(t, env.unscopedMembers(t, user.ID, p2DefaultTenant), 2,
			"夹具应同时存在软删行与 active 行")

		resp := env.login(t, user.Email)

		require.True(t, resp.Success)
		require.NotNil(t, resp.ActiveTenant, "存在 active 行时登录必须落默认空间，不能判成受限会话")
		require.Equal(t, p2DefaultTenant, resp.ActiveTenant.ID)
		require.Equal(t, p2DefaultTenant, p2TokenTenant(t, resp.Token),
			"登录 token 必须固定默认空间，不能因旧软删行签发 tenant_id=0")
		require.Contains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant,
			"memberships 必须包含默认空间")
		for _, m := range resp.Memberships {
			if m.TenantID == p2DefaultTenant {
				require.Equal(t, types.TenantRoleAdmin, m.Role,
					"memberships 角色必须取自 active 行，而不是软删行")
			}
		}
	})

	t.Run("只有软删行：登录仍是受限会话（守卫）", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		user := env.seedUser(t, "p2-r2-a4-deleted-only", "p2-r2-a4-deleted-only@example.com", p2DefaultTenant)
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		require.NoError(t, env.members.SoftDelete(ctx, user.ID, p2DefaultTenant))

		resp := env.login(t, user.Email)
		require.True(t, resp.Success)
		require.Nil(t, resp.ActiveTenant, "仅软删行时不得签发默认空间")
		require.NotEqual(t, p2DefaultTenant, p2TokenTenant(t, resp.Token))
		require.NotContains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant)
	})
}

// ---------------------------------------------------------------------------
// A6：邀请角色升级必须按 single_tenant 开关收口，且只升不降。
// ---------------------------------------------------------------------------

func p2R2SeedInvitation(
	t *testing.T, env *p2LifecycleEnv, userID string, tenantID uint64, role types.TenantRole,
) *types.TenantInvitation {
	t.Helper()
	inv := &types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: userID, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, env.invitations.Create(context.Background(), inv))
	return inv
}

func TestP2R2A6InvitationRoleSwitchClosure(t *testing.T) {
	ctx := context.Background()

	t.Run("enabled=false：既有 active 关系保持旧幂等语义，不按邀请角色改写", func(t *testing.T) {
		env := newP2LifecycleEnv(t, false)
		p2R2WireSingleTenant(env.inviteSvc, t08Shell{enabled: false})
		user := env.seedUser(t, "p2-r2-a6-disabled", "p2-r2-a6-disabled@example.com", t08OtherTenant)
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		inv := p2R2SeedInvitation(t, env, user.ID, p2DefaultTenant, types.TenantRoleAdmin)

		member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
		require.NoError(t, err, "关闭外壳时既有 active 关系的接受仍应幂等成功")
		require.Equal(t, types.TenantRoleViewer, member.Role,
			"enabled=false 必须回到旧幂等语义：既有 active viewer 保持原角色，不被改写成邀请角色 admin")
		require.Equal(t, types.TenantMemberStatusActive, member.Status)
	})

	t.Run("enabled：非 home active 关系按邀请角色升级", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		p2R2WireSingleTenant(env.inviteSvc, t08Shell{enabled: true})
		user := env.seedUser(t, "p2-r2-a6-upgrade", "p2-r2-a6-upgrade@example.com", t08OtherTenant)
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		inv := p2R2SeedInvitation(t, env, user.ID, p2DefaultTenant, types.TenantRoleAdmin)

		member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
		require.NoError(t, err)
		require.Equal(t, types.TenantRoleAdmin, member.Role, "非 home active viewer 应升级为邀请角色 admin")
	})

	t.Run("enabled：非 home admin 接受 viewer 邀请不得降级", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		p2R2WireSingleTenant(env.inviteSvc, t08Shell{enabled: true})
		user := env.seedUser(t, "p2-r2-a6-nodowngrade", "p2-r2-a6-nodowngrade@example.com", t08OtherTenant)
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
		inv := p2R2SeedInvitation(t, env, user.ID, p2DefaultTenant, types.TenantRoleViewer)

		member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
		require.NoError(t, err)
		require.Equal(t, types.TenantRoleAdmin, member.Role,
			"按邀请角色只能升级，不能把既有 admin 降级为 viewer")
		row, err := env.members.Get(ctx, user.ID, p2DefaultTenant)
		require.NoError(t, err)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleAdmin, row.Role)
	})

	t.Run("enabled：home=0 账号登录后接受邀请，仍拿到邀请角色", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		p2R2WireSingleTenant(env.inviteSvc, t08Shell{enabled: true})
		user := env.seedUser(t, "p2-r2-a6-homeless", "p2-r2-a6-homeless@example.com", 0)
		inv := p2R2SeedInvitation(t, env, user.ID, p2DefaultTenant, types.TenantRoleAdmin)

		// 先登录：单租户会自动补 viewer 并把 home 回填为 10024（当前实现）。
		resp := env.login(t, user.Email)
		require.True(t, resp.Success)

		member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
		require.NoError(t, err)
		require.Equal(t, types.TenantRoleAdmin, member.Role,
			"存在 pending 邀请时，登录自动补的 viewer 不能抢在邀请前面，接受后必须拿到邀请角色 admin")
	})
}
