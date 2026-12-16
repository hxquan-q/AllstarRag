package service

// P1b 整体回归补测（AC-32/D44 文档元数据面）。
//
// T21 只覆盖了 agent 引用的知识库（config.KnowledgeBases → getKnowledgeBaseInfos）
// 未授权剔除；agent 直选的文档（config.KnowledgeIDs → selectedDocs）走的是另一条
// 路径：getSelectedDocumentInfos → GetKnowledgeBatchWithSharedAccess →
// KBPermissions.Check → CheckKBRead。本组用例用真实 knowledgeService（sqlite 仓储
// + fake share）+ 真实 agentService 打通这条路径，断言未授权 / 解析失败时
// selectedDocs 被剔除或整体为空，绝不进入 system prompt 元数据。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const p1bDocTenant = uint64(1)

func p1bDocContext(acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, p1bDocTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: p1bDocTenant, UserID: "p1b-doc-user", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

// newP1bDocAgentService 用真实 knowledgeService（sqlite 仓储）构造 agentService，
// 让 getSelectedDocumentInfos 真正走到 GetKnowledgeBatchWithSharedAccess。
func newP1bDocAgentService(t *testing.T) *agentService {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))

	for _, k := range []*types.Knowledge{
		{
			ID: "doc-p1b-allowed", TenantID: p1bDocTenant, KnowledgeBaseID: "kb-p1b-allowed",
			Title: "ALLOWED-DOC", FileName: "allowed.txt", FileType: "txt", Type: "file",
		},
		{
			ID: "doc-p1b-secret", TenantID: p1bDocTenant, KnowledgeBaseID: "kb-p1b-secret",
			Title: "SECRET-DOC", FileName: "secret.txt", FileType: "txt", Type: "file",
		},
	} {
		require.NoError(t, db.Create(k).Error)
	}

	return &agentService{
		knowledgeService: &knowledgeService{
			repo:           repository.NewKnowledgeRepository(db),
			kbShareService: &fakeKBShareService{allowedKBs: map[string]bool{}},
		},
	}
}

func p1bDocConfig() *types.AgentConfig {
	return &types.AgentConfig{
		KnowledgeIDs: []string{"doc-p1b-allowed", "doc-p1b-secret"},
	}
}

// TestP1bDocMetadataDropsUnreadableSelectedDocs：调用者只读得到 kb-p1b-allowed，
// 另一篇文档（同租户但 KB 未授权）必须被剔除，其标题/文件名/ID 均不得进入 prompt。
func TestP1bDocMetadataDropsUnreadableSelectedDocs(t *testing.T) {
	svc := newP1bDocAgentService(t)
	ctx := p1bDocContext(&stubServiceKBACL{effective: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-p1b-allowed": {}},
	}})

	_, selectedDocs := svc.resolveKBAndDocInfos(ctx, p1bDocConfig())

	require.Len(t, selectedDocs, 1, "只有已授权 KB 的文档允许进入 prompt 元数据")
	require.Equal(t, "doc-p1b-allowed", selectedDocs[0].KnowledgeID)
	for _, d := range selectedDocs {
		require.NotEqual(t, "doc-p1b-secret", d.KnowledgeID)
		require.NotEqual(t, "kb-p1b-secret", d.KnowledgeBaseID)
		require.NotEqual(t, "SECRET-DOC", d.Title)
	}
}

// TestP1bDocMetadataFailsClosedWithoutResolver：请求未携带 ACL 解析器时，
// 无法判定读权限，文档元数据必须整体为空（fail-closed），不得回退为未过滤列表。
func TestP1bDocMetadataFailsClosedWithoutResolver(t *testing.T) {
	svc := newP1bDocAgentService(t)

	_, selectedDocs := svc.resolveKBAndDocInfos(p1bDocContext(nil), p1bDocConfig())

	require.Empty(t, selectedDocs, "解析器缺失时文档元数据必须整体为空，不得回退")
}

// TestP1bDocMetadataFailsClosedOnResolverError：解析器报错同样不得放行。
func TestP1bDocMetadataFailsClosedOnResolverError(t *testing.T) {
	svc := newP1bDocAgentService(t)
	ctx := p1bDocContext(&stubServiceKBACL{err: errors.New("acl backend unavailable")})

	_, selectedDocs := svc.resolveKBAndDocInfos(ctx, p1bDocConfig())

	require.Empty(t, selectedDocs, "解析器报错时文档元数据必须整体为空")
}
