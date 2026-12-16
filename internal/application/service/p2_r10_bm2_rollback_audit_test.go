package service

// P2 fix_round 10 红阶段（B-M2）：角色回滚必须补失败/回滚审计。
//
// 合并报告：tenant_invitation_accept_flow.go 在既有成员升级后 mark 失败时把
// 角色回滚，但只留了「升级成功」的审计，没有回滚事件。期望：复用现有
// AuditLogService 写一条失败/回滚审计（或等价日志事件），不能只显示成功。
//
// 守卫：正常接受（无回滚）不得产生失败审计。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2r10FindRollbackAudit 返回第一条目标为该用户且 Outcome 非 success 的审计。
func p2r10FindRollbackAudit(entries []*types.AuditLog, userID string) *types.AuditLog {
	for _, entry := range entries {
		if entry == nil || entry.Outcome == types.AuditOutcomeSuccess {
			continue
		}
		if entry.TargetUserID == userID || entry.TargetID == userID {
			return entry
		}
	}
	return nil
}

// p2r10AuditInviteService 构造带审计的邀请服务并注入开启的外壳。
func p2r10AuditInviteService(
	t *testing.T,
	repo interfaces.TenantInvitationRepository,
	members interfaces.TenantMemberService,
	audit interfaces.AuditLogService,
) interfaces.TenantInvitationService {
	t.Helper()
	svc := NewTenantInvitationService(repo, members, audit)
	setter, ok := svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	})
	require.True(t, ok, "tenantInvitationService 必须暴露 WithSingleTenantService 注入点")
	setter.WithSingleTenantService(r8Shell{enabled: true})
	return svc
}

// B-M2（预期红）：既有 viewer 被邀请升级 admin，写入成功后 mark 失败触发
// 角色回滚；必须出现一条失败/回滚审计。
func TestP2R10BM2RoleRollbackEmitsFailureAudit(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r10-bm2"
	env.seedUser(t, userID)
	env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	audit := &capturingAuditLogService{}
	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := p2r10AuditInviteService(t, repo, env.members, audit)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	// 守卫：角色已回滚（与 H3 一致的既有行为）。
	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role,
		"角色必须回滚到接受前 viewer")

	entry := p2r10FindRollbackAudit(audit.entries, userID)
	require.NotNil(t, entry,
		"角色回滚必须写一条失败/回滚审计；现有审计=%+v", audit.entries)
	require.NotEmpty(t, entry.Action, "回滚审计必须带 action")
}

// B-M2 守卫：正常接受成功时不得出现失败/回滚审计。
func TestP2R10BM2GuardSuccessfulAcceptHasNoFailureAudit(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r10-bm2-ok"
	env.seedUser(t, userID)
	env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	audit := &capturingAuditLogService{}
	svc := p2r10AuditInviteService(t, env.invRepo, env.members, audit)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err)
	require.Nil(t, p2r10FindRollbackAudit(audit.entries, userID),
		"正常成功的接受不得产生失败/回滚审计；审计=%+v", audit.entries)
}
