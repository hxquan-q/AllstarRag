package service

// P2 fix_round 11 A1 实现补丁红用例（Codex P2-R11-A1-8E41）。
//
// 三条用例只锁定行为，不引用尚未存在的 API：
//   - A1-9：激活 UPDATE 成功、回读前另一位管理员把角色改成 owner。补偿指纹
//     必须是本次 UPDATE 写出的状态（admin/active），不能用回读到的并发状态；
//     mark 失败后补偿必须 no-op，owner 保留。
//   - A1-10：暂停成员恢复实际写成功、随后回读失败。补偿必须拿到本请求确认
//     的写后镜像并回退到接受前的 suspended 快照（reactivateSuspendedLocked
//     当前丢 Changed，written=nil → 不回退）。
//   - A1-11：addMembershipFromSnapshot 不得再保留「替身无结果能力 → 旧推断」
//     回落（AST 断言），否则非结果能力的替身仍会把推断写入当补偿指纹。

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2r11SuspendedReactivatorWithResultRepo 对应生产仓储的暂停行恢复结果接口。
type p2r11SuspendedReactivatorWithResultRepo interface {
	ReactivateSuspendedWithResult(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

// p2r11ReactivateReadbackFailRepo 包住真实仓储：恢复写入（含真实回读）成功后，
// 对前 N 次调用返回「回读失败」，模拟「写已提交、随后回读报错」。
type p2r11ReactivateReadbackFailRepo struct {
	interfaces.TenantMemberRepository
	reactivator        p2r11SuspendedReactivatorWithResultRepo
	conditionalRestore p2ExtConditionalRestoreRepo
	conditionalPurge   p2ExtConditionalPurgeRepo
	failRemaining      int
}

func (r *p2r11ReactivateReadbackFailRepo) ReactivateSuspendedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	result, err := r.reactivator.ReactivateSuspendedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
	if err != nil {
		return result, err
	}
	if r.failRemaining > 0 {
		r.failRemaining--
		// 恢复已经提交，这里只伪造随后的回读失败；Changed/After 必须照常返回。
		return result, errors.New("reactivate suspended membership read-back failed (injected)")
	}
	return result, nil
}

// RestoreInvitationMembershipIfUnchanged 转发真实仓储的条件恢复（A1-10 的补偿
// 前提，PITFALLS D-7：替身不得因缺可选能力让生产退回旧路径或跳过补偿）。
func (r *p2r11ReactivateReadbackFailRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context,
	previous *types.TenantMember,
	written *types.TenantMember,
) error {
	return r.conditionalRestore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

// PurgeInvitationMembershipIfUnchanged 转发真实仓储的条件清理，保持同一份
// 仓储替身契约完整（本批用例走恢复路径，清理路径仅供未来复用）。
func (r *p2r11ReactivateReadbackFailRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context,
	userID string,
	tenantID uint64,
	written *types.TenantMember,
) error {
	return r.conditionalPurge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// A1-9（预期红）：激活 UPDATE 成功；回读前另一位管理员把角色改为 owner。
// 补偿指纹必须是本次 UPDATE 写出的 admin/active，不得用回读到的 owner；
// mark 失败后补偿 no-op，owner 保留、邀请 pending。
func TestP2R11A1ConcurrentRoleBeforeReadbackNotCompensated(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-9"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	// 激活 UPDATE（status=active, role=admin）之后、仓储回读之前，模拟另一位
	// 管理员独立把角色改为 owner。触发器的第二次写入不符合 WHEN，不会递归。
	require.NoError(t, env.db.Exec(`
CREATE TRIGGER p2r11_a1_9_concurrent_role
AFTER UPDATE ON tenant_members
WHEN NEW.status = 'active' AND NEW.role = 'admin'
BEGIN
	UPDATE tenant_members SET role = 'owner' WHERE id = NEW.id;
END`).Error)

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
	require.Equal(t, types.TenantRoleOwner, row.Role,
		"回读前并发写入的 owner 不得被补偿回退（After 必须是本次 UPDATE 写出的状态），实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.False(t, row.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// A1-10（预期红）：暂停成员恢复写成功、回读失败时，补偿必须按写后镜像
// 回退到接受前 suspended 快照；邀请 pending，补偿后可重试成功。
func TestP2R11A1SuspendedReadbackFailureCompensates(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-10"
	env.seedUser(t, userID)

	originalJoinedAt := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	originalInviter := "p2-r11-a1-10-inviter"
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusSuspended,
		originalJoinedAt, &originalInviter)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	reactivator, ok := realRepo.(p2r11SuspendedReactivatorWithResultRepo)
	require.True(t, ok, "真实仓储必须实现 ReactivateSuspendedWithResult")
	conditionalRestore, ok := realRepo.(p2ExtConditionalRestoreRepo)
	require.True(t, ok, "真实仓储必须实现 RestoreInvitationMembershipIfUnchanged")
	conditionalPurge, ok := realRepo.(p2ExtConditionalPurgeRepo)
	require.True(t, ok, "真实仓储必须实现 PurgeInvitationMembershipIfUnchanged")
	wrapped := &p2r11ReactivateReadbackFailRepo{
		TenantMemberRepository: realRepo,
		reactivator:            reactivator,
		conditionalRestore:     conditionalRestore,
		conditionalPurge:       conditionalPurge,
		failRemaining:          1,
	}
	members := NewTenantMemberService(
		wrapped, nil, apprepo.NewUserRepository(env.db), nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "回读失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantMemberStatusSuspended, row.Status,
		"恢复写成功、回读失败时必须按写后镜像回退到接受前 suspended，实际 row=%+v", row)
	require.Equal(t, types.TenantRoleViewer, row.Role,
		"角色必须回到接受前快照 viewer")
	require.False(t, row.DeletedAt.Valid)
	require.WithinDuration(t, originalJoinedAt, row.JoinedAt, time.Second)
	require.NotNil(t, row.InvitedBy)
	require.Equal(t, originalInviter, *row.InvitedBy, "invited_by 必须回到接受前快照")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "补偿后同一邀请必须可重试成功")
	require.NotNil(t, member)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// A1-11（预期红）：addMembershipFromSnapshot 不得再回落旧的无结果复活接口。
// 用 AST 断言，避免依赖注释措辞。
func TestP2R11A1ReviveInferenceFallbackRemoved(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "tenant_invitation_compensation.go", nil, 0)
	require.NoError(t, err)

	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		decl, ok := decl.(*ast.FuncDecl)
		if ok && decl.Name.Name == "addMembershipFromSnapshot" {
			fn = decl
		}
	}
	require.NotNil(t, fn, "tenant_invitation_compensation.go 必须存在 addMembershipFromSnapshot")

	var fallbackAt []string
	ast.Inspect(fn, func(n ast.Node) bool {
		assertExpr, ok := n.(*ast.TypeAssertExpr)
		if !ok {
			return true
		}
		ident, ok := assertExpr.Type.(*ast.Ident)
		if ok && ident.Name == "invitationMembershipReviver" {
			fallbackAt = append(fallbackAt, fset.Position(n.Pos()).String())
		}
		return true
	})
	require.Empty(t, fallbackAt,
		"addMembershipFromSnapshot 不得保留『替身无结果能力 → 旧推断』回落（A1-11），发现于 %v", fallbackAt)
}
