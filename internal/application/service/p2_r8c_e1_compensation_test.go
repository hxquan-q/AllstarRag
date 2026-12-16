package service

// P2 R8c E1（Codex P2-2F9A #1，2026-12-03）：邀请接受失败的成员补偿。
//
// 设计清单：R8C-DESIGN-NOTES.md §1。用户已裁决：
//   - 预存软删成员行采用「复活旧行（Revive）」，不删旧建新；
//   - 补偿必须只处理本次写入/恢复的成员行，并能在请求 ctx 取消后完成。
//
// 本文件用**真实 SQLite 迁移**建库（PITFALLS D-12：AutoMigrate 建不出
// SQLite 的普通唯一索引 idx_tenant_members_user_tenant_unique），再注入
// 真实仓储/会员服务/邀请服务。当前 HEAD 的预期红点：
//   E1-1 mark 失败后 SoftDelete 仍占普通唯一索引，重试撞键；
//   E1-2 AddMember 恢复既有 suspended 后 addErr==nil，previous 为 nil，
//        补偿把原有行软删，原状态丢失；
//   E1-4 补偿沿用请求 ctx，ctx 取消后软删失败；
//   E1-5 预存软删行让 AddMember 撞唯一键，接受失败。
// 守卫：E1-3（既有 invited 回退）与 E1-6（正常路径）当前实现已应通过。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/database"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type r8cE1Env struct {
	db        *gorm.DB
	members   interfaces.TenantMemberService
	inviteSvc interfaces.TenantInvitationService
	invRepo   interfaces.TenantInvitationRepository
}

// newR8cE1Env 用仓库自带的 SQLite 迁移建库（不是 AutoMigrate）。
// migrationsPath 是相对 cwd 的 file://migrations/sqlite，因此临时切到
// 仓库根；不使用 t.Parallel，避免 cwd 串扰。
func newR8cE1Env(t *testing.T) *r8cE1Env {
	t.Helper()

	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	previousDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(repoRoot))
	t.Cleanup(func() { _ = os.Chdir(previousDir) })

	dbPath := filepath.Join(t.TempDir(), "p2-r8c-e1.db")
	require.NoError(t, database.RunMigrationsWithOptions(
		"sqlite3://unused", database.MigrationOptions{SQLiteDBPath: dbPath}))

	db, err := gorm.Open(
		sqlite.Open(dbPath+"?_busy_timeout=5000"),
		&gorm.Config{},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	// 真实迁移建表后直接写最小种子行，避免 GORM 模型默认值与迁移列差异。
	require.NoError(t, db.Exec(
		"INSERT INTO tenants (id, name, business) VALUES (?, ?, '')",
		r8DefaultTenant, "default-space").Error)
	require.NoError(t, db.Exec(
		"INSERT INTO tenants (id, name, business) VALUES (?, ?, '')",
		r8OtherTenant, "other-space").Error)

	memberSvc := NewTenantMemberService(
		apprepo.NewTenantMemberRepository(db), nil, apprepo.NewUserRepository(db), nil)
	invRepo := apprepo.NewTenantInvitationRepository(db)
	inviteSvc := NewTenantInvitationService(invRepo, memberSvc, nil)
	setter, ok := inviteSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	})
	require.True(t, ok, "tenantInvitationService 必须暴露 WithSingleTenantService 注入点")
	setter.WithSingleTenantService(r8Shell{enabled: true})

	env := &r8cE1Env{db: db, members: memberSvc, inviteSvc: inviteSvc, invRepo: invRepo}
	env.requireRealMemberUniqueIndex(t)
	return env
}

// requireRealMemberUniqueIndex 防止夹具漂移：真实 SQLite 迁移里
// idx_tenant_members_user_tenant_unique 必须是普通（非 partial）唯一索引。
// 软删行仍占该键，正是 E1-1/E1-5 红的根因。
func (e *r8cE1Env) requireRealMemberUniqueIndex(t *testing.T) {
	t.Helper()
	type indexRow struct {
		Seq     int    `gorm:"column:seq"`
		Name    string `gorm:"column:name"`
		Unique  int    `gorm:"column:unique"`
		Origin  string `gorm:"column:origin"`
		Partial int    `gorm:"column:partial"`
	}
	var rows []indexRow
	require.NoError(t, e.db.Raw("PRAGMA index_list(tenant_members)").Scan(&rows).Error)
	found := false
	for _, row := range rows {
		if row.Name != "idx_tenant_members_user_tenant_unique" {
			continue
		}
		found = true
		require.Equal(t, 1, row.Unique, "成员唯一索引必须是唯一索引")
		require.Equal(t, 0, row.Partial,
			"SQLite 迁移的成员唯一索引必须是普通索引（非 partial），软删行仍占键")
	}
	require.True(t, found, "真实 SQLite 迁移必须包含 idx_tenant_members_user_tenant_unique")
}

