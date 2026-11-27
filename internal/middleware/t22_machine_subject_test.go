package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段：机器主体在认证层的身份映射（D43/AC-31）。
// IM 侧另有 im 包用例；这里验证 MCP endpoint 与 API key 两种机器入口。

type t22MCPEndpointService struct {
	interfaces.MCPEndpointService
	ep *types.MCPEndpoint
}

func (f *t22MCPEndpointService) Authenticate(
	context.Context, string, string,
) (*types.MCPEndpoint, error) {
	return f.ep, nil
}

type t22UserService struct {
	interfaces.UserService
}

func (t22UserService) GetUserByTenantID(context.Context, uint64) (*types.User, error) {
	return &types.User{ID: "system-1", Username: "system-1", IsActive: true}, nil
}

func t22GinContext(method, target string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(method, target, nil)
	return c, recorder
}

// TestT22MCPEndpointAuthBuildsMachineViewer 覆盖 AC-31：
// MCP endpoint 认证后是「非 web 主体 + viewer」，这正是全集解析走全员组的输入。
func TestT22MCPEndpointAuthBuildsMachineViewer(t *testing.T) {
	ep := &types.MCPEndpoint{ID: "ep1", TenantID: 42}
	c, _ := t22GinContext(http.MethodPost, "/mcp/ep1")
	c.Params = gin.Params{{Key: "endpoint_id", Value: "ep1"}}
	c.Request.Header.Set("Authorization", "Bearer t22-token")

	MCPEndpointAuth(
		&t22MCPEndpointService{ep: ep},
		&fakeTenantService{tenant: &types.Tenant{ID: 42}},
	)(c)

	ctx := c.Request.Context()
	caller := types.CallerFromContext(ctx)
	assert.Equal(t, uint64(42), caller.TenantID)
	assert.Equal(t, types.TenantRoleViewer, caller.Role, "机器主体默认 viewer")

	principal, ok := types.PrincipalFromContext(ctx)
	require.True(t, ok)
	assert.Equal(t, types.PrincipalMCPEndpoint, principal.Type)

	scope, ok := types.TenantAPIKeyScopeFromContext(ctx)
	require.True(t, ok)
	assert.False(t, scope.FullAccess, "MCP endpoint 不得拿到 full-access")
	assert.Equal(t, types.AuthSourceMCPEndpoint, types.PrincipalAuthSourceFromContext(ctx))
}

// TestT22APIKeyRestrictedIsViewerFullAccessIsOwner 覆盖 AC-31：
// 受限 API key = viewer（机器主体走全员组）；full-access key = owner。
func TestT22APIKeyRestrictedIsViewerFullAccessIsOwner(t *testing.T) {
	tenantSvc := &fakeTenantService{tenant: &types.Tenant{ID: 42}}

	t.Run("restricted", func(t *testing.T) {
		c, _ := t22GinContext(http.MethodGet, "/api/v1/knowledge-bases")
		key := &types.TenantAPIKey{ID: 5, ScopeType: types.APIKeyScopeTenant, FullAccess: false}
		attachAPIKeyAuthContext(c, tenantSvc, t22UserService{}, 42, key)

		caller := types.CallerFromContext(c.Request.Context())
		assert.Equal(t, types.TenantRoleViewer, caller.Role)
		principal, ok := types.PrincipalFromContext(c.Request.Context())
		require.True(t, ok)
		assert.NotEqual(t, types.PrincipalWebUser, principal.Type, "API key 是机器主体")
		scope, ok := types.TenantAPIKeyScopeFromContext(c.Request.Context())
		require.True(t, ok)
		assert.False(t, scope.FullAccess)
	})

	t.Run("full_access", func(t *testing.T) {
		c, _ := t22GinContext(http.MethodGet, "/api/v1/knowledge-bases")
		key := &types.TenantAPIKey{ID: 6, ScopeType: types.APIKeyScopeTenant, FullAccess: true}
		attachAPIKeyAuthContext(c, tenantSvc, t22UserService{}, 42, key)

		caller := types.CallerFromContext(c.Request.Context())
		assert.Equal(t, types.TenantRoleOwner, caller.Role,
			"full-access API key 必须提升为 owner")
		scope, ok := types.TenantAPIKeyScopeFromContext(c.Request.Context())
		require.True(t, ok)
		assert.True(t, scope.FullAccess)
	})
}
