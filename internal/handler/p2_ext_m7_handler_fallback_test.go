package handler

// P2 外部审查合并修复轮（fix_round 9，CP3-FIX-P2-EXT-RED1）红阶段：M7-2。
//
// 合并报告 M7：handler 的平台空间排除回退分支生产走不到、启发式写错
// （platformTenantExists / 「平台空间不在本页时 total--」）。审查建议删除
// handler 回退，交给生产仓储查询层排除。本用例锁「回退已删除」这一修法，
// 防止回退以修正后的形式继续存在。行为契约另见 service 包
// TestP2ExtM7ServiceWithoutQueryExclusionReturnsError。

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// M7-2（预期红）：生产走不到的 handler 回退 platformTenantExists 必须删除。
func TestP2ExtM7HandlerPlatformFallbackRemoved(t *testing.T) {
	for _, file := range []string{"tenant_single_tenant.go", "tenant.go"} {
		src, err := os.ReadFile(file)
		require.NoError(t, err, "读取 %s 失败", file)
		require.False(t, strings.Contains(string(src), "platformTenantExists"),
			"%s 仍保留生产走不到的 handler 回退 platformTenantExists；"+
				"审查要求删除该回退，由仓储查询层排除平台空间", file)
	}
}
