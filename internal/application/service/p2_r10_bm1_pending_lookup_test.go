package service

// P2 fix_round 10 红阶段（B-M1）：待接受邀请查询失败不得补成员。
//
// 合并报告：single_tenant_flow.go 的 hasPendingDefaultInvitation 在查询失败时
// 按「无邀请」处理，系统管理员会被立刻补成默认空间成员；之后接受 viewer
// 邀请也降不回来。期望：查询失败保持受限会话（不补任何成员行、不签发默认
// 空间身份），只有查询成功且确实没有 pending 邀请时才按 D56 自动加入
// （无 owner 时 owner，已有 owner 时 admin）。
//
// 守卫：普通用户仍是 viewer；查询成功 + 无邀请 → owner；查询成功 + 有 pending
// 邀请 → 受限会话（既有行为）。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2r10PendingInvitationRepo 只覆写 GetPendingByPair，其余方法由嵌入接口兜底。
type p2r10PendingInvitationRepo struct {
	interfaces.TenantInvitationRepository
	pending *types.TenantInvitation
	err     error
	calls   int
}

func (r *p2r10PendingInvitationRepo) GetPendingByPair(
	context.Context, uint64, string,
) (*types.TenantInvitation, error) {
	r.calls++
	return r.pending, r.err
}

func newP2R10LoginEnv(
	t *testing.T, repo interfaces.TenantInvitationRepository,
) *t08Env {
	t.Helper()
	env := newT08Env(true)
	setter, ok := env.svc.(interface {
		WithInvitationRepository(interfaces.TenantInvitationRepository)
	})
	require.True(t, ok, "userService 必须暴露 WithInvitationRepository 注入点")
	setter.WithInvitationRepository(repo)
	return env
}

func p2r10Login(t *testing.T, env *t08Env, user *types.User) *types.LoginResponse {
	t.Helper()
	resp, err := env.svc.Login(context.Background(), &types.LoginRequest{
		Email: user.Email, Password: t08Password,
	})
	require.NoError(t, err)
	return resp
}

// B-M1-1（预期红）：pending 邀请查询失败时，系统管理员不得被补成员；
// 应保持受限会话（无 ActiveTenant、memberships 为空、无成员行写入）。
func TestP2R10BM1PendingLookupFailureKeepsRestricted(t *testing.T) {
	repo := &p2r10PendingInvitationRepo{err: errors.New("invitation lookup failed (injected)")}
	env := newP2R10LoginEnv(t, repo)
	user := env.seedUser(t, "p2-r10-bm1-fail@example.com", p2ExtSystemAdmin)

	resp := p2r10Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.Nil(t, resp.ActiveTenant,
		"查询失败时不得签发默认空间身份（受限会话）")
	require.Empty(t, resp.Memberships,
		"查询失败时不得返回默认空间成员关系")
	require.Nil(t, env.members.get(user.ID, t08DefaultTenant),
		"查询失败时不得补任何默认空间成员行")
	join, _, _ := env.members.counts()
	require.Zero(t, join, "查询失败时不得调用 JoinDefaultSpace")
	require.Equal(t, 1, repo.calls, "必须真实查询一次 pending 邀请")
}

// B-M1 守卫：查询成功且无 pending 邀请时，系统管理员按 D56 自动加入
// （默认空间无 owner → owner）。
func TestP2R10BM1GuardNoInvitationSystemAdminJoinsOwner(t *testing.T) {
	repo := &p2r10PendingInvitationRepo{}
	env := newP2R10LoginEnv(t, repo)
	user := env.seedUser(t, "p2-r10-bm1-admin@example.com", p2ExtSystemAdmin)

	resp := p2r10Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
}

// B-M1 守卫：查询成功且存在 pending 邀请时保持受限（不抢先写成员）。
func TestP2R10BM1GuardPendingInvitationKeepsRestricted(t *testing.T) {
	repo := &p2r10PendingInvitationRepo{pending: &types.TenantInvitation{
		ID: 1, TenantID: t08DefaultTenant, Role: types.TenantRoleViewer,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}}
	env := newP2R10LoginEnv(t, repo)
	user := env.seedUser(t, "p2-r10-bm1-pending@example.com", p2ExtSystemAdmin)

	resp := p2r10Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.Nil(t, resp.ActiveTenant)
	require.Empty(t, resp.Memberships)
	require.Nil(t, env.members.get(user.ID, t08DefaultTenant))
	join, _, _ := env.members.counts()
	require.Zero(t, join)
}

// B-M1 守卫：普通用户查询成功且无邀请时仍是 viewer（不得借本次改动升级）。
func TestP2R10BM1GuardOrdinaryUserStaysViewer(t *testing.T) {
	repo := &p2r10PendingInvitationRepo{}
	env := newP2R10LoginEnv(t, repo)
	user := env.seedUser(t, "p2-r10-bm1-viewer@example.com", nil)

	resp := p2r10Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleViewer, row.Role)
}