func (e *r8cE1Env) seedUser(t *testing.T, id string) {
	t.Helper()
	require.NoError(t, e.db.Exec(
		"INSERT INTO users (id, username, email, password_hash, is_active) VALUES (?, ?, ?, 'x', 1)",
		id, id, id+"@example.com").Error)
}

func (e *r8cE1Env) seedInvitation(
	t *testing.T, tenantID uint64, invitee string, role types.TenantRole,
) uint64 {
	t.Helper()
	row := &types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: invitee, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, e.db.Create(row).Error)
	return row.ID
}

func (e *r8cE1Env) seedMember(
	t *testing.T,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	status types.TenantMemberStatus,
	joinedAt time.Time,
	invitedBy *string,
) *types.TenantMember {
	t.Helper()
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status,
		JoinedAt: joinedAt, InvitedBy: invitedBy,
	}
	require.NoError(t, e.db.Create(row).Error)
	return row
}

func (e *r8cE1Env) invitationStatus(t *testing.T, id uint64) types.TenantInvitationStatus {
	t.Helper()
	row, err := e.invRepo.GetByID(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row.Status
}

// allMemberRows 用 Unscoped 读取 (userID, tenantID) 的全部行（含软删）。
func (e *r8cE1Env) allMemberRows(
	t *testing.T, userID string, tenantID uint64,
) []types.TenantMember {
	t.Helper()
	var rows []types.TenantMember
	require.NoError(t, e.db.Unscoped().
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Order("id ASC").Find(&rows).Error)
	return rows
}

// E1-1（预期红）：新成员写入成功、mark 失败 → 物理清理本次新建行；
// 邀请保持 pending；因为 SQLite 普通唯一索引不接受软删行占键，第二次
// 接受必须能成功。当前实现只 SoftDelete，重试撞唯一键。
func TestP2R8CE1NewMembershipCompensatedAndRetryable(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-new-member"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, env.members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Empty(t, rows,
		"mark 失败后必须物理清理本次新建的成员行；软删行仍占 SQLite 普通唯一索引，rows=%+v", rows)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "补偿后同一邀请必须可重试成功")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
	require.Len(t, env.allMemberRows(t, userID, r8DefaultTenant), 1)
}

// E1-2（预期红）：既有 suspended 行被 AddMember 恢复后 mark 失败，
// 必须回退到原 suspended 快照，不得把这条原有行软删。
func TestP2R8CE1ExistingSuspendedRestoredAfterMarkFailure(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-suspended"
	env.seedUser(t, userID)
	originalJoinedAt := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	originalInviter := "e1-original-inviter"
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusSuspended,
		originalJoinedAt, &originalInviter)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, env.members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "既有成员行不得被删除或重复创建")
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID, "必须恢复原行，而不是新建/删除后重建")
	require.Equal(t, types.TenantMemberStatusSuspended, row.Status,
		"mark 失败后必须回退到接受前的 suspended 状态")
	require.Equal(t, types.TenantRoleViewer, row.Role, "角色必须回退到原 viewer")
	require.False(t, row.DeletedAt.Valid, "既有成员行不得因补偿被软删")
	require.WithinDuration(t, originalJoinedAt, row.JoinedAt, time.Second,
		"joined_at 必须回退到接受前快照")
	require.NotNil(t, row.InvitedBy)
	require.Equal(t, originalInviter, *row.InvitedBy, "invited_by 必须回退到接受前快照")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// E1-3（守卫，预期绿）：既有 invited 行被激活后 mark 失败，必须回退为
// invited 并保留原角色/时间/邀请人。
func TestP2R8CE1ExistingInvitedRestoredAfterMarkFailure(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-invited"
	env.seedUser(t, userID)
	originalJoinedAt := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	originalInviter := "e1-invited-by"
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		originalJoinedAt, &originalInviter)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, env.members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantMemberStatusInvited, row.Status,
		"激活回退：mark 失败后必须恢复 invited")
	require.Equal(t, types.TenantRoleViewer, row.Role)
	require.False(t, row.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// e1CancelMarkRepo 在 mark 返回错误前取消请求 ctx，模拟「写成员成功后
// 请求中断」。补偿必须使用与请求 ctx 分离的短时 ctx 才能完成。
type e1CancelMarkRepo struct {
	interfaces.TenantInvitationRepository
	cancel context.CancelFunc
}

func (r *e1CancelMarkRepo) MarkStatusIfPending(
	context.Context, uint64, types.TenantInvitationStatus, time.Time,
) error {
	r.cancel()
	return errors.New("mark invitation accepted failed and request cancelled (injected)")
}

// p2r10CtxAwareAuditLogService 模拟真实 AuditLogService 写库：ctx 已取消时
// Log 直接失败，审计丢失（Codex P2-R10-AUD-61A7）。补偿里的失败审计必须
// 用脱离请求取消的 ctx 写，否则请求中断时不会留下任何回滚痕迹。
type p2r10CtxAwareAuditLogService struct {
	capturingAuditLogService
}

func (s *p2r10CtxAwareAuditLogService) Log(ctx context.Context, entry *types.AuditLog) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.capturingAuditLogService.Log(ctx, entry)
}

