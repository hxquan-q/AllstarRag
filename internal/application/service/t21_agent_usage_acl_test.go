package service

// T21 红阶段：agent 使用路径（建议问题）与 system prompt 元数据都必须过 ACL。
//   - 建议问题：未授权 agent 视为不存在（AC-27），解析器缺失 fail-closed（AC-29）。
//   - 提示词注入：agent 引用的未授权 KB 名称/文档元数据不得进入 system prompt
//     （AC-32/D44）；解析器缺失时整段 KB 元数据为空，不得回退为 ID 列表。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const t21AgentTenant = uint64(7)

func t21SuggestedAllowContext() context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: 1, UserID: "t21-suggestion-user", Role: types.TenantRoleViewer,
	})
	return access.WithKBReadACL(ctx, allowAllServiceTestACL{})
}

func t21AgentContext(acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, t21AgentTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: t21AgentTenant, UserID: "t21-agent-user", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

type t21SuggestedAgentRepo struct {
	interfaces.CustomAgentRepository
	agent *types.CustomAgent
}

func (r *t21SuggestedAgentRepo) GetAgentByID(
	context.Context, string, uint64,
) (*types.CustomAgent, error) {
	return r.agent, nil
}

func newT21CuratedAgent() *types.CustomAgent {
	return &types.CustomAgent{
		ID:       "agent-t21-suggest",
		TenantID: t21AgentTenant,
		Config: types.CustomAgentConfig{
			QuestionSuggestions: &types.QuestionSuggestionConfig{
				Starters: types.StarterSuggestionConfig{
					Enabled: true,
					Mode:    types.SuggestionModeCurated,
					Items:   []string{"q1", "q2"},
				},
			},
		},
	}
}

func TestT21SuggestedQuestionsRejectsUnreadableAgent(t *testing.T) {
	svc := &customAgentService{
		repo: &t21SuggestedAgentRepo{agent: newT21CuratedAgent()},
	}
	ctx := t21AgentContext(&stubServiceKBACL{effective: types.EffectiveAccess{}})

	questions, err := svc.GetSuggestedQuestions(ctx, "agent-t21-suggest", nil, nil, nil, 5)
	require.True(t, errors.Is(err, ErrAgentNotFound),
		"未授权 agent 的建议问题必须按不存在拒绝，实际 err=%v questions=%d", err, len(questions))
	require.Empty(t, questions)
}

func TestT21SuggestedQuestionsServesReadableAgent(t *testing.T) {
	svc := &customAgentService{
		repo: &t21SuggestedAgentRepo{agent: newT21CuratedAgent()},
	}
	ctx := t21AgentContext(allowAllServiceTestACL{})

	questions, err := svc.GetSuggestedQuestions(ctx, "agent-t21-suggest", nil, nil, nil, 5)
	require.NoError(t, err)
	require.NotEmpty(t, questions, "已授权 agent 的建议问题行为不变")
}

func TestT21SuggestedQuestionsFailsClosedWithoutResolver(t *testing.T) {
	svc := &customAgentService{
		repo: &t21SuggestedAgentRepo{agent: newT21CuratedAgent()},
	}
	questions, err := svc.GetSuggestedQuestions(t21AgentContext(nil),
		"agent-t21-suggest", nil, nil, nil, 5)
	require.Error(t, err, "解析器缺失必须拒绝")
	require.Empty(t, questions)
}

type t21PromptKBService struct {
	interfaces.KnowledgeBaseService
	kbs map[string]*types.KnowledgeBase
}

func (s *t21PromptKBService) GetKnowledgeBaseByID(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	if kb, ok := s.kbs[id]; ok {
		return kb, nil
	}
	return nil, errors.New("knowledge base not found")
}

type t21PromptKnowledgeService struct {
	interfaces.KnowledgeService
}

func (s *t21PromptKnowledgeService) ListPagedKnowledgeByKnowledgeBaseID(
	context.Context, string, *types.Pagination, types.KnowledgeListFilter,
) (*types.PageResult, error) {
	return &types.PageResult{Data: []*types.Knowledge{}}, nil
}

func t21PromptAgentService() *agentService {
	return &agentService{
		knowledgeBaseService: &t21PromptKBService{kbs: map[string]*types.KnowledgeBase{
			"kb-t21-allowed": {
				ID: "kb-t21-allowed", TenantID: t21AgentTenant,
				Name: "ALLOWED-KB-NAME", Type: types.KnowledgeBaseTypeDocument,
			},
			"kb-t21-secret": {
				ID: "kb-t21-secret", TenantID: t21AgentTenant,
				Name: "SECRET-KB-NAME", Type: types.KnowledgeBaseTypeDocument,
			},
		}},
		knowledgeService: &t21PromptKnowledgeService{},
	}
}

func t21PromptConfig() *types.AgentConfig {
	return &types.AgentConfig{
		KnowledgeBases: []string{"kb-t21-allowed", "kb-t21-secret"},
	}
}

func TestT21PromptDropsUnreadableAgentKB(t *testing.T) {
	svc := t21PromptAgentService()
	ctx := t21AgentContext(&stubServiceKBACL{effective: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-t21-allowed": {}},
	}})

	kbInfos, selectedDocs := svc.resolveKBAndDocInfos(ctx, t21PromptConfig())
	require.Empty(t, selectedDocs)

	ids := make([]string, 0, len(kbInfos))
	for _, kb := range kbInfos {
		ids = append(ids, kb.ID)
		require.NotEqual(t, "kb-t21-secret", kb.ID,
			"未授权 KB 不得进入 system prompt 元数据")
		require.NotEqual(t, "SECRET-KB-NAME", kb.Name)
	}
	assert.Equal(t, []string{"kb-t21-allowed"}, ids)
}

func TestT21PromptFailsClosedWithoutResolver(t *testing.T) {
	svc := t21PromptAgentService()
	kbInfos, selectedDocs := svc.resolveKBAndDocInfos(t21AgentContext(nil), t21PromptConfig())
	require.Empty(t, selectedDocs)
	require.Empty(t, kbInfos,
		"解析器缺失时不得回退为仅 ID 列表，任何 KB 元数据都不能进入 prompt")
}
