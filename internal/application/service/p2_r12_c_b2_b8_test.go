package service

// P2 fix_round 12 R12-C 红阶段（后端 medium B2/B3/B7/B8）。
//
//   - B2：失败审计必须使用独立 timeout，不得复用补偿已耗尽的 3s 预算；
//     补偿先、审计后。
//   - B3：分享链接角色写入后回读失败时，必须按写入结果补偿并补失败审计
//     （R11 2ec4600fa 已接入补偿；本用例锁「失败审计存在且补偿按写入结果」）。
//   - B7：ActivateInvited 0 行与「回读时已被移除」必须可区分——
//     已移除 → ErrMembershipChanged；并发已激活且角色达标 → 幂等成功。
//   - B8：生产不得再保留仅测试替身可达的无条件补偿接口
//     （invitationMembershipCompensator）；缺能力必须在写前报错。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"errors"
	"fmt"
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

// p2r12CAudit 记录审计写入时的 ctx 状态与调用顺序，并保留 capturing 的
// entries，方便断言失败审计确实落盘。
type p2r12CAudit struct {
	capturingAuditLogService
	order   *[]string
	ctxErrs []error
}

func (s *p2r12CAudit) Log(ctx context.Context, entry *types.AuditLog) error {
	if s.order != nil {
		*s.order = append(*s.order, "audit")
	}
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	return s.capturingAuditLogService.Log(ctx, entry)
}

// p2r12CB2SlowCompensator 把条件补偿实现成「在补偿预算内卡住直到 ctx 到期」，
// 复现「补偿耗尽 3s 预算后审计才执行」的真实窗口。它仍然实现生产要求的
// scoped compensator 契约，因此不是「缺能力」场景。
type p2r12CB2SlowCompensator struct {
	*tenantMemberService
	order       *[]string
	compensated bool
}

func (s *p2r12CB2SlowCompensator) compensateInvitationMembershipForWrite(
	ctx context.Context,
	_ string,
	_ uint64,
	_ *types.TenantMember,
	_ *types.TenantMember,
) error {
	<-ctx.Done()
	s.compensated = true
	*s.order = append(*s.order, "compensate")
	return nil
}

var _ invitationMembershipScopedCompensator = (*p2r12CB2SlowCompensator)(nil)

// B2（预期红）：补偿耗尽 3s 预算后，失败审计仍必须拿到独立、未过期的 ctx。
func TestP2R12CB2CompensationAuditUsesIndependentLiveContext(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-c-b2"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	base, ok := env.members.(*tenantMemberService)
	require.True(t, ok, "真实会员服务必须是 *tenantMemberService")
	order := make([]string, 0, 2)
	slow := &p2r12CB2SlowCompensator{tenantMemberService: base, order: &order}
	audit := &p2r12CAudit{order: &order}
	markRepo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := p2r10AuditInviteService(t, markRepo, slow, audit)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")
	require.True(t, slow.compensated, "夹具必须让补偿真正耗尽补偿预算")

	require.Equal(t, []string{"compensate", "audit"}, order,
		"必须先补偿、后写失败审计；实际顺序=%v", order)
	require.Len(t, audit.ctxErrs, 1, "必须写出一条失败审计；实际 errs=%v entries=%+v",
		audit.ctxErrs, audit.entries)
	require.NoError(t, audit.ctxErrs[0],
		"失败审计必须使用独立且未取消/未过期的 ctx，不得复用补偿已耗尽的预算；实际 ctx err=%v",
		audit.ctxErrs[0])

	entry := p2r10FindRollbackAudit(audit.entries, userID)
	require.NotNil(t, entry, "必须有失败接受审计；实际 entries=%+v", audit.entries)
	require.Equal(t, types.AuditOutcomeFailed, entry.Outcome)
}

// p2r12CB3TokenService 只做 B3 需要的转发：真实会员服务 + 一次回读失败。
// p2r11R4TokenReadbackFailMemberService 已实现该行为，这里直接复用。
func p2r12CB3TokenMembers(t *testing.T, env *r8cE1Env) interfaces.TenantMemberService {
	t.Helper()
	realMembers := NewTenantMemberService(
		apprepo.NewTenantMemberRepository(env.db), nil, apprepo.NewUserRepository(env.db), nil)
	return &p2r11R4TokenReadbackFailMemberService{
		TenantMemberService: realMembers,
		real:                realMembers,
	}
}

// B3：分享链接激活写入成功、回读失败 → 按写入结果条件补偿，并补一条失败
// 接受审计（不得只留下角色升级成功审计）。
func TestP2R12CB3TokenReadbackFailureEmitsFailureAudit(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-c-b3"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	share, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleAdmin, nil, "")
	require.NoError(t, err, "创建分享链接")
	require.NotEmpty(t, plain)

	audit := &p2r12CAudit{}
	members := p2r12CB3TokenMembers(t, env)
	svc := p2r10AuditInviteService(t, env.invRepo, members, audit)

	_, err = svc.AcceptByToken(context.Background(), plain, userID)
	require.Error(t, err, "激活写入后回读失败时接受必须报错")

	// 补偿必须按本请求确认的写入执行：行回到邀请前的 invited/viewer。
	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantMemberStatusInvited, rows[0].Status,
		"回读失败后必须按写入结果补偿回 invited，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantRoleViewer, rows[0].Role)

	entry := p2r10FindRollbackAudit(audit.entries, userID)
	require.NotNil(t, entry,
		"分享链接写入成功、回读失败时必须补一条失败接受审计，不能只留成功审计；entries=%+v",
		audit.entries)
	require.Equal(t, types.AuditOutcomeFailed, entry.Outcome)

	pending, err := env.invRepo.GetByID(context.Background(), share.ID)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, types.TenantInvitationStatusPending, pending.Status,
		"失败的 token 接受不得消费分享链接")
}

