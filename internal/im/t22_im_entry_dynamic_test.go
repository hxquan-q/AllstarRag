package im

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// T22 票级复跑动态用例：红阶段的静态守卫只证明「有注入代码」，
// 本文件用真实的 NewService 装配 + HandleMessage 入口证明注入在运行时生效：
//   - /info 经 ACL 过滤后只显示机器主体可读的知识库；
//   - 出站文件拿 HandleMessage 产出的真实上下文复用同一条 ACL；
//   - kbReadACL 为 nil 时两条路径都 fail-closed。
// 不依赖 HTTP 路由，不启动真实 IM 平台适配器。

// ── fakes ──

// t22DynACL 记录解析器收到的身份并返回固定的有效集合。
type t22DynACL struct {
	mu      sync.Mutex
	allowed map[string]struct{}
	callers []types.Caller
}

func (a *t22DynACL) EffectiveAccess(_ context.Context, caller types.Caller) (types.EffectiveAccess, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.callers = append(a.callers, caller)
	return types.EffectiveAccess{KBIDs: a.allowed}, nil
}

func (a *t22DynACL) snapshot() []types.Caller {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]types.Caller(nil), a.callers...)
}

type t22DynTenantService struct {
	interfaces.TenantService
}

func (s *t22DynTenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Name: "t22-tenant"}, nil
}

type t22DynSessionService struct {
	interfaces.SessionService
}

func (s *t22DynSessionService) CreateSession(_ context.Context, session *types.Session) (*types.Session, error) {
	if session.ID == "" {
		session.ID = "t22-session-1"
	}
	return session, nil
}

type t22DynAgentService struct {
	interfaces.CustomAgentService
	agent *types.CustomAgent
}

func (s *t22DynAgentService) GetAgentByID(_ context.Context, _ string) (*types.CustomAgent, error) {
	return s.agent, nil
}

// t22DynKBService 复现生产 ListKnowledgeBases 契约（内部走 access.FilterReadableKBs），
// 并额外提供不经 ACL 的 ListKnowledgeBasesByTenantID 计数——若 /info 退回该入口，
// 未授权库名会出现在回复里。
type t22DynKBService struct {
	interfaces.KnowledgeBaseService
	kbs  []*types.KnowledgeBase
	byID map[string]*types.KnowledgeBase

	mu     sync.Mutex
	ctxs   []context.Context
	rawHit int
}

func (s *t22DynKBService) ListKnowledgeBases(ctx context.Context) ([]*types.KnowledgeBase, error) {
	s.mu.Lock()
	s.ctxs = append(s.ctxs, ctx)
	s.mu.Unlock()
	return access.FilterReadableKBs(ctx, s.kbs)
}

func (s *t22DynKBService) ListKnowledgeBasesByTenantID(
	_ context.Context, _ uint64,
) ([]*types.KnowledgeBase, error) {
	s.mu.Lock()
	s.rawHit++
	s.mu.Unlock()
	return s.kbs, nil
}

func (s *t22DynKBService) GetKnowledgeBaseByIDOnly(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	return s.byID[id], nil
}

func (s *t22DynKBService) lastCtx() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ctxs) == 0 {
		return nil
	}
	return s.ctxs[len(s.ctxs)-1]
}

func (s *t22DynKBService) rawLookups() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rawHit
}

type t22DynKBShareService struct {
	interfaces.KBShareService
}

// t22DynCatalog 在 ResourceCatalog 之上补齐 KBResourceLookup / MessageFileBindingLookup。
type t22DynCatalog struct {
	interfaces.ResourceCatalog
	physical   string
	resource   *types.StoredResource
	kbIDs      []string
	referenced bool
	bindErr    error
}

func (c *t22DynCatalog) ResolvePath(context.Context, string) (string, *types.StoredResource, error) {
	return c.physical, c.resource, nil
}

// t22DynPlainCatalog 只有 ResourceCatalog，没有跨库反查能力。
type t22DynPlainCatalog struct {
	interfaces.ResourceCatalog
	physical string
	resource *types.StoredResource
}

func (c *t22DynPlainCatalog) ResolvePath(context.Context, string) (string, *types.StoredResource, error) {
	return c.physical, c.resource, nil
}

func (c *t22DynCatalog) GetMessageFileBindings(
	context.Context, uint64, string, string,
) (*types.MessageFileBindings, error) {
	if c.bindErr != nil {
		return nil, c.bindErr
	}
	return &types.MessageFileBindings{KnowledgeBaseIDs: c.kbIDs}, nil
}

func (c *t22DynCatalog) IsReferencedByKnowledgeBase(
	context.Context, uint64, string, string,
) (bool, error) {
	return c.referenced, nil
}

type t22DynAdapter struct {
	Adapter
	mu      sync.Mutex
	replies []*ReplyMessage
}

func (a *t22DynAdapter) SendReply(_ context.Context, _ *IncomingMessage, reply *ReplyMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.replies = append(a.replies, reply)
	return nil
}

func (a *t22DynAdapter) firstReply(t *testing.T) string {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NotEmpty(t, a.replies, "IM /info 应产生一条回复")
	return a.replies[0].Content
}