// E1-4（预期红）：请求 ctx 被取消后，补偿仍须完成（成员行被清理），且失败
// 审计也必须真正写出去（不能用已取消的请求 ctx 写）。
func TestP2R8CE1CompensationSurvivesCancelledRequestContext(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-cancelled-ctx"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	ctx, cancel := context.WithCancel(context.Background())
	repo := &e1CancelMarkRepo{
		TenantInvitationRepository: env.invRepo,
		cancel:                     cancel,
	}
	audit := &p2r10CtxAwareAuditLogService{}
	svc := p2r10AuditInviteService(t, repo, env.members, audit)

	_, err := svc.Accept(ctx, invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Empty(t, rows,
		"请求 ctx 取消不得阻断补偿：本次新建成员行必须被清理，rows=%+v", rows)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))

	entry := p2r10FindRollbackAudit(audit.entries, userID)
	require.NotNil(t, entry,
		"请求取消时补偿的失败审计仍必须写出（不能用已取消的请求 ctx）；现有审计=%+v", audit.entries)
	require.NotEmpty(t, entry.Action, "补偿失败审计必须带 action")
}

// E1-5（预期红）：接受前已存在软删成员行时，按用户裁决复活旧行：
// 接受成功、行 ID 不变、deleted_at 清空、状态 active、角色按邀请。
func TestP2R8CE1SoftDeletedRowRevivedOnAccept(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-revive"
	env.seedUser(t, userID)
	originalJoinedAt := time.Now().Add(-96 * time.Hour).UTC().Truncate(time.Second)
	old := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		originalJoinedAt, nil)
	require.NoError(t, env.db.Model(&types.TenantMember{}).
		Where("id = ?", old.ID).
		Update("deleted_at", time.Now().Add(-time.Hour)).Error)
	oldID := old.ID
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	member, err := env.inviteSvc.Accept(context.Background(), invID, userID)
	require.NoError(t, err,
		"预存软删行必须被复活，而不是撞 (user_id, tenant_id) 唯一键失败")
	require.NotNil(t, member)
	require.Equal(t, oldID, member.ID, "必须复活同一行（保留旧 ID），不删旧建新")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.False(t, member.DeletedAt.Valid, "复活后 deleted_at 必须清空")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "不得同时留下旧软删行与新行")
	require.Equal(t, oldID, rows[0].ID)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// E1-6（守卫，预期绿）：无既有行、mark 成功的正常路径行为不变。
func TestP2R8CE1NormalAcceptUnchanged(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-normal"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	member, err := env.inviteSvc.Accept(context.Background(), invID, userID)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, types.TenantMemberStatusActive, rows[0].Status)
	require.False(t, rows[0].DeletedAt.Valid)
}

// E1-5b（守卫，预期绿，R8c RED4 2026-12-03）：接受前已存在软删成员行，
// 接受时复活旧行后 mark 失败 → 补偿必须把 deleted_at 按快照写回（同样的
// 行 ID），状态/角色回到接受前快照；邀请保持 pending，第二次接受成功并
// 复活同一行（ID 不变、active、角色按邀请）。
//
// 这是 ④ 指出的 E1 覆盖缺口：E1-5 只验证了复活成功，没有验证「复活后
// mark 失败」的补偿是否真把 deleted_at 写回。
func TestP2R8CE1BRevivedSoftDeletedRowRestoredWhenMarkFails(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "e1-5b-revive"
	env.seedUser(t, userID)
	originalJoinedAt := time.Now().Add(-96 * time.Hour).UTC().Truncate(time.Second)
	old := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		originalJoinedAt, nil)
	require.NoError(t, env.db.Model(&types.TenantMember{}).
		Where("id = ?", old.ID).
		Update("deleted_at", time.Now().Add(-time.Hour)).Error)
	oldID := old.ID
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, env.members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "复活失败补偿不得删行或新建第二行")
	row := rows[0]
	require.Equal(t, oldID, row.ID, "补偿必须写回同一行 ID，不得删旧建新")
	require.True(t, row.DeletedAt.Valid,
		"复活后 mark 失败必须把 deleted_at 按接受前快照写回")
	require.Equal(t, types.TenantMemberStatusActive, row.Status,
		"状态必须回到接受前快照（本次种子为 active 软删行）")
	require.Equal(t, types.TenantRoleViewer, row.Role,
		"角色必须回到接受前快照 viewer，不得留下邀请角色 admin")
	require.WithinDuration(t, originalJoinedAt, row.JoinedAt, time.Second,
		"joined_at 必须回到接受前快照")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "补偿后同一邀请必须可重试成功")
	require.NotNil(t, member)
	require.Equal(t, oldID, member.ID, "重试必须复活同一行（保留旧 ID）")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.False(t, member.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
	require.Len(t, env.allMemberRows(t, userID, r8DefaultTenant), 1,
		"不得同时留下软删旧行与复活行")
}
