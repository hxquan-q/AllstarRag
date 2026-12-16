package types

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段回归（T22-6）：内置 agent 判定必须收敛在 IsBuiltinAgentID 单一来源，
// 清单只允许在 types/custom_agent.go 声明一次（基线与实现后都必须保持）。

func t22ReadTypesSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)
	return string(b)
}

func TestT22BuiltinAgentIDSingleSource(t *testing.T) {
	src := t22ReadTypesSource(t, "custom_agent.go")
	assert.Equal(t, 1, strings.Count(src, "builtinAgentIDsOrdered = "),
		"内置 agent 清单只允许在 custom_agent.go 声明一次")

	ids := GetBuiltinAgentIDs()
	require.NotEmpty(t, ids)
	assert.Equal(t, builtinAgentIDsOrdered, ids, "公开清单必须与唯一事实源一致")

	// IsBuiltinAgentID 读的是运行时注册表；注册后每个清单 ID 必须被识别。
	registered := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, exists := BuiltinAgentRegistry[id]; exists {
			continue
		}
		BuiltinAgentRegistry[id] = func(uint64) *CustomAgent { return &CustomAgent{ID: id} }
		registered = append(registered, id)
	}
	t.Cleanup(func() {
		for _, id := range registered {
			delete(BuiltinAgentRegistry, id)
		}
	})
	for _, id := range ids {
		assert.True(t, IsBuiltinAgentID(id), "%s 必须由 IsBuiltinAgentID 识别", id)
	}

	// 权限组解析只认这一处判定，不得另起清单。
	permissionSrc := t22ReadTypesSource(t, "permission_group.go")
	assert.Contains(t, permissionSrc, "IsBuiltinAgentID(",
		"权限组内置 agent 判定必须走 IsBuiltinAgentID")
}
