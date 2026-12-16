package main

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"

	singletenant "github.com/Tencent/WeKnora/internal/migration/singletenant"
)

// D8：单步命令不带 --apply 时按只读连接打开；步骤只能读，写入必须失败。
func TestSingleStepWithoutApplyUsesReadOnlyConnection(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "d8.db")
	raw, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	_, err = raw.Exec("CREATE TABLE tenants (id INTEGER PRIMARY KEY, name TEXT, business TEXT)")
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	t.Setenv("DB_DRIVER", "sqlite")
	t.Setenv("DB_PATH", dbPath)

	var writeErr error
	registry := &singletenant.Registry{Steps: []*singletenant.Step{{
		Name:        "migrate-models",
		Title:       "单步只读",
		Implemented: true,
		Run: func(_ context.Context, env *singletenant.Env) (singletenant.StepResult, error) {
			writeErr = env.DB.Exec(
				"INSERT INTO tenants (id, name, business) VALUES (9, 'x', 'y')").Error
			return singletenant.StepResult{}, nil
		},
	}}}
	env := &singletenant.Env{Out: io.Discard, DryRun: true}
	require.NoError(t, runWithDB(registry, "migrate-models", &options{apply: false}, env))
	require.Error(t, writeErr, "单步命令不带 --apply 必须以只读连接打开")
	require.Contains(t, strings.ToLower(writeErr.Error()), "readonly")
}

// D8：只读判定与 --apply 门禁的源码契约。
// runWithDB 直连数据库无法注入 sqlmock，这里固定 main.go 的判定表达式；
// 空 identity 的行为容忍/拒绝分别在 singletenant 的 D7 用例中覆盖。
func TestD8ReadOnlyAndApplyGuards(t *testing.T) {
	source, err := os.ReadFile("main.go")
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, "isReadOnly(command) || !opts.apply",
		"单步命令不带 --apply 必须按只读处理")
	require.Contains(t, text, "singletenant.ConnectionInfo(db, dialect, readOnly)",
		"必须把只读标志传给连接描述")
	require.Contains(t, text, "opts.apply && !readOnly",
		"--apply 门禁只在读写模式生效")
	require.Contains(t, text, `identity == ""`)
	require.Contains(t, text, "pg_monitor", "空 identity 拒绝需提示权限")
	require.Contains(t, text, "opts.confirmDB != identity", "identity 不符必须拒绝")
	require.NotContains(t, text, "--confirm-db=%q", "错误不得打印拼好的确认值")
}
