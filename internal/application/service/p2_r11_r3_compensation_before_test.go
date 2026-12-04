package service

// P2 fix_round 11 RED2（监管者 R11 复审 R3）：补偿用写入结果自身的 Before。
//
// 场景（PG 语义：软删行不占唯一键）：
//   - 接受前快照是 suspended 行；写入前管理员软删该行，本次写入变为 Create，
//     插入一条新行；mark 失败。
//   - 期望：Create 的结果 Before=nil → 清理新插入行，不得把旧 suspended 快照
//     恢复进新行 ID；reactivation 的结果 Before=被替换原行 → 恢复写入时刻状态。
//
// 真库 SQLite 的成员唯一索引是普通索引（软删行仍占键），无法复现 Create 成功，
// 因此用内存 fake 模拟 PG：Get 只返回未软删行、Create 允许与软删行同键共存。
// fake 的结果方法实现与修复后的仓储契约一致（Before=写入时刻的写前行）。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type p2r11R3RoleChange struct {
	id   uint64
	role types.TenantRole
}

// p2r11R3PGRepo 用内存行模拟 PostgreSQL 的部分唯一索引语义。
type p2r11R3PGRepo struct {
	interfaces.TenantMemberRepository

	mu                  sync.Mutex
	rows                []*types.TenantMember
	nextID              uint64
	getCalls            int
	triggerOnGetCall    int
	pendingSoftDeleteID uint64
	pendingRoleChange   *p2r11R3RoleChange
	purgeCalls          int
	restoreCalls        int
}

func p2r11R3Clone(m *types.TenantMember) *types.TenantMember {
	if m == nil {
		return nil
	}
	cp := *m
	return &cp
}

func (r *p2r11R3PGRepo) aliveLocked(userID string, tenantID uint64) *types.TenantMember {
	for _, row := range r.rows {
		if row.UserID == userID && row.TenantID == tenantID && !row.DeletedAt.Valid {
			return row
		}
	}
	return nil
}

func (r *p2r11R3PGRepo) applyPendingLocked() {
	if r.pendingSoftDeleteID != 0 {
		for _, row := range r.rows {
			if row.ID == r.pendingSoftDeleteID {
				row.DeletedAt = gorm.DeletedAt{Time: time.Now(), Valid: true}
			}
		}
		r.pendingSoftDeleteID = 0
	}
	if r.pendingRoleChange != nil {
		for _, row := range r.rows {
			if row.ID == r.pendingRoleChange.id {
				row.Role = r.pendingRoleChange.role
			}
		}
		r.pendingRoleChange = nil
	}
}

func (r *p2r11R3PGRepo) Get(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getCalls++
	if r.triggerOnGetCall == r.getCalls {
		r.applyPendingLocked()
	}
	return p2r11R3Clone(r.aliveLocked(userID, tenantID)), nil
}

func (r *p2r11R3PGRepo) GetIncludingDeleted(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if row := r.aliveLocked(userID, tenantID); row != nil {
		return p2r11R3Clone(row), nil
	}
	for i := len(r.rows) - 1; i >= 0; i-- {
		row := r.rows[i]
		if row.UserID == userID && row.TenantID == tenantID {
			return p2r11R3Clone(row), nil
		}
	}
	return nil, nil
}

func (r *p2r11R3PGRepo) Create(_ context.Context, member *types.TenantMember) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	member.ID = r.nextID
	r.rows = append(r.rows, p2r11R3Clone(member))
	return nil
}

func (r *p2r11R3PGRepo) ListByUser(
	_ context.Context, userID string,
) ([]*types.TenantMember, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*types.TenantMember
	for _, row := range r.rows {
		if row.UserID == userID && !row.DeletedAt.Valid {
			out = append(out, p2r11R3Clone(row))
		}
	}
	return out, nil
}

func (r *p2r11R3PGRepo) ReactivateSuspendedWithResult(
	_ context.Context, memberID uint64, userID string, tenantID uint64,
	role types.TenantRole, invitedBy *string,
) (types.MembershipWriteResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if row.UserID != userID || row.TenantID != tenantID || row.DeletedAt.Valid {
			continue
		}
		if row.Status != types.TenantMemberStatusSuspended {
			continue
		}
		if memberID != 0 && row.ID != memberID {
			continue
		}
		before := p2r11R3Clone(row)
		row.Status = types.TenantMemberStatusActive
		row.Role = role
		row.JoinedAt = time.Now()
		row.InvitedBy = invitedBy
		return types.MembershipWriteResult{
			Changed: true, Before: before, After: p2r11R3Clone(row),
		}, nil
	}
	return types.MembershipWriteResult{}, nil
}

func (r *p2r11R3PGRepo) PurgeInvitationMembershipIfUnchanged(
	_ context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purgeCalls++
	for i, row := range r.rows {
		if row.UserID != userID || row.TenantID != tenantID || row.DeletedAt.Valid {
			continue
		}
		if written.ID != 0 && row.ID != written.ID {
			continue
		}
		if row.Role != written.Role || row.Status != written.Status {
			continue
		}
		r.rows = append(r.rows[:i], r.rows[i+1:]...)
		return nil
	}
	return nil
}

