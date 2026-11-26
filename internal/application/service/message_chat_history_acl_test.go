package service

// REVIEW-FIX M2：聊天记录隐藏 KB（is_temporary=true）对 viewer 的检索读权。
// 只对该配置里的单库授 Viewer grant，不整体豁免临时库。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const chatHistoryTestTenant = uint64(10024)

func chatHistoryTestContext(tenant *types.Tenant, caller types.Caller) context.Context {
	ctx := context.Background()
	if tenant != nil {
		ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	}
	if caller.TenantID != 0 || caller.UserID != "" {
		ctx = types.WithCaller(ctx, caller)
	}
	return ctx
}

func configuredChatHistoryTenant() *types.Tenant {
	return &types.Tenant{
		ID: chatHistoryTestTenant,
		ChatHistoryConfig: &types.ChatHistoryConfig{
			Enabled:          true,
			EmbeddingModelID: "embed-1",
			KnowledgeBaseID:  "kb-chat-history",
		},
	}
}

// TestWithChatHistoryKBGrantOnlyConfiguredKB 覆盖 M2：
// 配置启用时只授该 KB 的 Viewer 读权；其他同租户临时库不受影响。
func TestWithChatHistoryKBGrantOnlyConfiguredKB(t *testing.T) {
	svc := &messageService{}
	ctx := chatHistoryTestContext(configuredChatHistoryTenant(), types.Caller{
		TenantID: chatHistoryTestTenant,
		UserID:   "viewer-1",
		Role:     types.TenantRoleViewer,
	})

	cfg := svc.getChatHistoryConfig(ctx)
	require.NotNil(t, cfg, "启用且配置完整时必须取到聊天记录配置")

	granted := withChatHistoryKBGrant(ctx, cfg)
	assert.True(t,
		access.HasKBGrant(granted, "kb-chat-history", chatHistoryTestTenant, types.OrgRoleViewer),
		"配置的聊天记录 KB 必须获得 Viewer 读权")
	assert.False(t,
		access.HasKBGrant(granted, "kb-other-temporary", chatHistoryTestTenant, types.OrgRoleViewer),
		"不得对这个临时库以外的 KB 放行，更不能整体豁免 is_temporary")
	assert.False(t,
		access.HasKBGrant(granted, "kb-chat-history", chatHistoryTestTenant+1, types.OrgRoleViewer),
		"grant 只对 caller 租户内的该 KB 生效")
}

// TestWithChatHistoryKBGrantNotTriggeredWhenDisabled 覆盖 M2 的配置门：
// 未启用 / 配置不完整 / 无租户信息时不产生任何 grant。
func TestWithChatHistoryKBGrantNotTriggeredWhenDisabled(t *testing.T) {
	svc := &messageService{}
	caller := types.Caller{
		TenantID: chatHistoryTestTenant,
		UserID:   "viewer-1",
		Role:     types.TenantRoleViewer,
	}

	cases := []struct {
		name   string
		tenant *types.Tenant
	}{
		{
			name: "disabled",
			tenant: &types.Tenant{ID: chatHistoryTestTenant, ChatHistoryConfig: &types.ChatHistoryConfig{
				Enabled:          false,
				EmbeddingModelID: "embed-1",
				KnowledgeBaseID:  "kb-chat-history",
			}},
		},
		{
			name: "missing knowledge base id",
			tenant: &types.Tenant{ID: chatHistoryTestTenant, ChatHistoryConfig: &types.ChatHistoryConfig{
				Enabled:          true,
				EmbeddingModelID: "embed-1",
			}},
		},
		{
			name:   "no tenant info",
			tenant: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := chatHistoryTestContext(tc.tenant, caller)
			cfg := svc.getChatHistoryConfig(ctx)
			require.Nil(t, cfg)

			granted := withChatHistoryKBGrant(ctx, cfg)
			assert.False(t,
				access.HasKBGrant(granted, "kb-chat-history", chatHistoryTestTenant, types.OrgRoleViewer))
		})
	}
}

// TestWithChatHistoryKBGrantRequiresCallerTenant 覆盖 M2 的匿名守卫：
// 没有 caller 租户时不产生 grant（不按配置臆测租户）。
func TestWithChatHistoryKBGrantRequiresCallerTenant(t *testing.T) {
	svc := &messageService{}
	ctx := chatHistoryTestContext(configuredChatHistoryTenant(), types.Caller{})

	cfg := svc.getChatHistoryConfig(ctx)
	require.NotNil(t, cfg, "配置本身有效，但 caller 缺失")
	granted := withChatHistoryKBGrant(ctx, cfg)
	assert.False(t,
		access.HasKBGrant(granted, "kb-chat-history", chatHistoryTestTenant, types.OrgRoleViewer))
}
