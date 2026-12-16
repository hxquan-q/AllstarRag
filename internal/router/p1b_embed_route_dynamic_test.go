package router

// P1b 整体回归补测：embed 公开路由的真实中间件链
// （EmbedAuth → KBReadACL → handler）。
//
// T04/T21 只在 handler 级手动注入 EmbedChannel 上下文，绕过 EmbedAuth 与
// KBReadACL；本组用例走真实的 RegisterEmbedPublicRoutes，验证未授权 KB 的
// chunk/文件经整条链路被拒、已授权放行。EmbedAuth 使用 fake 通道解析，
// chunk 由真实 embed 服务 + 真实 ACL 判定，/files 走真实文件 handler。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	p1bEmbedTenant = uint64(43)
	p1bEmbedToken  = "p1b-publish-token"
	p1bEmbedKBOK   = "kb-p1b-embed-ok"
	p1bEmbedKBBad  = "kb-p1b-embed-secret"
	p1bResourceRef = "resource://AbCdEfGhIjKlMnOpQrStUv"
	p1bResPath     = "local://43/knowledge/p1b/a.png"
)

// p1bEmbedChannelAuthService 只用于 EmbedAuth 的 token 解析。
type p1bEmbedChannelAuthService struct {
	interfaces.EmbedChannelService
	channel *types.EmbedChannel
}

func (s *p1bEmbedChannelAuthService) LookupForEmbed(
	context.Context, string, string,
) (*types.EmbedChannel, error) {
	return s.channel, nil
}

// p1bTenantService 为 EmbedAuth 提供工作区。
type p1bTenantService struct {
	interfaces.TenantService
}

func (p1bTenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id}, nil
}

// p1bChunkService 只实现 EmbedChunk 需要的 GetChunkByIDOnly。
type p1bChunkService struct {
	interfaces.ChunkService
	chunks map[string]*types.Chunk
}

func (s *p1bChunkService) GetChunkByIDOnly(_ context.Context, id string) (*types.Chunk, error) {
	if c, ok := s.chunks[id]; ok {
		return c, nil
	}
	return nil, errors.New("chunk not found")
}

// p1bAgentService 只实现 EmbedChunk 需要的 GetAgentByID。
type p1bAgentService struct {
	interfaces.CustomAgentService
	agent *types.CustomAgent
}

func (s *p1bAgentService) GetAgentByID(context.Context, string) (*types.CustomAgent, error) {
	return s.agent, nil
}

// p1bEmbedEngine 组装真实 embed 路由（EmbedAuth + KBReadACL + 真实服务）。
func p1bEmbedEngine(
	t *testing.T,
	acl access.KBReadACL,
	fileSvc interfaces.FileService,
	catalog interfaces.ResourceCatalog,
	chunkSvc interfaces.ChunkService,
) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Setenv("STORAGE_TYPE", "local")

	channel := &types.EmbedChannel{
		ID: "ch-p1b", TenantID: p1bEmbedTenant, AgentID: "agent-p1b",
		AllowedOrigins:     []byte(`["*"]`),
		RateLimitPerMinute: 30,
		RateLimitPerDay:    10000,
	}
	authSvc := &p1bEmbedChannelAuthService{channel: channel}
	realEmbedSvc := service.NewEmbedChannelService(
		nil,
		&p1bAgentService{agent: &types.CustomAgent{
			ID: "agent-p1b", TenantID: p1bEmbedTenant,
			Config: types.CustomAgentConfig{KBSelectionMode: "all"},
		}},
		chunkSvc,
		nil,
	)
	embedHandler := handler.NewEmbedChannelHandler(
		realEmbedSvc, nil, nil, nil, nil, nil, nil, nil)

	engine := gin.New()
	RegisterEmbedPublicRoutes(
		engine, embedHandler, authSvc, p1bTenantService{},
		nil, fileSvc, nil, acl, catalog,
	)
	return engine
}

