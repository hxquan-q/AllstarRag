package handler

// CP3 修复红阶段 F5（业务轴 low）：云之家管理端守卫改名属 P3 范围，
// 应回退到专用守卫或在文件内显式登记 P3。基线：四个 handler 都改用了
// 共享 requireSystemAdmin，且没有任何登记说明。

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCP3F5YunzhijiaGuardScopeRestoredOrRegistered(t *testing.T) {
	src, err := os.ReadFile("system_yunzhijia.go")
	require.NoError(t, err)
	code := string(src)

	restored := strings.Contains(code, "requireYunzhijiaSystemAdmin")
	registered := regexp.MustCompile(`(?i)\bP3\b`).MatchString(code)

	require.True(t, restored || registered,
		"system_yunzhijia.go 必须回退专用守卫 requireYunzhijiaSystemAdmin，"+
			"或在文件内显式登记改名属 P3 范围（F5）")
}
