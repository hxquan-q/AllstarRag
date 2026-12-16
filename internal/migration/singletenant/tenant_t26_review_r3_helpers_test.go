package singletenant

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// t26UpdateBackendConfig 用 blob 形式写 storage_backends.config（SQLite TEXT 经 []byte 可被 Scan 解包）。
func t26UpdateBackendConfig(t *testing.T, env *Env, backendID, config string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"UPDATE storage_backends SET config = ? WHERE id = ?",
		[]byte(config), backendID).Error)
}

// t26RemoveMinioBackends 删除空间自带 minio 后端，构造 local-only 空间。
func t26RemoveMinioBackends(t *testing.T, env *Env, tenantID uint64) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"DELETE FROM storage_backends WHERE tenant_id = ? AND provider = 'minio'",
		tenantID).Error)
}

// t26HasLineWithAll 判断输出/notes 中是否存在同一行同时包含所有 token。
func t26HasLineWithAll(text string, tokens ...string) bool {
	for _, line := range strings.Split(text, "\n") {
		matched := true
		for _, token := range tokens {
			if !strings.Contains(line, token) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}
