package im

import (
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 票级复跑动态用例（夹具见 t22_im_entry_dynamic_fixture_test.go）。
// 红阶段守卫只证明「有注入代码」；本文件用真实 NewService + HandleMessage
// 入口证明注入在运行时生效，且缺解析器时 IM 读路径 fail-closed。

// TestT22IMEntryDynamicInfoUsesRuntimeACL 覆盖 AC-10/AC-29/AC-31、T22-4：
// 真实的 NewService + HandleMessage 入口跑完 /info，回复里只能出现机器主体
// 有效集合内的知识库；解析器收到的身份是 IM 机器 viewer。
func TestT22IMEntryDynamicInfoUsesRuntimeACL(t *testing.T) {
	agent := t22AgentAllMode()
	// A19/B-L3：零租户 agent 按未绑定处理；此用例要覆盖「有归属租户且可读」
	// 的正常绑定路径，故与 channel.TenantID 对齐（断言不变）。A11 要求 channel
	// agent 在机器主体有效集合内，这里把该 agent 一并授权，代表正常绑定。
	agent.TenantID = 1
	agent.Name = "T22 agent"
	acl := &t22DynACL{
		allowed: t22KBSet("kb-all"),
		agents:  map[string]struct{}{"agent-1": {}},
	}
	fx := newT22DynFixture(t, acl, agent)

	fx.handleInfo(t)

	content := fx.adapter.firstReply(t)
	assert.Contains(t, content, "全员知识库", "已授权知识库应出现在 /info")
	assert.NotContains(t, content, "T22-SECRET-DEPT-KB",
		"IM /info 不得列出机器主体未授权的知识库")
	assert.Zero(t, fx.kbSvc.rawLookups(),
		"/info 不得退回无 ACL 的 ListKnowledgeBasesByTenantID")

	callers := acl.snapshot()
	require.NotEmpty(t, callers, "运行时必须调用 KBReadACL 解析器")
	for _, caller := range callers {
		assert.Equal(t, uint64(1), caller.TenantID)
		assert.Equal(t, types.TenantRoleViewer, caller.Role,
			"IM 机器主体按 viewer 取全员组权限（D43）")
	}
}

// TestT22IMEntryDynamicOutboundUsesRuntimeACL 覆盖 AC-28/AC-29、T22-4：
// 出站文件沿用 HandleMessage 产出的真实会话上下文，同租户也必须过 KB ACL；
// 只有无 KB 绑定的非 KB 资源才回落路径租户校验。
func TestT22IMEntryDynamicOutboundUsesRuntimeACL(t *testing.T) {
	agent := t22AgentAllMode()
	// A19/B-L3：与 channel.TenantID 对齐，覆盖正常绑定的出站 ACL 路径；
	// A11 要求 channel agent 在机器主体有效集合内。
	agent.TenantID = 1
	acl := &t22DynACL{
		allowed: t22KBSet("kb-all"),
		agents:  map[string]struct{}{"agent-1": {}},
	}
	fx := newT22DynFixture(t, acl, agent)

	fx.handleInfo(t)
	ctx := fx.kbSvc.lastCtx()
	require.NotNil(t, ctx, "应捕获到 HandleMessage 派生的会话上下文")

	tenant := &types.Tenant{ID: 1}

	// 绑定到未授权 KB 的已注册资源：拒绝。
	require.Error(t, fx.service.authorizeOutboundResource(
		ctx, tenant, agent, nil, "resource://t22filehandle0000000",
	), "绑定到未授权 KB 的同一租户 IM 文件必须拒绝")

	// 绑定到已授权 KB：放行。
	fx.catalog.kbIDs = []string{"kb-all"}
	require.NoError(t, fx.service.authorizeOutboundResource(
		ctx, tenant, agent, nil, "resource://t22filehandle0000000",
	), "已授权知识库的 IM 文件必须照常放行")

	// 无 KB 绑定：回落路径租户校验后放行。
	fx.catalog.kbIDs = nil
	require.NoError(t, fx.service.authorizeOutboundResource(
		ctx, tenant, agent, nil, "resource://t22filehandle0000000",
	), "非 KB 绑定的同租户文件应保留既有路径租户校验")

	// 反查能力缺失：已注册资源一律拒绝，不能退化成路径租户放行。
	fx.service.resourceCatalog = &t22DynPlainCatalog{
		physical: "local://1/exports/t22/file.pdf",
		resource: &types.StoredResource{ID: "res-1", TenantID: 1},
	}
	require.Error(t, fx.service.authorizeOutboundResource(
		ctx, tenant, agent, nil, "resource://t22filehandle0000000",
	), "无法反查 KB 绑定的已注册资源必须拒绝")

	// 反查报错：错误上抛，不放行。
	fx.service.resourceCatalog = fx.catalog
	fx.catalog.bindErr = errors.New("t22: binding lookup down")
	require.Error(t, fx.service.authorizeOutboundResource(
		ctx, tenant, agent, nil, "resource://t22filehandle0000000",
	), "KB 绑定反查失败时必须 fail-closed")
}

// TestT22IMEntryDynamicFailsClosedWithoutResolver 覆盖 AC-29：
// 容器/装配没有提供解析器时，/info 不回显任何库名，出站文件即便已授权也拒绝。
func TestT22IMEntryDynamicFailsClosedWithoutResolver(t *testing.T) {
	agent := t22AgentAllMode()
	// A19/B-L3：与 channel.TenantID 对齐；缺解析器时下游读路径仍 fail-closed。
	agent.TenantID = 1
	agent.Name = "T22 agent"
	fx := newT22DynFixture(t, nil, agent)

	fx.handleInfo(t)

	content := fx.adapter.firstReply(t)
	assert.NotContains(t, content, "全员知识库",
		"缺解析器时 /info 不得回退为全租户知识库")
	assert.NotContains(t, content, "T22-SECRET-DEPT-KB")
	assert.Zero(t, fx.kbSvc.rawLookups(),
		"缺解析器时也不得退回无 ACL 的列表入口")

	ctx := fx.kbSvc.lastCtx()
	require.NotNil(t, ctx)
	fx.catalog.kbIDs = []string{"kb-all"}
	require.Error(t, fx.service.authorizeOutboundResource(
		ctx, &types.Tenant{ID: 1}, agent, nil, "resource://t22filehandle0000000",
	), "缺解析器时 IM 出站文件必须 fail-closed，即使 KB 本身已授权")
}
