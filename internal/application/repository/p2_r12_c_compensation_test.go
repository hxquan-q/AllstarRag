package repository

// P2 fix_round 12 R12-C 红阶段（后端 medium B5/B6）：
//   - B5：written.ID==0 时不得丢掉身份条件，误清理同 (user, tenant) 的另一行；
//     应不清理或返回错误。
//   - B6：PG 软删行不占唯一键，快照行与新行 ID 不一致时不得把旧状态写到新行；
//     应按行 ID 定位，不一致报错。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type p2r12CConditionalPurger interface {
	PurgeInvitationMembershipIfUnchanged(
		ctx context.Context,
		userID string,
		tenantID uint64,
		written *types.TenantMember,
	) error
}

type p2r12CConditionalRestorer interface {
	RestoreInvitationMembershipIfUnchanged(
		ctx context.Context,
		previous *types.TenantMember,
		written *types.TenantMember,
	) error
}

type p2r12CLister interface {
	ListByUser(context.Context, string) ([]*types.TenantMember, error)
}

func p2r12CCountRows(t *testing.T, repo p2r12CLister, userID string) int {
	t.Helper()
	rows, err := repo.ListByUser(context.Background(), userID)
	require.NoError(t, err)
	return len(rows)
}

// B5（预期红）：条件清理缺少行 ID 时，不得按 (user, tenant) 清理另一行。
func TestP2R12CB5PurgeWithoutRowIDDoesNotDeleteOtherRow(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	repo := NewTenantMemberRepository(db)
	seedTenant(t, db, 1)

	seeded := &types.TenantMember{
		UserID:   "p2-r12-c-b5",
		TenantID: 1,
		Role:     types.TenantRoleViewer,
		Status:   types.TenantMemberStatusActive,
	}
	require.NoError(t, repo.Create(ctx, seeded))

	purger, ok := repo.(p2r12CConditionalPurger)
	require.True(t, ok, "真实仓储必须实现 PurgeInvitationMembershipIfUnchanged")

	// 写后镜像缺失行 ID：生产无法证明这次写入对应哪一行。
	err := purger.PurgeInvitationMembershipIfUnchanged(ctx, seeded.UserID, seeded.TenantID,
		&types.TenantMember{
			ID:       0,
			UserID:   seeded.UserID,
			TenantID: seeded.TenantID,
			Role:     types.TenantRoleViewer,
			Status:   types.TenantMemberStatusActive,
		})
	// 允许两种合规实现：返回错误，或直接跳过清理；都不得删除任何行。
	_ = err
	require.Equal(t, 1, p2r12CCountRows(t, repo, seeded.UserID),
		"written.ID==0 时不得丢掉身份条件清理同 user/tenant 的另一行（B5）")
}

// B5 守卫（预期绿）：写后镜像带行 ID 且仍匹配时，条件清理正常删除本行。
func TestP2R12CB5PurgeWithMatchingRowIDDeletesOwnRow(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	repo := NewTenantMemberRepository(db)
	seedTenant(t, db, 1)

	seeded := &types.TenantMember{
		UserID:   "p2-r12-c-b5-guard",
		TenantID: 1,
		Role:     types.TenantRoleAdmin,
		Status:   types.TenantMemberStatusActive,
	}
	require.NoError(t, repo.Create(ctx, seeded))

	purger, ok := repo.(p2r12CConditionalPurger)
	require.True(t, ok, "真实仓储必须实现 PurgeInvitationMembershipIfUnchanged")
	require.NoError(t, purger.PurgeInvitationMembershipIfUnchanged(
		ctx, seeded.UserID, seeded.TenantID, seeded))
	require.Zero(t, p2r12CCountRows(t, repo, seeded.UserID),
		"行 ID + 角色 + 状态匹配时必须清理本请求新建的行")
}

