package container

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段：automation 与 agent 协作 worker 从后台调度器启动，不经过
// HTTP 请求；容器必须在启动/派生上下文时注入 KB 读解析器，否则后台读路径
// 只能 fail-closed（AC-29/T22-3）。注入允许落在容器（Start 上下文包装）
// 或服务层（WithKBReadACL 注入），本守卫只要求二者之一存在。

func t22ReadContainerSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)
	return string(b)
}

func TestT22BackgroundWorkersReceiveKBReadACL(t *testing.T) {
	containerSrc := t22ReadContainerSource(t, "container.go")
	serviceSrcs := []string{
		"../application/service/automation.go",
		"../application/service/automation_runner.go",
		"../application/service/automation_scheduler.go",
		"../application/service/agent_collaboration.go",
	}
	injected := strings.Contains(containerSrc, "WithKBReadACL")
	for _, path := range serviceSrcs {
		if strings.Contains(t22ReadContainerSource(t, path), "WithKBReadACL") {
			injected = true
		}
	}
	assert.True(t, injected,
		"automation/agent 协作后台链路必须注入 KBReadACL（容器 Start 上下文或服务层均可）；"+
			"当前容器以裸 context.Background() 启动调度器，后台读路径只能 fail-closed")
}

// TestT22BackgroundSchedulersStillStarted 记录现状：两个后台调度器由容器启动，
// 因此注入点只能在这里或服务内部（基线守卫）。
func TestT22BackgroundSchedulersStillStarted(t *testing.T) {
	src := t22ReadContainerSource(t, "container.go")
	assert.Contains(t, src, "collaboration.Runtime.Start(")
	assert.Contains(t, src, "automations.Start(")
}
