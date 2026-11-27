package handler

// T21 红阶段：D41 —— 新增的 agent/files/embed/prompt 校验只依赖注入的
// KBReadACL，不得读取 single_tenant.enabled 外壳开关，也不得有 IsEnabled() 分支。

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestT21ACLPathsDoNotReadSingleTenantSwitch(t *testing.T) {
	files := []string{
		"session/qa.go",
		"custom_agent.go",
		"auth.go",
		"auth_register_by_invite.go",
		"../router/files.go",
		"../application/service/embed_channel.go",
		"../application/service/agent_service.go",
		"../application/service/custom_agent.go",
	}
	for _, path := range files {
		content, err := os.ReadFile(path)
		require.NoError(t, err, "读取 %s 失败", path)
		for _, forbidden := range []string{"single_tenant", "SingleTenant", "IsEnabled()"} {
			require.NotContains(t, string(content), forbidden,
				"%s 不得引用外壳开关 %q（D41：ACL 恒生效）", path, forbidden)
		}
	}
}
