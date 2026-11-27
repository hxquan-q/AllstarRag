package router

// T21 红阶段：文件直取入口必须先按资源反查所属知识库，再过 KB 读 ACL。
// 路径租户 / embed 通道租户相同不足以放行；解析器缺失或报错一律拒绝（AC-28/D41/AC-29）。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	t21FilesTenant  = uint64(42)
	t21ResourceRef  = "resource://AbCdEfGhIjKlMnOpQrStUv"
	t21ResourcePath = "local://42/knowledge/t21/a.png"
	t21KBSecret     = "kb-t21-secret"
)

func t21FileContext(acl access.KBReadACL) context.Context {
	ctx := context.WithValue(
		context.Background(), types.TenantInfoContextKey, &types.Tenant{ID: t21FilesTenant})
	ctx = context.WithValue(ctx, types.TenantIDContextKey, t21FilesTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: t21FilesTenant, UserID: "t21-user", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func t21BoundFileCatalog() *stubResourceCatalog {
	return &stubResourceCatalog{
		resource: &types.StoredResource{
			ID:           "resource-t21",
			TenantID:     t21FilesTenant,
			PhysicalPath: t21ResourcePath,
		},
		fileBindings: &types.MessageFileBindings{
			KnowledgeBaseIDs: []string{t21KBSecret},
		},
	}
}

// t21ServeFiles runs the real /files route with the given ACL and catalog.
func t21ServeFiles(t *testing.T, acl access.KBReadACL, catalog interfaces.ResourceCatalog) (int, bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Setenv("STORAGE_TYPE", "local")

	called := false
	engine := gin.New()
	serveFilesWithResources(engine, &stubFileService{
		getFile: func(context.Context, string) (io.ReadCloser, error) {
			called = true
			return io.NopCloser(strings.NewReader("payload")), nil
		},
	}, nil, catalog)

	req := httptest.NewRequest(
		http.MethodGet, "/files?file_path="+url.QueryEscape(t21ResourceRef), nil)
	req = req.WithContext(t21FileContext(acl))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder.Code, called
}

func TestT21FilesRejectsUnreadableKBResource(t *testing.T) {
	code, called := t21ServeFiles(t, &kbReadGuardStubACL{effective: types.EffectiveAccess{}},
		t21BoundFileCatalog())
	require.False(t, called, "未授权 KB 的文件不得打开存储")
	require.Equal(t, http.StatusForbidden, code,
		"仅凭路径租户不得放行 KB 资源")
}

func TestT21FilesServesReadableKBResource(t *testing.T) {
	code, called := t21ServeFiles(t, &kbReadGuardStubACL{
		effective: types.EffectiveAccess{KBIDs: map[string]struct{}{t21KBSecret: {}}},
	}, t21BoundFileCatalog())
	require.True(t, called, "已授权 KB 的文件必须正常读取")
	require.Equal(t, http.StatusOK, code)
}

func TestT21FilesFailsClosedWithoutACLResolver(t *testing.T) {
	code, called := t21ServeFiles(t, nil, t21BoundFileCatalog())
	require.False(t, called, "解析器缺失不得回退为放行")
	require.NotEqual(t, http.StatusOK, code)
}

func TestT21FilesFailsClosedWhenBindingLookupUnavailable(t *testing.T) {
	// 资源已解析但目录不提供 KB 反查能力时，不能假定它不属于任何 KB。
	catalog := &t21CatalogWithoutBindings{resource: &types.StoredResource{
		ID:           "resource-t21",
		TenantID:     t21FilesTenant,
		PhysicalPath: t21ResourcePath,
	}}
	code, called := t21ServeFiles(t, &kbReadGuardStubACL{effective: types.EffectiveAccess{}}, catalog)
	require.False(t, called)
	require.NotEqual(t, http.StatusOK, code)
}

func t21ServeEmbedFile(t *testing.T, acl access.KBReadACL) (int, bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Setenv("STORAGE_TYPE", "local")

	called := false
	engine := gin.New()
	engine.GET("/api/v1/embed/:channel_id/files",
		newFileServeHandler(&stubFileService{
			getFile: func(context.Context, string) (io.ReadCloser, error) {
				called = true
				return io.NopCloser(strings.NewReader("payload")), nil
			},
		}, nil, t21BoundFileCatalog()))

	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/embed/ch-t21/files?file_path="+url.QueryEscape(t21ResourceRef), nil)
	ctx := context.WithValue(t21FileContext(acl), types.EmbedChannelContextKey,
		&types.EmbedChannel{ID: "ch-t21", TenantID: t21FilesTenant})
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder.Code, called
}

func TestT21EmbedFilesRejectsUnreadableKBResource(t *testing.T) {
	code, called := t21ServeEmbedFile(t, &kbReadGuardStubACL{effective: types.EffectiveAccess{}})
	require.False(t, called, "embed 通道租户相同不得替代 KB 授权")
	require.Equal(t, http.StatusForbidden, code)
}

func TestT21EmbedFilesServesReadableKBResource(t *testing.T) {
	code, called := t21ServeEmbedFile(t, &kbReadGuardStubACL{
		effective: types.EffectiveAccess{KBIDs: map[string]struct{}{t21KBSecret: {}}},
	})
	require.True(t, called)
	require.Equal(t, http.StatusOK, code)
}

// t21CatalogWithoutBindings 只实现资源解析，不实现 MessageFileBindingLookup。
type t21CatalogWithoutBindings struct {
	interfaces.ResourceCatalog
	resource *types.StoredResource
}

func (c *t21CatalogWithoutBindings) ResolvePath(
	context.Context, string,
) (string, *types.StoredResource, error) {
	return c.resource.PhysicalPath, c.resource, nil
}
