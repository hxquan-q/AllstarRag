package im

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// T22 票级复跑动态用例的夹具：用真实的 NewService 装配 + HandleMessage 入口
// 证明 ACL 注入在运行时生效（红阶段的静态守卫只证明「有注入代码」）：
//   - /info 经 ACL 过滤后只显示机器主体可读的知识库；
//   - 出站文件拿 HandleMessage 产出的真实上下文复用同一条 ACL；
//   - kbReadACL 为 nil 时两条路径都 fail-closed。
// 不依赖 HTTP 路由，不启动真实 IM 平台适配器。

// ── fakes ──

// t22DynACL 记录解析器收到的身份并返回固定的有效集合。
type t22DynACL struct {
	mu      sync.Mutex
	allowed map[string]struct{}
	agents  map[string]struct{}
	callers []types.Caller
}

func (a *t22DynACL) EffectiveAccess(_ context.Context, caller types.Caller) (types.EffectiveAccess, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.callers = append(a.callers, caller)
	return types.EffectiveAccess{KBIDs: a.allowed, AgentIDs: a.agents}, nil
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
	kbSvc   *t22DynKBService
	catalog *t22DynCatalog
	adapter *t22DynAdapter
	channel *IMChannel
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