// p2r12CB7MemberService 在真实激活写入前注入一次并发副作用，用来区分
// 「0 行」的两种含义。
type p2r12CB7MemberService struct {
	*tenantMemberService
	beforeActivate func()
	activations    int
}

func (s *p2r12CB7MemberService) activateInvitedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	s.activations++
	if s.beforeActivate != nil {
		fn := s.beforeActivate
		s.beforeActivate = nil
		fn()
	}
	return s.tenantMemberService.activateInvitedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
}

var _ invitedMemberActivatorWithResult = (*p2r12CB7MemberService)(nil)

// B7-1（预期红）：invited 行在激活前被并发移除 → 必须返回明确的成员变化
// 错误，不能把「0 行」当成「已是成员」。
func TestP2R12CB7ConcurrentRemovalReturnsMembershipChanged(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-c-b7-remove"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	base, ok := env.members.(*tenantMemberService)
	require.True(t, ok, "真实会员服务必须是 *tenantMemberService")
	members := &p2r12CB7MemberService{tenantMemberService: base}
	members.beforeActivate = func() {
		// 另一请求把同一行移出空间（软删），随后本请求激活匹配 0 行。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Update("deleted_at", time.Now()).Error)
	}
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "行已被移除时接受必须报错")
	require.True(t, errors.Is(err, ErrMembershipChanged),
		"已移除必须返回明确的 ErrMembershipChanged（可重试），实际 err=%v", err)
	require.False(t, errors.Is(err, ErrMembershipAlreadyExists),
		"已移除不得被当成「已是成员」的 0 行幂等结果，实际 err=%v", err)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// B7-2（预期红）：另一请求已把 invited 行激活为 active（角色达到邀请级别）
// → 0 行应按并发已达成做幂等成功，不得报「已是成员」错误。
func TestP2R12CB7ConcurrentActivationIsIdempotentSuccess(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-c-b7-active"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleViewer)

	base, ok := env.members.(*tenantMemberService)
	require.True(t, ok, "真实会员服务必须是 *tenantMemberService")
	members := &p2r12CB7MemberService{tenantMemberService: base}
	members.beforeActivate = func() {
		// 另一请求先完成激活：status invited→active，角色达到邀请级别。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Update("status", types.TenantMemberStatusActive).Error)
	}
	svc := newD1D2InviteService(t, env.invRepo, members)

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err,
		"并发已激活且角色达到邀请级别时应按幂等成功，不得报错；实际 member=%+v err=%v",
		member, err)
	require.NotNil(t, member)
	require.Equal(t, seeded.ID, member.ID)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleViewer, member.Role)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID),
		"幂等成功后邀请必须被消费")
}

// p2r12CB8LegacyOnlyMemberService 只实现旧的「无条件补偿」能力，故意不实现
// 生产要求的 scoped compensator 契约。用于锁「缺能力不得无条件补偿」。
type p2r12CB8LegacyOnlyMemberService struct {
	interfaces.TenantMemberService
}

func (s *p2r12CB8LegacyOnlyMemberService) compensateInvitationMembership(
	_ context.Context,
	_ string,
	_ uint64,
	_ *types.TenantMember,
) error {
	return errors.New("legacy unconditional compensation must not be used")
}

// B8 守卫（预期绿）：只有无条件补偿能力、没有条件补偿能力时，必须在写库前
// 报 errMembershipWriteResultUnsupported，不得先写成员再走旧补偿。
func TestP2R12CB8LegacyOnlyServiceFailsBeforeWrite(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-c-b8"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	members := &p2r12CB8LegacyOnlyMemberService{TenantMemberService: env.members}
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"缺条件补偿能力时必须写前报 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.Empty(t, env.allMemberRows(t, userID, r8DefaultTenant),
		"缺能力时不得先写入成员行")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// B8（预期红）：生产补偿文件不得再保留仅测试替身可达的无条件补偿接口。
func TestP2R12CB8LegacyUnconditionalCompensatorRemoved(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "tenant_invitation_compensation.go", nil, 0)
	require.NoError(t, err)

	var refs []string
	ast.Inspect(file, func(n ast.Node) bool {
		ident, ok := n.(*ast.Ident)
		if ok && ident.Name == "invitationMembershipCompensator" {
			refs = append(refs, fmt.Sprintf("%s:%s", fset.Position(n.Pos()), ident.Name))
		}
		return true
	})
	require.Empty(t, refs,
		"生产补偿不得保留仅测试替身可达的无条件补偿接口（B8 / PITFALLS D-7）；发现 %v", refs)
}
