package router

// CP3 修复轮红阶段（A5/A6/A9）：
//   - A5：裸物理路径（非 resource://）也要按 tenant location 反查已登记
//     资源；命中 KB 绑定时必须过读 ACL，未授权拒绝、已授权放行。
//   - A6：按调用者判定的 /files 与 embed files 成功响应不得允许共享缓存。
//   - A9：已注册且无 KB 绑定的资源，租户以 resource.TenantID 为权威；
//     物理路径首段数字不等于租户时不得误判 403（未注册路径仍校验路径租户）。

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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cp3FilesKB        = "kb-cp3-files"
	cp3BarePhysical   = "local://42/knowledge/cp3/source.pdf"
	cp3CloudPhysical  = "local://9999/knowledge/cp3/cloud.pdf"
	cp3OrphanPhysical = "local://9999/knowledge/cp3/orphan.pdf"
)

// cp3ServeFiles 用给定的引用/ACL/目录跑真实 /files 路由，返回状态码、
// 是否打开存储以及响应头。
func cp3ServeFiles(
	t *testing.T,
	acl access.KBReadACL,
	catalog interfaces.ResourceCatalog,
	reference string,
) (int, bool, http.Header) {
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
		http.MethodGet, "/files?file_path="+url.QueryEscape(reference), nil)
	req = req.WithContext(t21FileContext(acl))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder.Code, called, recorder.Header()
}

func cp3ACL(kbIDs ...string) *kbReadGuardStubACL {
	set := make(map[string]struct{}, len(kbIDs))
	for _, id := range kbIDs {
		set[id] = struct{}{}
	}
	return &kbReadGuardStubACL{effective: types.EffectiveAccess{KBIDs: set}}
}

// TestCP3P1bFilesRejectsUnreadableBarePhysicalPath 覆盖 A5/M-3：
// 物理路径字面量命中已登记资源并绑定 KB，未授权必须 403 且不打开存储；
// 当前实现只在 resource:// 句柄时反查，裸路径直接按路径租户放行（红）。
func TestCP3P1bFilesRejectsUnreadableBarePhysicalPath(t *testing.T) {
	catalog := &stubResourceCatalog{
		fileBindings: &types.MessageFileBindings{KnowledgeBaseIDs: []string{cp3FilesKB}},
	}
	code, called, _ := cp3ServeFiles(t, cp3ACL(), catalog, cp3BarePhysical)

	assert.False(t, called, "未授权 KB 绑定文件不得打开存储")
	assert.Equal(t, http.StatusForbidden, code,
		"裸物理路径命中 KB 绑定后必须过读 ACL，不能只校验路径租户")
}

// TestCP3P1bFilesServesReadableBarePhysicalPath 是 A5 对照：已授权放行。
func TestCP3P1bFilesServesReadableBarePhysicalPath(t *testing.T) {
	catalog := &stubResourceCatalog{
		fileBindings: &types.MessageFileBindings{KnowledgeBaseIDs: []string{cp3FilesKB}},
	}
	code, called, _ := cp3ServeFiles(t, cp3ACL(cp3FilesKB), catalog, cp3BarePhysical)

	assert.True(t, called, "已授权 KB 绑定的物理路径应照常读取")
	assert.Equal(t, http.StatusOK, code)
}

// TestCP3P1bFilesKeepsPathTenantFallbackForUnregisteredPath 是 A5 守卫：
// 反查不到任何 KB 绑定时保留既有的路径租户校验（同租户照常放行）。
func TestCP3P1bFilesKeepsPathTenantFallbackForUnregisteredPath(t *testing.T) {
	catalog := &stubResourceCatalog{}
	code, called, _ := cp3ServeFiles(t, cp3ACL(), catalog, cp3BarePhysical)

	assert.True(t, called, "非 KB 绑定路径沿用路径租户校验后应放行")
	assert.Equal(t, http.StatusOK, code)
}

// TestCP3P1bFilesCachesPrivately 覆盖 A6/M-4：按调用者判定的成功响应不得
// 使用 public 共享缓存，避免 CDN/网关把某位用户的 200 复用给无权限用户。
func TestCP3P1bFilesCachesPrivately(t *testing.T) {
	code, called, header := cp3ServeFiles(t, cp3ACL(t21KBSecret), t21BoundFileCatalog(), t21ResourceRef)
	require.True(t, called)
	require.Equal(t, http.StatusOK, code)

	cacheControl := strings.ToLower(header.Get("Cache-Control"))
	assert.NotContains(t, cacheControl, "public",
		"按调用者判定的文件响应不得声明 public 共享缓存")
	assert.Contains(t, cacheControl, "private",
		"按调用者判定的文件响应应使用私有缓存语义")
}

func cp3ServeEmbedFile(
	t *testing.T,
	acl access.KBReadACL,
) (int, bool, http.Header) {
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
		"/api/v1/embed/cp3-ch/files?file_path="+url.QueryEscape(t21ResourceRef), nil)
	ctx := context.WithValue(t21FileContext(acl), types.EmbedChannelContextKey,
		&types.EmbedChannel{ID: "cp3-ch", TenantID: t21FilesTenant})
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder.Code, called, recorder.Header()
}

// TestCP3P1bEmbedFilesCachesPrivately 覆盖 A6/M-4：embed 文件面同 /files。
func TestCP3P1bEmbedFilesCachesPrivately(t *testing.T) {
	code, called, header := cp3ServeEmbedFile(t, cp3ACL(t21KBSecret))
	require.True(t, called)
	require.Equal(t, http.StatusOK, code)

	cacheControl := strings.ToLower(header.Get("Cache-Control"))
	assert.NotContains(t, cacheControl, "public",
		"embed 按调用者判定的文件响应不得声明 public 共享缓存")
	assert.Contains(t, cacheControl, "private",
		"embed 按调用者判定的文件响应应使用私有缓存语义")
}

// TestCP3P1bFilesServesRegisteredResourceWithCloudLayoutPath 覆盖 A9/F1：
// 已注册且无 KB 绑定的资源，租户以 resource.TenantID 为权威；物理路径
// 首个数字段不是租户（云布局风格）时不得再按路径租户误判 403。
func TestCP3P1bFilesServesRegisteredResourceWithCloudLayoutPath(t *testing.T) {
	catalog := &stubResourceCatalog{
		resource: &types.StoredResource{
			ID:           "resource-cp3-cloud",
			TenantID:     t21FilesTenant,
			PhysicalPath: cp3CloudPhysical,
		},
	}
	code, called, _ := cp3ServeFiles(t, cp3ACL(), catalog, t21ResourceRef)

	assert.True(t, called, "本租户无 KB 绑定资源应照常读取")
	assert.Equal(t, http.StatusOK, code,
		"已注册资源的租户以 resource.TenantID 为权威，不得按物理路径首段数字误拒")
}

// TestCP3P1bFilesStillValidatesPathTenantForUnregisteredReference 是 A9 守卫：
// 未注册路径仍必须校验路径租户（此处 9999≠42 应 403）。
func TestCP3P1bFilesStillValidatesPathTenantForUnregisteredReference(t *testing.T) {
	catalog := &stubResourceCatalog{}
	code, called, _ := cp3ServeFiles(t, cp3ACL(), catalog, cp3OrphanPhysical)

	assert.False(t, called, "未注册且租户不匹配的路径不得打开存储")
	assert.Equal(t, http.StatusForbidden, code)
}
