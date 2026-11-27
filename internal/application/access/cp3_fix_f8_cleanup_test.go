package access

// CP3 修复红阶段 F8（逻辑轴 low / N-M3/N-L5）可选静态断言：
// 删除全仓无调用方的死导出 KBReadACLFromContext。
// 其他清理（AgentReadACL 残留别名、重复判空、注释中文化）留待复验。

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCP3F8NoDeadKBReadACLFromContextExport(t *testing.T) {
	src, err := os.ReadFile("kb_acl.go")
	require.NoError(t, err)
	require.NotContains(t, string(src), "KBReadACLFromContext",
		"死导出 KBReadACLFromContext 必须删除（F8）")
}