// B6（预期红）：快照行 ID 与写后行 ID 不一致时，不得把快照写进另一行；
// 必须报错且两行都不被改动。
func TestP2R12CB6RestoreWithMismatchedRowIDsRejected(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	repo := NewTenantMemberRepository(db)
	seedTenant(t, db, 1)

	// 旧行：接受前快照（软删），ID 与随后新建的行不同。
	old := &types.TenantMember{
		UserID:   "p2-r12-c-b6",
		TenantID: 1,
		Role:     types.TenantRoleViewer,
		Status:   types.TenantMemberStatusActive,
	}
	require.NoError(t, repo.Create(ctx, old))
	require.NoError(t, repo.SoftDelete(ctx, old.UserID, old.TenantID))
	var oldSnapshot types.TenantMember
	require.NoError(t, db.Unscoped().Where("id = ?", old.ID).First(&oldSnapshot).Error)
	require.True(t, oldSnapshot.DeletedAt.Valid, "快照行必须是软删行")

	// 新行：本请求在同 (user, tenant) 新建的 active 行（AutoMigrate 无唯一索引，
	// 模拟 PG partial unique index 下软删行不占键的真实形态）。
	fresh := &types.TenantMember{
		UserID:   "p2-r12-c-b6",
		TenantID: 1,
		Role:     types.TenantRoleAdmin,
		Status:   types.TenantMemberStatusActive,
	}
	require.NoError(t, repo.Create(ctx, fresh))
	require.NotEqual(t, oldSnapshot.ID, fresh.ID)

	restorer, ok := repo.(p2r12CConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现 RestoreInvitationMembershipIfUnchanged")

	err := restorer.RestoreInvitationMembershipIfUnchanged(ctx, &oldSnapshot, fresh)
	require.Error(t, err,
		"快照行 ID(%d) 与写后行 ID(%d) 不一致时必须报错，不得把旧状态写到新行（B6）",
		oldSnapshot.ID, fresh.ID)

	var freshAfter types.TenantMember
	require.NoError(t, db.Unscoped().Where("id = ?", fresh.ID).First(&freshAfter).Error)
	require.False(t, freshAfter.DeletedAt.Valid,
		"不一致时必须不改动新行（不得被旧快照软删），实际 %+v", freshAfter)
	require.Equal(t, types.TenantRoleAdmin, freshAfter.Role)

	var oldAfter types.TenantMember
	require.NoError(t, db.Unscoped().Where("id = ?", oldSnapshot.ID).First(&oldAfter).Error)
	require.True(t, oldAfter.DeletedAt.Valid, "旧快照行必须保持软删")
}

// B6 守卫（预期绿）：行 ID 一致时，条件恢复仍按快照写回（含 deleted_at）。
func TestP2R12CB6RestoreWithMatchingRowIDStillWorks(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	repo := NewTenantMemberRepository(db)
	seedTenant(t, db, 1)

	row := &types.TenantMember{
		UserID:   "p2-r12-c-b6-guard",
		TenantID: 1,
		Role:     types.TenantRoleViewer,
		Status:   types.TenantMemberStatusActive,
	}
	require.NoError(t, repo.Create(ctx, row))
	previous := *row
	previous.Role = types.TenantRoleViewer
	previous.DeletedAt.Valid = true
	previous.DeletedAt.Time = time.Now().Add(-time.Hour)

	// 本请求写入后的同一行：active/admin。
	written := &types.TenantMember{
		ID:       row.ID,
		UserID:   row.UserID,
		TenantID: row.TenantID,
		Role:     types.TenantRoleAdmin,
		Status:   types.TenantMemberStatusActive,
	}
	require.NoError(t, db.Model(&types.TenantMember{}).
		Where("id = ?", row.ID).
		Updates(map[string]any{"role": types.TenantRoleAdmin}).Error)

	restorer, ok := repo.(p2r12CConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现 RestoreInvitationMembershipIfUnchanged")
	require.NoError(t, restorer.RestoreInvitationMembershipIfUnchanged(ctx, &previous, written))

	var after types.TenantMember
	require.NoError(t, db.Unscoped().Where("id = ?", row.ID).First(&after).Error)
	require.True(t, after.DeletedAt.Valid, "条件恢复必须按快照写回 deleted_at")
	require.Equal(t, types.TenantRoleViewer, after.Role, "条件恢复必须按快照写回角色")
}