// ── fixture ──

func t22DynDB(t *testing.T) *gorm.DB {
	t.Helper()
	name := fmt.Sprintf("file:t22-dyn-%s?mode=memory&cache=shared", t.Name())
	db, err := gorm.Open(sqlite.Open(name), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	// im_channels 的 uuid_generate_v4() 默认值 SQLite 不支持，这里只建
	// IM 会话映射表；注册资源/依赖均由 fake 提供。
	require.NoError(t, db.Exec(`CREATE TABLE IF NOT EXISTS im_channel_sessions (
		id TEXT PRIMARY KEY,
		platform TEXT NOT NULL,
		user_id TEXT NOT NULL,
		chat_id TEXT NOT NULL DEFAULT '',
		thread_id TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL,
		tenant_id INTEGER NOT NULL,
		agent_id TEXT DEFAULT '',
		im_channel_id TEXT DEFAULT '',
		status TEXT NOT NULL DEFAULT 'active',
		metadata TEXT,
		created_at DATETIME,
		updated_at DATETIME,
		deleted_at DATETIME
	)`).Error)
	return db
}

type t22DynFixture struct {
	service *Service
	acl     *t22DynACL
	kbSvc   *t22DynKBService
	catalog *t22DynCatalog
	adapter *t22DynAdapter
	channel *IMChannel
	agent   *types.CustomAgent
}

func t22DynKBList() []*types.KnowledgeBase {
	return []*types.KnowledgeBase{
		{ID: "kb-all", TenantID: 1, Name: "全员知识库"},
		{ID: "kb-dept", TenantID: 1, Name: "T22-SECRET-DEPT-KB"},
	}
}

func newT22DynFixture(t *testing.T, acl access.KBReadACL, agent *types.CustomAgent) *t22DynFixture {
	t.Helper()
	db := t22DynDB(t)
	kbSvc := &t22DynKBService{
		kbs: t22DynKBList(),
		byID: map[string]*types.KnowledgeBase{
			"kb-all":  {ID: "kb-all", TenantID: 1, Name: "全员知识库"},
			"kb-dept": {ID: "kb-dept", TenantID: 1, Name: "T22-SECRET-DEPT-KB"},
		},
	}
	catalog := &t22DynCatalog{
		physical:   "local://1/exports/t22/file.pdf",
		resource:   &types.StoredResource{ID: "res-1", TenantID: 1},
		kbIDs:      []string{"kb-dept"},
		referenced: true,
	}
	adapter := &t22DynAdapter{}
	channel := &IMChannel{
		ID:          "ch-t22-dyn",
		TenantID:    1,
		AgentID:     "agent-1",
		Platform:    "feishu",
		Enabled:     true,
		OutputMode:  "full",
		Locale:      "zh-CN",
		SessionMode: string(SessionModeUser),
	}
	svc := NewService(
		db,
		&t22DynSessionService{},
		nil, // messageService：命令路径不触达
		&t22DynTenantService{},
		&t22DynAgentService{agent: agent},
		nil, // knowledgeService：写路径不触达
		kbSvc,
		nil, // streamManager
		nil, // defaultFileSvc
		nil, // documentReader
		nil, // oauthManager
		nil, // redis：单实例内存态
		nil, // appCfg：内置默认值
		nil, // storageResolver
		catalog,
		&t22DynKBShareService{},
		acl,
	)
	t.Cleanup(svc.Stop)
	// 直接登记运行中的渠道状态，避免拉起真实平台适配器/websocket。
	svc.mu.Lock()
	svc.channels[channel.ID] = &channelState{Adapter: adapter, Channel: channel}
	svc.mu.Unlock()

	fx := &t22DynFixture{
		service: svc,
		kbSvc:   kbSvc,
		catalog: catalog,
		adapter: adapter,
		channel: channel,
		agent:   agent,
	}
	if dynACL, ok := acl.(*t22DynACL); ok {
		fx.acl = dynACL
	}
	return fx
}

func (fx *t22DynFixture) handleInfo(t *testing.T) {
	t.Helper()
	require.NoError(t, fx.service.HandleMessage(context.Background(), &IncomingMessage{
		Platform:    "feishu",
		MessageType: MessageTypeText,
		UserID:      "u1",
		ChatID:      "chat-1",
		Content:     "/info",
	}, fx.channel.ID))
}

// ── 用例 ──

// TestT22IMEntryDynamicInfoUsesRuntimeACL 覆盖 AC-10/AC-29/AC-31、T22-4：
// 真实的 NewService + HandleMessage 入口跑完 /info，回复里只能出现机器主体
// 有效集合内的知识库；解析器收到的身份是 IM 机器 viewer。
func TestT22IMEntryDynamicInfoUsesRuntimeACL(t *testing.T) {
	agent := t22AgentAllMode()
	agent.Name = "T22 agent"
	acl := &t22DynACL{allowed: t22KBSet("kb-all")}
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
	acl := &t22DynACL{allowed: t22KBSet("kb-all")}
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
