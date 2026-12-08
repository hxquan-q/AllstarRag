package service

// P2 fix_round 12 R12-R7 红阶段/复验（R7-3）。
//
// 来源：06-review-fixes.md「P2 R12-R7」R7-3。协作委派必须在三条路径上复核
// agent 读权限：
//   - spawn 解析（resolveDelegated）；
//   - worker 每轮工具执行 guard（含 Inherited 分支）；
//   - agent_collaboration_recovery.go 的恢复路径。
// 未授权/解析器缺失一律 fail-closed；已授权 agent 放行。

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// r7BareCollaborationCtx 与 collaborationService 相同的身份，但不挂 ACL
// 解析器，用于验证 fail-closed。
func r7BareCollaborationCtx() context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "u")
	ctx = types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "u", Role: types.TenantRoleContributor})
	return types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "u"})
}

// R7-3-1：解析器缺失时必须 fail-closed。
func TestP2R12R7CollaborationResolveDelegatedFailsClosedWithoutResolver(t *testing.T) {
	s, _, _, _ := collaborationService(t)

	_, err := s.resolveDelegated(r7BareCollaborationCtx(), "a", types.AssistantAccessReadOnly, false)
	require.Error(t, err, "缺少 agent 读解析器时不得委派（fail-closed）")
}

// R7-3-2：viewer 对未授权 agent spawn 必须拒绝。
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

// R7-3 守卫：已授权 agent 正常放行。
func TestP2R12R7CollaborationResolveDelegatedAllowsAuthorizedAgent(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	ctx = access.WithKBReadACL(ctx, allowAllServiceTestACL{})

	snapshot, err := s.resolveDelegated(ctx, "a", types.AssistantAccessReadOnly, false)
	require.NoError(t, err, "有效集合内 agent 应允许委派")
	require.NotEmpty(t, snapshot)
}

// R7-3-3（监管者要求的行为用例）：继承模式（Inherited != nil）worker 在
// agent 不在有效集合时，每轮工具执行 guard 必须失败且不执行工具。
func TestP2R12R7InheritedWorkerRechecksAgentRead(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "r7-inherited", ID: "m"}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, scope))
	snapshot, err := s.resolveDelegated(ctx, "a", types.AssistantAccessAutoWrite, false)
	require.NoError(t, err)
	_, err = s.Runtime.Spawn(ctx, scope, "spawn", "one", "a", snapshot, "q")
	require.NoError(t, err)
	require.NoError(t, s.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		v := g.Members[0].Runs[0]
		v.State = "running"
		v.Owner = "owner"
		v.Lease = time.Now().Add(time.Minute)
		return nil
	}))
	g, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	work := &collaboration.Work{Scope: scope, Member: *g.Members[0], Run: *g.Members[0].Runs[0]}

	// 覆盖为 Inherited 快照；worker guard 应按 saved.Agent 复核 ACL。
	cfg := delegatedConfig{
		Agent: types.CustomAgent{
			ID: "a", TenantID: 7,
			Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
		},
		Access: types.AssistantAccessAutoWrite,
		Inherited: &inheritedAgentConfig{
			Config:    types.AgentConfig{},
			ModelID:   "model",
			ToolNames: []string{"safe_tool"},
		},
	}
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	work.Member.ConfigJSON = string(data)

	b := &collaboration.Binding{Runtime: s.Runtime, Scope: scope, Child: work}
	restricted := access.WithKBReadACL(ctx, &stubServiceKBACL{
		effective: types.EffectiveAccess{
			AgentIDs: map[string]struct{}{"other-agent": {}},
		},
	})
	r := tools.NewToolRegistry()
	tool := &collaborationWriteTool{
		BaseTool: tools.NewBaseTool("safe_tool", "d", json.RawMessage(`{"type":"object"}`)),
	}
	r.RegisterTool(tool)
	require.NoError(t, s.attach(
		collaboration.WithBinding(restricted, b),
		&agent.AgentEngine{}, r, &types.AgentConfig{}, "child", "cm",
	))

	_, err = r.ExecuteTool(restricted, "safe_tool", json.RawMessage(`{}`))
	require.ErrorContains(t, err, "agent is not readable by the delegating user",
		"继承模式 worker 每轮必须复核 agent 读权限")
	require.False(t, tool.called, "未授权时不得执行工具")
}

// r7ReadSource 读取 service 包源文件。
func r7ReadSource(t *testing.T, file string) string {
	t.Helper()
	src, err := os.ReadFile(file)
	require.NoError(t, err, "读取 %s", file)
	return string(src)
}

// r7BraceBody 从 open 位置的 '{' 开始做括号配对，返回含花括号的函数体。
func r7BraceBody(t *testing.T, text string, open int) string {
	t.Helper()
	require.Equal(t, byte('{'), text[open], "括号定位错误")
	depth := 0
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[open : i+1]
			}
		}
	}
	t.Fatalf("花括号未闭合")
	return ""
}

// r7FunctionBody 按函数名提取（含花括号）函数体。
func r7FunctionBody(t *testing.T, text, funcName string) string {
	t.Helper()
	for _, marker := range []string{
		"func (s *AgentCollaboration) " + funcName + "(",
		"func " + funcName + "(",
	} {
		if idx := strings.Index(text, marker); idx >= 0 {
			open := strings.Index(text[idx:], "{")
			require.GreaterOrEqual(t, open, 0, "%s 缺少函数体", funcName)
			return r7BraceBody(t, text, idx+open)
		}
	}
	t.Fatalf("找不到函数 %s", funcName)
	return ""
}

// r7SetExecutionGuards 提取文件里所有 SetExecutionGuard 闭包体。
func r7SetExecutionGuards(t *testing.T, text string) []string {
	t.Helper()
	const marker = "registry.SetExecutionGuard(func("
	var out []string
	for offset := 0; ; {
		idx := strings.Index(text[offset:], marker)
		if idx < 0 {
			return out
		}
		start := offset + idx
		open := strings.Index(text[start:], "{")
		require.GreaterOrEqual(t, open, 0, "SetExecutionGuard 缺少闭包体")
		out = append(out, r7BraceBody(t, text, start+open))
		offset = start + open
	}
}

// R7-3-4：按函数/分支定位——resolve、worker Inherited guard、recovery 各一处。
func TestP2R12R7CollaborationWorkerAndRecoveryRecheckAgentRead(t *testing.T) {
	collab := r7ReadSource(t, "agent_collaboration.go")
	resolve := r7FunctionBody(t, collab, "resolveDelegated")
	require.Contains(t, resolve, "access.CheckAgentRead(",
		"resolveDelegated 必须复核 agent 读权限")

	guards := r7SetExecutionGuards(t, collab)
	workerGuard := ""
	for _, guard := range guards {
		if strings.Contains(guard, "access.CheckAgentRead(") {
			workerGuard = guard
			break
		}
	}
	require.NotEmpty(t, workerGuard,
		"worker 每轮执行 guard（含 Inherited 分支）必须调用 access.CheckAgentRead")

	recovery := r7ReadSource(t, "agent_collaboration_recovery.go")
	resume := r7FunctionBody(t, recovery, "resumeParent")
	require.Contains(t, resume, "access.CheckAgentRead(",
		"recovery resumeParent 必须复核 agent 读权限")
}
