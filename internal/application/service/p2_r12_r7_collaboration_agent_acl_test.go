package service

// P2 fix_round 12 R12-R7 红阶段（R7-3）。
//
// 来源：06-review-fixes.md「P2 R12-R7」R7-3。协作委派必须在三条路径上复核
// agent 读权限：
//   - spawn 解析（resolveDelegated）；
//   - worker 每轮工具执行 guard；
//   - agent_collaboration_recovery.go 的恢复路径。
// 未授权/解析器缺失一律 fail-closed；已授权 agent 放行。
//
// 红阶段预期：resolveDelegated 当前不查 ACL → 未授权与缺解析器均成功；
// worker/recovery 源码无 access.CheckAgentRead → RED。已授权守卫绿。

import (
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// R7-3-1（预期红）：解析器缺失时必须 fail-closed。
func TestP2R12R7CollaborationResolveDelegatedFailsClosedWithoutResolver(t *testing.T) {
	s, _, _, ctx := collaborationService(t)

	_, err := s.resolveDelegated(ctx, "a", types.AssistantAccessReadOnly, false)
	require.Error(t, err, "缺少 agent 读解析器时不得委派（fail-closed）")
}

// R7-3-2（预期红）：viewer 对未授权 agent spawn 必须拒绝。
func TestP2R12R7CollaborationResolveDelegatedRejectsUnlistedAgent(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	ctx = access.WithKBReadACL(ctx, &stubServiceKBACL{
		effective: types.EffectiveAccess{
			AgentIDs: map[string]struct{}{"other-agent": {}},
		},
	})

	_, err := s.resolveDelegated(ctx, "a", types.AssistantAccessReadOnly, false)
	require.Error(t, err, "有效集合外的 agent 不得被委派")
}

// R7-3 守卫（预期绿）：已授权 agent 正常放行。
func TestP2R12R7CollaborationResolveDelegatedAllowsAuthorizedAgent(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	ctx = access.WithKBReadACL(ctx, allowAllServiceTestACL{})

	snapshot, err := s.resolveDelegated(ctx, "a", types.AssistantAccessReadOnly, false)
	require.NoError(t, err, "有效集合内 agent 应允许委派")
	require.NotEmpty(t, snapshot)
}

// R7-3-3（预期红）：worker 每轮复核与 recovery 都必须调用 access.CheckAgentRead。
func TestP2R12R7CollaborationWorkerAndRecoveryRecheckAgentRead(t *testing.T) {
	for _, file := range []string{
		"agent_collaboration.go",
		"agent_collaboration_recovery.go",
	} {
		src, err := os.ReadFile(file)
		require.NoError(t, err, "读取 %s", file)
		require.Contains(t, string(src), "access.CheckAgentRead(",
			"%s 必须在 worker/恢复路径复核 agent 读权限", file)
	}
}
