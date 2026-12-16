package singletenant

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// AC-1：dry-run 整链不建步骤表、不写业务表；迁移前预期残留降 WARN，退出 0。
func TestDryRunWritesNothing(t *testing.T) {
	env := newDryRunEnv(t)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	insertKnowledge(t, env.DB, "residual-before-migration", 10001)

	buf := &bytes.Buffer{}
	env.Out = buf

	require.NoError(t, DefaultRegistry().Run(context.Background(), env, RunOptions{}))
	require.False(t, env.StepsTableExists(), "dry-run 不得创建 %s", StepsTable)
	_, statErr := os.Stat(sqlitePath() + ".single-tenant-migrate.lock")
	require.True(t, os.IsNotExist(statErr), "dry-run 不得创建迁移锁文件")

	var tenants, knowledges int64
	require.NoError(t, env.DB.Table("tenants").Count(&tenants).Error)
	require.NoError(t, env.DB.Table("knowledges").Count(&knowledges).Error)
	require.EqualValues(t, 4, tenants)
	require.EqualValues(t, 1, knowledges, "dry-run 不得删除/改写业务行")

	out := buf.String()
	require.Contains(t, out, "[plan] migrate-models", "已实现步骤应打印 dry-run 计划")
	require.Contains(t, out, "WARN", "迁移前残留应降级为 WARN")
	require.NotContains(t, out, "[start]", "dry-run 不得真正执行持久化步骤")
}

// AC-2/5：首次失败即停 → 失败可重跑 → 已完成跳过。
func TestStepStateMachine(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, false)
	buf := &bytes.Buffer{}
	env.Out = buf

	attempts := 0
	registry := &Registry{Steps: []*Step{{
		Name:        "state-step",
		Title:       "状态机步骤",
		Implemented: true,
		Run: func(context.Context, *Env) (StepResult, error) {
			attempts++
			if attempts == 1 {
				return StepResult{}, errors.New("boom")
			}
			return StepResult{Counts: map[string]int64{"rows": 1}}, nil
		},
	}}}

	err := registry.Run(context.Background(), env, RunOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "步骤 state-step 失败，已停止")
	require.Equal(t, 1, attempts)

	rec, loadErr := env.loadStep("state-step")
	require.NoError(t, loadErr)
	require.NotNil(t, rec)
	require.Equal(t, StepStatusFailed, rec.Status)
	require.Contains(t, rec.Error, "boom")

	// failed 状态可重跑并转为 completed。
	require.NoError(t, registry.Run(context.Background(), env, RunOptions{}))
	require.Equal(t, 2, attempts)
	rec, loadErr = env.loadStep("state-step")
	require.NoError(t, loadErr)
	require.Equal(t, StepStatusCompleted, rec.Status)
	require.Equal(t, `{"rows":1}`, rec.Metadata)
	require.NotNil(t, rec.FinishedAt)

	// completed 状态再次运行应跳过，不再执行 Run。
	require.NoError(t, registry.Run(context.Background(), env, RunOptions{}))
	require.Equal(t, 2, attempts)
	require.Contains(t, buf.String(), "[skip] state-step")
}

// AC-2：任一持久化步骤失败后，后续步骤不得执行。
func TestFirstFailureStopsChain(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, false)
	laterRan := false
	registry := &Registry{Steps: []*Step{
		{
			Name:        "first",
			Title:       "先失败",
			Implemented: true,
			Run: func(context.Context, *Env) (StepResult, error) {
				return StepResult{}, errors.New("first-boom")
			},
		},
		{
			Name:        "second",
			Title:       "不应执行",
			Implemented: true,
			Run: func(context.Context, *Env) (StepResult, error) {
				laterRan = true
				return StepResult{}, nil
			},
		},
	}}
	err := registry.Run(context.Background(), env, RunOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "first-boom")
	require.False(t, laterRan, "首次失败后必须停止，后续步骤不得执行")
}

// AC-2：running 状态没有 --resume 必须拒绝；带 --resume 才接管。
func TestRunningRequiresResume(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, false)
	require.NoError(t, env.ensureStepsTable())
	require.NoError(t, env.markRunning("running-step"))

	attempts := 0
	registry := &Registry{Steps: []*Step{{
		Name:        "running-step",
		Title:       "上次中断",
		Implemented: true,
		Run: func(context.Context, *Env) (StepResult, error) {
			attempts++
			return StepResult{}, nil
		},
	}}}

	err := registry.Run(context.Background(), env, RunOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "running")
	require.Contains(t, err.Error(), "--resume")
	require.Zero(t, attempts)

	require.NoError(t, registry.Run(context.Background(), env, RunOptions{Resume: true}))
	require.Equal(t, 1, attempts)
	rec, loadErr := env.loadStep("running-step")
	require.NoError(t, loadErr)
	require.Equal(t, StepStatusCompleted, rec.Status)
}

// AC-2：SQLite 用独占锁文件防并发；释放后可再次获取。
func TestSQLiteLockFileExclusive(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, false)
	lockPath := dbPath + ".single-tenant-migrate.lock"

	release, err := acquireMigrationLock(env)
	require.NoError(t, err)
	_, statErr := os.Stat(lockPath)
	require.NoError(t, statErr, "运行期间应存在锁文件")

	_, err = acquireMigrationLock(env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "锁文件")

	release()
	_, statErr = os.Stat(lockPath)
	require.True(t, os.IsNotExist(statErr), "释放后应删除锁文件")

	releaseAgain, err := acquireMigrationLock(env)
	require.NoError(t, err)
	releaseAgain()
}

// AC-2：PG advisory lock 分支在 SQLite 上必然报错而不是静默放行。
// 真实 PG17 容器在 devbox 不可达，PG 成功路径标记为 SKIP/未覆盖。
func TestPostgresAdvisoryLockPathFailsOnSQLite(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, false)
	env.Dialect = DialectPostgres
	_, err := acquireMigrationLock(env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "advisory lock")
}

// AC-6/F12：只读命令用 mode=ro；读写连接启用 _foreign_keys=on。
func TestSQLiteReadOnlyAndForeignKeyPragmas(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	t.Setenv("DB_DRIVER", "sqlite")
	t.Setenv("DB_PATH", dbPath)

	readOnly, dialect, err := OpenDB(true)
	require.NoError(t, err)
	require.Equal(t, DialectSQLite, dialect)
	var count int64
	require.NoError(t, readOnly.Raw("SELECT COUNT(*) FROM tenants").Scan(&count).Error)
	err = readOnly.Exec("INSERT INTO tenants (id, name, business) VALUES (999, 'x', 'y')").Error
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "readonly")
	closeGorm(t, readOnly)

	readWrite, _, err := OpenDB(false)
	require.NoError(t, err)
	var foreignKeys int
	require.NoError(t, readWrite.Raw("PRAGMA foreign_keys").Scan(&foreignKeys).Error)
	require.Equal(t, 1, foreignKeys)
	closeGorm(t, readWrite)
}

func closeGorm(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
}
