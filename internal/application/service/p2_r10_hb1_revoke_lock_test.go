package service

// P2 fix_round 10 红阶段（H-B1 锁测试）：用户 2026-12-04 裁决 (b) 不回收。
//
// 撤销系统管理员只收平台身份（users.is_system_admin），不自动降级/移除
// 默认空间（10024）的 admin 成员行；运维如需收回空间管理员须另行移出。
// 本用例锁定该预期，防止以后被当成缺陷「顺手修掉」。实现侧本轮不改代码。

import (
	"context"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// p2r10UserServiceWithRealRepos 组装真实仓储 + 既有替身 token/tenant 的用户服务。
func p2r10UserServiceWithRealRepos(env *r8cE1Env) interface {
	RevokeSystemAdmin(context.Context, string, string) (*types.User, error)
} {
	return NewUserService(
		&config.Config{Auth: &config.AuthConfig{}},
		apprepo.NewUserRepository(env.db),
		&stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}},
		newT08TenantService(t08DefaultTenant),
		env.members,
		nil,
	)
}

// H-B1（预期绿/锁测试）：撤销超管后默认空间 admin 成员行保持原样。
func TestP2R10HB1RevokeSystemAdminKeepsDefaultSpaceMembership(t *testing.T) {
	env := newR8cE1Env(t)
	const target = "p2-r10-hb1-target"
	const otherAdmin = "p2-r10-hb1-other-admin"
	env.seedUser(t, target)
	env.seedUser(t, otherAdmin)
	require.NoError(t, env.db.Exec(
		"UPDATE users SET is_system_admin = 1 WHERE id IN (?, ?)", target, otherAdmin).Error)

	joinedAt := timeNowForP2R10()
	member := env.seedMember(t, target, r8DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive, joinedAt, nil)

	svc := p2r10UserServiceWithRealRepos(env)
	revoked, err := svc.RevokeSystemAdmin(context.Background(), target, otherAdmin)
	require.NoError(t, err)
	require.NotNil(t, revoked)
	require.False(t, revoked.IsSystemAdmin, "撤销必须真的收回平台身份")

	user, err := apprepo.NewUserRepository(env.db).GetUserByID(context.Background(), target)
	require.NoError(t, err)
	require.False(t, user.IsSystemAdmin, "users.is_system_admin 必须已置 false")

	rows := env.allMemberRows(t, target, r8DefaultTenant)
	require.Len(t, rows, 1, "撤销超管不得新增/删除默认空间成员行")
	row := rows[0]
	require.Equal(t, member.ID, row.ID, "成员行必须是同一行")
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"按用户裁决 (b)，撤销超管不得降级默认空间 admin，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status,
		"成员状态必须保持 active")
	require.False(t, row.DeletedAt.Valid,
		"按用户裁决 (b)，撤销超管不得移除（软删）默认空间成员行")
	require.WithinDuration(t, joinedAt, row.JoinedAt, time.Second,
		"joined_at 不得被撤销流程改写")
}