func p1bEmbedGET(t *testing.T, engine *gin.Engine, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Embed "+p1bEmbedToken)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func p1bFileCatalog() *stubResourceCatalog {
	return &stubResourceCatalog{
		resource: &types.StoredResource{
			ID: "resource-p1b", TenantID: p1bEmbedTenant, PhysicalPath: p1bResPath,
		},
		fileBindings: &types.MessageFileBindings{KnowledgeBaseIDs: []string{p1bEmbedKBOK}},
	}
}

func p1bStubFileService(called *bool) *stubFileService {
	return &stubFileService{
		getFile: func(context.Context, string) (io.ReadCloser, error) {
			if called != nil {
				*called = true
			}
			return io.NopCloser(strings.NewReader("payload")), nil
		},
	}
}

// TestP1bEmbedRouteFilesRejectsUnreadableKB：未授权 KB 的文件经真实 embed 链路
// 必须 403，且不得打开存储。
func TestP1bEmbedRouteFilesRejectsUnreadableKB(t *testing.T) {
	called := false
	engine := p1bEmbedEngine(t,
		&kbReadGuardStubACL{effective: types.EffectiveAccess{}},
		p1bStubFileService(&called), p1bFileCatalog(),
		&p1bChunkService{chunks: map[string]*types.Chunk{}})

	rec := p1bEmbedGET(t, engine,
		"/api/v1/embed/ch-p1b/files?file_path="+url.QueryEscape(p1bResourceRef))

	require.False(t, called, "未授权 KB 的文件不得打开存储")
	require.Equal(t, http.StatusForbidden, rec.Code)
}

// TestP1bEmbedRouteFilesServesReadableKB：已授权 KB 的文件经真实 embed 链路放行。
func TestP1bEmbedRouteFilesServesReadableKB(t *testing.T) {
	called := false
	engine := p1bEmbedEngine(t,
		&kbReadGuardStubACL{effective: types.EffectiveAccess{
			KBIDs: map[string]struct{}{p1bEmbedKBOK: {}},
		}},
		p1bStubFileService(&called), p1bFileCatalog(),
		&p1bChunkService{chunks: map[string]*types.Chunk{}})

	rec := p1bEmbedGET(t, engine,
		"/api/v1/embed/ch-p1b/files?file_path="+url.QueryEscape(p1bResourceRef))

	require.True(t, called, "已授权 KB 的文件必须正常读取")
	require.Equal(t, http.StatusOK, rec.Code)
}

// TestP1bEmbedRouteChunkRejectsUnreadableParentKB：未授权父 KB 的 chunk 经真实
// embed 链路（含 EmbedAuth + KBReadACL）必须 403。
func TestP1bEmbedRouteChunkRejectsUnreadableParentKB(t *testing.T) {
	chunks := &p1bChunkService{chunks: map[string]*types.Chunk{
		"chunk-p1b-bad": {
			ID: "chunk-p1b-bad", TenantID: p1bEmbedTenant, KnowledgeBaseID: p1bEmbedKBBad,
		},
	}}
	engine := p1bEmbedEngine(t,
		&kbReadGuardStubACL{effective: types.EffectiveAccess{}},
		nil, nil, chunks)

	rec := p1bEmbedGET(t, engine, "/api/v1/embed/ch-p1b/chunks/chunk-p1b-bad")

	require.Equal(t, http.StatusForbidden, rec.Code)
}

// TestP1bEmbedRouteChunkServesReadableParentKB：已授权父 KB 的 chunk 正常返回。
func TestP1bEmbedRouteChunkServesReadableParentKB(t *testing.T) {
	chunks := &p1bChunkService{chunks: map[string]*types.Chunk{
		"chunk-p1b-ok": {
			ID: "chunk-p1b-ok", TenantID: p1bEmbedTenant, KnowledgeBaseID: p1bEmbedKBOK,
		},
	}}
	engine := p1bEmbedEngine(t,
		&kbReadGuardStubACL{effective: types.EffectiveAccess{
			KBIDs: map[string]struct{}{p1bEmbedKBOK: {}},
		}},
		nil, nil, chunks)

	rec := p1bEmbedGET(t, engine, "/api/v1/embed/ch-p1b/chunks/chunk-p1b-ok")

	require.Equal(t, http.StatusOK, rec.Code)
}
