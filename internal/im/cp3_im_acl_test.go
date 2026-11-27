package im

// CP3 修复轮红阶段（A3/A4/A11）：
//   - A3：同租户 KB 绑定文件的「源文档类」路径（非 exports/）也应能签出；
//   - A4：同租户也要恢复 agent 的 KB 范围（AC-32 交集）；
//   - A11：IM channel 绑定的 agent 必须过机器主体有效集合，否则不得使用。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cp3IMAgentSelected(kbIDs ...string) *types.CustomAgent {
	return &types.CustomAgent{
		ID:       "agent-1",
		TenantID: 1,
		Config: types.CustomAgentConfig{
			KBSelectionMode: "selected",
			KnowledgeBases:  kbIDs,
		},
	}
}

// TestCP3P1bIMOutboundServesSameTenantSourceDocument 覆盖 A3/M-1：
// 同租户 KB 绑定的源文档（local://<tenant>/<knowledgeID>/...，不在
// exports/ 命名空间）必须按 /files 同语义放行——反查绑定 KB 并过读 ACL，
// 不得套用只服务 KB 渲染面的 exports 限制。
func TestCP3P1bIMOutboundServesSameTenantSourceDocument(t *testing.T) {
	svc, catalog, _ := t22OutboundFixture()
	catalog.physical = "local://1/knowledge-cp3/doc-source/file.pdf"
	catalog.kbIDs = []string{"kb-all"}
	ctx := t22IMContext(1, t22KBAcl{kbIDs: t22KBSet("kb-all")})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: 1}, t22AgentAllMode(), nil, "resource://cp3sourcehandle00000",
	)
	require.NoError(t, err,
		"同租户源文档类 KB 绑定文件应可签出，不得因 exports 限制被拒")
}

// TestCP3P1bIMOutboundRejectsSameTenantOutOfAgentScope 覆盖 A4/M-2：
// 同租户也要保留 agent∩KB 范围。agent 只选了 kb-locked，资源却绑定
// kb-dept（机器主体可读）时必须拒绝，否则文件内容超出 agent 授权范围。
func TestCP3P1bIMOutboundRejectsSameTenantOutOfAgentScope(t *testing.T) {
	svc, catalog, _ := t22OutboundFixture()
	catalog.physical = "local://1/exports/cp3/file.pdf"
	catalog.kbIDs = []string{"kb-dept"}
	ctx := t22IMContext(1, t22KBAcl{kbIDs: t22KBSet("kb-dept")})
	agent := cp3IMAgentSelected("kb-locked")

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: 1}, agent, nil, "resource://cp3scopehandle00000",
	)
	require.Error(t, err,
		"资源绑定的 KB 不在 agent 范围内时必须拒绝（同租户也要取交集）")
}

// TestCP3P1bIMHandleMessageSkipsUnreadableBoundAgent 覆盖 A11/L16：
// channel 绑定的 agent 不在机器主体有效集合内时，/info 不得展示该 agent
// 的名称/配置，应按「未绑定智能体」处理。
func TestCP3P1bIMHandleMessageSkipsUnreadableBoundAgent(t *testing.T) {
	agent := t22AgentAllMode()
	agent.TenantID = 1
	agent.Name = "CP3-SECRET-AGENT-NAME"
	// ACL 只给 KB，不给 agent：CheckAgentRead 必须拒绝。
	acl := &t22DynACL{allowed: t22KBSet("kb-all")}
	fx := newT22DynFixture(t, acl, agent)

	fx.handleInfo(t)

	content := fx.adapter.firstReply(t)
	assert.NotContains(t, content, "CP3-SECRET-AGENT-NAME",
		"未授权的 channel 绑定 agent 不得通过 /info 回显")
	assert.Contains(t, content, "未绑定智能体",
		"未授权 agent 应按无 agent 处理")
}
