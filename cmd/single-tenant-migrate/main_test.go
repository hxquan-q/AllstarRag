package main

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	singletenant "github.com/Tencent/WeKnora/internal/migration/singletenant"
	"github.com/stretchr/testify/require"
)

// AC-6/F7：--apply 必须带 --confirm-db；值必须等于当前连接 identity；
// SQLite 的 identity 是数据库绝对路径。
func TestApplyRequiresConfirmDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "migrate.db")
	t.Setenv("DB_DRIVER", "sqlite")
	t.Setenv("DB_PATH", dbPath)

	ran := 0
	registry := &singletenant.Registry{Steps: []*singletenant.Step{{
		Name:        "apply-step",
		Title:       "测试步骤",
		Implemented: true,
		Run: func(context.Context, *singletenant.Env) (singletenant.StepResult, error) {
			ran++
			return singletenant.StepResult{}, nil
		},
	}}}
	env := &singletenant.Env{Out: io.Discard}
	opts := &options{apply: true}

	err := runWithDB(registry, "apply-step", opts, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--confirm-db")
	require.Zero(t, ran, "缺少 --confirm-db 时不得执行步骤")

	absPath, err := filepath.Abs(dbPath)
	require.NoError(t, err)
	opts.confirmDB = "wrong-database"
	err = runWithDB(registry, "apply-step", opts, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), absPath, "错误信息应给出当前连接描述")
	require.Zero(t, ran, "identity 不一致时不得执行步骤")

	opts.confirmDB = absPath
	require.NoError(t, runWithDB(registry, "apply-step", opts, env))
	require.Equal(t, 1, ran)
}
