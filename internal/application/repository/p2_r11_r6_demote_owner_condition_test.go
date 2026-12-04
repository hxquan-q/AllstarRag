package repository

// P2 fix_round 11 RED2（监管者 R11 复审 R6）：DemoteOwnerAtomically 条件。
//
// 当前 WHERE 只按 (user_id, tenant_id) 更新，不校验「目标仍是 owner 且 active」。
// 并发角色变更 / 暂停后，调用方仍会匹配到该行并返回成功，导致上层误报
// Changed=true 并可能发出错误的角色变更审计。要求按目标 ID / owner 角色 /
// active 状态条件化，不匹配即 0 行报错。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// R6-1（预期红）：目标已不是 owner（并发改为 admin）时，降级不得匹配并修改
// 该行，必须返回错误。
func TestP2R11R6DemoteOwnerRejectsRoleMismatch(t *testing.T) {
	db, _ := t40NewRepoDB(t)
	const tenantID uint64 = 46
	t40SeedTenant(t, db, tenantID)
	owner := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	target := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	t40SeedUser(t, db, owner, true)
	t40SeedUser(t, db, target, true)
	t40SeedMember(t, db, owner, tenantID, types.TenantRoleOwner, types.TenantMemberStatusActive)
	t40SeedMember(t, db, target, tenantID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	repo := NewTenantMemberRepository(db)
	err := repo.DemoteOwnerAtomically(
		context.Background(), target, tenantID, types.TenantRoleViewer)
	require.Error(t, err, "目标已不是 owner 时不得匹配并成功降级")
	require.Equal(t, types.TenantRoleAdmin,
		t40LoadRole(t, db, target, tenantID), "角色不符时不得修改目标行")
}

// R6-2（预期红）：目标是 suspended owner 时，降级不得匹配该行，必须报错。
func TestP2R11R6DemoteOwnerRejectsInactiveTarget(t *testing.T) {
	db, _ := t40NewRepoDB(t)
	const tenantID uint64 = 47
	t40SeedTenant(t, db, tenantID)
	owner := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	target := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	t40SeedUser(t, db, owner, true)
	t40SeedUser(t, db, target, true)
	t40SeedMember(t, db, owner, tenantID, types.TenantRoleOwner, types.TenantMemberStatusActive)
	t40SeedMember(t, db, target, tenantID, types.TenantRoleOwner, types.TenantMemberStatusSuspended)

	repo := NewTenantMemberRepository(db)
	err := repo.DemoteOwnerAtomically(
		context.Background(), target, tenantID, types.TenantRoleViewer)
	require.Error(t, err, "目标非 active 时不得匹配并成功降级")
	require.Equal(t, types.TenantRoleOwner,
		t40LoadRole(t, db, target, tenantID), "状态不符时不得修改目标行")
}

// R6-3（守卫，预期绿）：目标仍是 active owner 且存在另一位 owner 时，降级
// 成功并写库。
func TestP2R11R6DemoteOwnerStillWorksForActiveOwner(t *testing.T) {
	db, _ := t40NewRepoDB(t)
	const tenantID uint64 = 48
	t40SeedTenant(t, db, tenantID)
	owner := "11111111-1111-4111-8111-111111111111"
	target := "22222222-2222-4222-8222-222222222222"
	t40SeedUser(t, db, owner, true)
	t40SeedUser(t, db, target, true)
	t40SeedMember(t, db, owner, tenantID, types.TenantRoleOwner, types.TenantMemberStatusActive)
	t40SeedMember(t, db, target, tenantID, types.TenantRoleOwner, types.TenantMemberStatusActive)

	repo := NewTenantMemberRepository(db)
	require.NoError(t, repo.DemoteOwnerAtomically(
		context.Background(), target, tenantID, types.TenantRoleViewer))
	require.Equal(t, types.TenantRoleViewer,
		t40LoadRole(t, db, target, tenantID), "正常 active owner 降级必须生效")
}
