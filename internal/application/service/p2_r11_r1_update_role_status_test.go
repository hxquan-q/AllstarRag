package service

// P2 fix_round 11 RED2（监管者 R11 复审 R1）：通用改角色不得对非 active
// 成员静默成功。
//
// A1 结果化改角色给条件 UPDATE 加了 status=active；suspended/invited 行匹配
// 0 行 → Changed=false → UpdateRole 返回 nil，接口「成功」但角色没变，是第
// 11 轮引入的用户可见回归。R1 要求通用 UpdateRole 恢复旧语义（只按写前角色
// 改，不要求 active），0 行时返回 ErrMembershipChanged/not-found。
//
// 本文件用真实 SQLite 迁移 + 真实仓储/会员服务，直接断言服务边界。

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// R1-1（预期红）：suspended 成员通过通用 UpdateRole 改角色必须真的写库，
// 状态保持 suspended（旧语义）。
func TestP2R11R1UpdateRoleChangesSuspendedMembership(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r1-suspended"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusSuspended,
		timeNowForP2R10(), nil)

	err := env.members.UpdateRole(context.Background(), userID, r8DefaultTenant, types.TenantRoleAdmin)
	require.NoError(t, err, "对既有 suspended 成员改角色不得报错")

	row := loadP2R11R1Member(t, env, seeded.ID)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"suspended 成员的角色必须真的改变，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusSuspended, row.Status,
		"通用改角色不得顺带改变成员状态，实际 row=%+v", row)
	require.False(t, row.DeletedAt.Valid)
}

// R1-2（预期红）：invited 成员通过通用 UpdateRole 改角色同样必须写库，
// 状态保持 invited。
func TestP2R11R1UpdateRoleChangesInvitedMembership(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r1-invited"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		timeNowForP2R10(), nil)

	err := env.members.UpdateRole(context.Background(), userID, r8DefaultTenant, types.TenantRoleAdmin)
	require.NoError(t, err, "对既有 invited 成员改角色不得报错")

	row := loadP2R11R1Member(t, env, seeded.ID)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"invited 成员的角色必须真的改变，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusInvited, row.Status,
		"通用改角色不得顺带改变成员状态，实际 row=%+v", row)
}

// R1-3（守卫，预期绿）：目标成员不存在时必须返回 not-found/changed 错误，
// 不得 nil 静默成功。
func TestP2R11R1UpdateRoleMissingMembershipErrors(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r1-missing"
	env.seedUser(t, userID)

	err := env.members.UpdateRole(context.Background(), userID, r8DefaultTenant, types.TenantRoleAdmin)
	require.Error(t, err, "目标成员不存在时必须报错")
	require.True(t,
		errors.Is(err, ErrMembershipNotFound) || errors.Is(err, ErrMembershipChanged),
		"缺失成员应映射为 not-found/changed，实际 err=%v", err)
}

// R1-4（守卫，预期绿）：邀请升级路径必须继续使用 active-only 的结果化方法，
// 不能被 R1 改成通用 UpdateRole（后者恢复为不区分状态后会影响 invited 行）。
func TestP2R11R1InvitationUpgradeStillUsesActiveOnlyMethod(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "tenant_invitation_accept_existing.go", nil, 0)
	require.NoError(t, err, "必须能解析 tenant_invitation_accept_existing.go")

	var found bool
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "upgradeExistingRoleForInvitation" {
			continue
		}
		found = true
		var calls []string
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			sel, ok := node.(*ast.SelectorExpr)
			if ok {
				calls = append(calls, sel.Sel.Name)
			}
			return true
		})
		require.Contains(t, calls, "UpdateRoleWithResult",
			"邀请升级必须走 active-only 的结果化方法，实际调用=%v", calls)
	}
	require.True(t, found, "必须找到 upgradeExistingRoleForInvitation 函数")
}

// loadP2R11R1Member 按行 ID 读取成员行（含软删）。
func loadP2R11R1Member(t *testing.T, env *r8cE1Env, id uint64) types.TenantMember {
	t.Helper()
	var row types.TenantMember
	require.NoError(t, env.db.Unscoped().Where("id = ?", id).First(&row).Error)
	return row
}
