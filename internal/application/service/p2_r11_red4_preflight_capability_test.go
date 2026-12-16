package service

// P2 fix_round 11 RED4（监管者 R11 终审）：邀请写前预检与「快照 → 实际写入」
// 能力必须匹配。
//
//   1. 注入的会员服务只提供结果化写入、不提供条件补偿时，必须在写库前返回
//      errMembershipWriteResultUnsupported，不写成员、邀请保持 pending
//      （tenant_invitation_compensation.go:87-90）。
//   2. 快照读取后行被并发软删，实际写入会变成 Create（补偿需要 purge），
//      但仓储只提供 restore 时必须在写前报错；purge+restore 齐备则正常
//      （tenant_invitation_compensation.go:281-283）。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2r11R4ResultOnlyMemberService 包住真实会员服务：只暴露结果化改角色，
// 故意不实现邀请写前预检（ensureInvitationWriteCompensation）与条件补偿
// （compensateInvitationMembershipForWrite）。
type p2r11R4ResultOnlyMemberService struct {
	interfaces.TenantMemberService
	real    interfaces.TenantMemberService
	updates int
}

// UpdateRoleWithResult 转发真实服务的结果化改角色，并记录本请求是否真的进入
// 写入分支。
func (s *p2r11R4ResultOnlyMemberService) UpdateRoleWithResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) (types.MembershipWriteResult, error) {
	s.updates++
	updater, ok := s.real.(membershipRoleUpdaterWithResult)
	if !ok {
		return types.MembershipWriteResult{},
			errors.New("real member service cannot update role with result")
	}
	return updater.UpdateRoleWithResult(ctx, userID, tenantID, role)
}

var _ membershipRoleUpdaterWithResult = (*p2r11R4ResultOnlyMemberService)(nil)

// RED4-1（预期红）：会员服务只有结果化写入、没有条件补偿能力时，Accept
// 必须在写库前报 errMembershipWriteResultUnsupported，不得先升级角色。
func TestP2R11R4ResultOnlyMemberServiceFailsPreflight(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r4-preflight"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11R4ResultOnlyMemberService{
		TenantMemberService: env.members,
		real:                env.members,
	}
	svc := newD1D2InviteService(t, env.invRepo, wrapped)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"缺条件补偿能力时必须写前报 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.Zero(t, wrapped.updates,
		"缺条件补偿能力时不得先进入角色升级写入，实际 updates=%d", wrapped.updates)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role,
		"写前报错时成员角色必须保持 viewer，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// p2r11R4SnapshotRepo 包住真实仓储，模拟「快照读取后行被并发软删、随后的
// 默认作用域读取返回空」：第一次 Get 返回 suspended 快照，之后返回 nil，于是
// 实际写入走 Create（PG 软删行不占唯一键），补偿需要 purge。
type p2r11R4SnapshotRepo struct {
	interfaces.TenantMemberRepository
	snapshot     *types.TenantMember
	getCalls     int
	createCalls  int
	restoreCalls int
	purgeCalls   int
}

func (r *p2r11R4SnapshotRepo) Get(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	r.getCalls++
	if r.getCalls == 1 {
		return r.snapshot, nil
	}
	return nil, nil
}

func (r *p2r11R4SnapshotRepo) GetIncludingDeleted(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	return r.snapshot, nil
}

func (r *p2r11R4SnapshotRepo) Create(_ context.Context, _ *types.TenantMember) error {
	r.createCalls++
	return nil
}

func (r *p2r11R4SnapshotRepo) RestoreInvitationMembershipIfUnchanged(
	_ context.Context, _ *types.TenantMember, _ *types.TenantMember,
) error {
	r.restoreCalls++
	return nil
}

// p2r11R4SnapshotRepoWithPurge 在基础替身上补条件清理能力（purge+restore）。
type p2r11R4SnapshotRepoWithPurge struct {
	*p2r11R4SnapshotRepo
}

func (r *p2r11R4SnapshotRepoWithPurge) PurgeInvitationMembershipIfUnchanged(
	_ context.Context, _ string, _ uint64, _ *types.TenantMember,
) error {
	r.purgeCalls++
	return nil
}

func p2r11R4SeedSuspendedSnapshot(t *testing.T, userID string) (*r8cE1Env, *types.TenantMember, uint64) {
	t.Helper()
	env := newR8cE1Env(t)
	env.seedUser(t, userID)
	snapshot := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusSuspended,
		time.Now().Add(-72*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)
	return env, snapshot, invID
}

// RED4-2（预期红）：快照读取后并发软删使实际写入变成 Create，仓储只提供
// restore、不提供 purge 时必须在写库前报错，不得先 Create 再发现无法补偿。
func TestP2R11R4SnapshotRestoreOnlyMismatchFailsBeforeWrite(t *testing.T) {
	const userID = "p2-r11-r4-snapshot"
	env, snapshot, invID := p2r11R4SeedSuspendedSnapshot(t, userID)

	repo := &p2r11R4SnapshotRepo{snapshot: snapshot}
	members := NewTenantMemberService(repo, nil, nil, nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"实际写入会走 Create（需 purge）而仓储只有 restore 时，必须写前报错，实际 err=%v", err)
	require.Zero(t, repo.createCalls,
		"预检失败时不得创建新成员行，实际 createCalls=%d", repo.createCalls)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// RED4-2 守卫（预期绿）：purge+restore 都齐备时同一并发场景应正常完成接受。
func TestP2R11R4SnapshotPurgeAndRestoreProceeds(t *testing.T) {
	const userID = "p2-r11-r4-snapshot-both"
	env, snapshot, invID := p2r11R4SeedSuspendedSnapshot(t, userID)

	base := &p2r11R4SnapshotRepo{snapshot: snapshot}
	repo := &p2r11R4SnapshotRepoWithPurge{p2r11R4SnapshotRepo: base}
	members := NewTenantMemberService(repo, nil, nil, nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "purge+restore 齐备时必须接受成功")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, 1, base.createCalls, "并发软删后应创建一条新成员行")
	require.Zero(t, base.purgeCalls, "接受成功时不应触发补偿清理")
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}
