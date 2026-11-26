package router

// T06：MCP 公共面（/mcp/:endpoint_id）在 MCPEndpointAuth 之后挂载 KB 读 ACL。
// 用一个「只授权别的 KB」的解析器直调工具，验证未授权 KB 不会因 MCP 通道被放行。
// embed 公共面无法在不构造完整 handler 的情况下动态调用，这里用源码接线守卫
// （TestT06PublicSurfaceMountsACLAfterAuth）防止回归。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/mcpserver"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type t06MCPDenyOwnACL struct{}

func (t06MCPDenyOwnACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-other": {}}}, nil
}

func TestT06MCPKnowledgeToolAppliesACL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("LOCAL_STORAGE_BASE_DIR", t.TempDir())
	srv := mcpserver.NewServer(&protocolKBService{}, nil, nil, &protocolWikiService{}, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil)
	r := NewRouter(RouterParams{
		Config: &config.Config{Tenant: &config.TenantConfig{}}, SystemHandler: &handler.SystemHandler{},
		MCPServer: srv, MCPEndpointService: &protocolEndpointService{}, TenantService: &protocolTenantService{},
		KBReadACL: t06MCPDenyOwnACL{},
	})

	call := func(method string, params map[string]any) map[string]any {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, handler.MCPEndpointPath+"ep-1", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		raw := w.Body.String()
		for _, line := range strings.Split(raw, "\n") {
			if strings.HasPrefix(line, "data:") {
				raw = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				break
			}
		}
		var response map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &response), raw)
		return response
	}

	listed := call("tools/call", map[string]any{
		"name": types.MCPEndpointToolListKnowledgeBases, "arguments": map[string]any{},
	})
	require.Nil(t, listed["error"], "list_knowledge_bases 不应报错")
	rows := listed["result"].(map[string]any)["structuredContent"].(map[string]any)["knowledge_bases"].([]any)
	require.Empty(t, rows, "未授权 KB 不得经 MCP 列表泄露")

	denied := call("tools/call", map[string]any{
		"name":      types.MCPEndpointToolSearchKnowledge,
		"arguments": map[string]any{"query": "fixture", "mode": "keyword", "knowledge_base_ids": []string{"kb-own"}},
	})
	result, ok := denied["result"].(map[string]any)
	require.True(t, ok, "检索应返回 result")
	require.Equal(t, true, result["isError"], "未授权 KB 的 MCP 检索必须被拒绝")
}