func (r *p2r11R3PGRepo) RestoreInvitationMembershipIfUnchanged(
	_ context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	if previous == nil || written == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.restoreCalls++
	for _, row := range r.rows {
		if row.ID != written.ID || row.DeletedAt.Valid {
			continue
		}
		if row.Role != written.Role || row.Status != written.Status {
			continue
		}
		row.Role = previous.Role
		row.Status = previous.Status
		row.JoinedAt = previous.JoinedAt
		row.InvitedBy = previous.InvitedBy
		row.DeletedAt = previous.DeletedAt
		return nil
	}
	return nil
}

func (r *p2r11R3PGRepo) aliveRows(userID string, tenantID uint64) []*types.TenantMember {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*types.TenantMember
	for _, row := range r.rows {
		if row.UserID == userID && row.TenantID == tenantID && !row.DeletedAt.Valid {
			out = append(out, p2r11R3Clone(row))
		}
	}
	return out
}

func (r *p2r11R3PGRepo) rowByID(id uint64) *types.TenantMember {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if row.ID == id {
			return p2r11R3Clone(row)
		}
	}
	return nil
}

// p2r11R3InviteEnv 构造「真实邀请仓储（SQLite）+ 内存 PG 成员仓储」的接受环境。
func p2r11R3InviteEnv(
	t *testing.T, repo *p2r11R3PGRepo, markErr bool,
) (*r8cE1Env, interfaces.TenantInvitationService) {
	t.Helper()
	env := newR8cE1Env(t)
	members := NewTenantMemberService(repo, nil, nil, nil)
	invRepo := interfaces.TenantInvitationRepository(env.invRepo)
	if markErr {
		invRepo = &d1FailingMarkRepo{
			TenantInvitationRepository: env.invRepo,
			failRemaining:              1,
		}
	}
	svc := NewTenantInvitationService(invRepo, members, nil)
	setter, ok := svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	})
	require.True(t, ok, "tenantInvitationService 必须暴露 WithSingleTenantService 注入点")
	setter.WithSingleTenantService(r8Shell{enabled: true})
	return env, svc
}

// R3-1（预期红）：早快照 suspended，写入前管理员软删该行，PG 允许 Create
// 新行；mark 失败后必须清理新行，旧 suspended 快照不得被恢复进新行 ID。
func TestP2R11R3CreateCompensationPurgesNewRowInsteadOfRestoringSnapshot(t *testing.T) {
	const userID = "p2-r11-r3-create"
	repo := &p2r11R3PGRepo{nextID: 1}
	repo.rows = append(repo.rows, &types.TenantMember{
		ID: 1, UserID: userID, TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		JoinedAt: time.Now(),
	})
	// 第 2 次 Get 是写入路径的读取：先让管理员软删旧行，再返回 nil 触发 Create。
	repo.triggerOnGetCall = 2
	repo.pendingSoftDeleteID = 1

	env, svc := p2r11R3InviteEnv(t, repo, true)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleViewer)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	require.Empty(t, repo.aliveRows(userID, r8DefaultTenant),
		"Create 的 Before=nil，补偿必须清理本次新插入行，不得把旧 suspended 快照恢复到新行 ID")
	require.NotNil(t, repo.rowByID(1), "旧的软删行必须保留")
	require.True(t, repo.rowByID(1).DeletedAt.Valid, "旧行不得被恢复为存活行")
	require.Zero(t, repo.restoreCalls, "不得对新行执行 RestoreInvitationMembershipIfUnchanged")
}

// R3-2（预期红）：早快照 suspended viewer，写入前管理员独立把该行角色改为
// admin；本次 reactivation 写入 viewer/active 后 mark 失败。补偿必须恢复写入
// 时刻的 Before（admin/suspended），而不是早快照的 viewer。
func TestP2R11R3ReactivationCompensationUsesWriteTimeBefore(t *testing.T) {
	const userID = "p2-r11-r3-reactivate"
	repo := &p2r11R3PGRepo{nextID: 1}
	seed := &types.TenantMember{
		ID: 1, UserID: userID, TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		JoinedAt: time.Now(),
	}
	repo.rows = append(repo.rows, seed)
	// 第 2 次 Get 是写入路径的读取：返回前模拟管理员独立把角色改为 admin。
	repo.triggerOnGetCall = 2
	repo.pendingRoleChange = &p2r11R3RoleChange{id: 1, role: types.TenantRoleAdmin}

	env, svc := p2r11R3InviteEnv(t, repo, true)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleViewer)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := repo.aliveRows(userID, r8DefaultTenant)
	require.Len(t, rows, 1, "reactivation 的补偿必须恢复原行，不是另起新行")
	require.Equal(t, seed.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleAdmin, rows[0].Role,
		"补偿必须使用写入时刻 Before（admin），而不是早快照 viewer，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantMemberStatusSuspended, rows[0].Status,
		"reactivation 前的 suspended 状态必须恢复，实际 row=%+v", rows[0])
	require.False(t, rows[0].DeletedAt.Valid)
}
