package singletenant

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// AC-3/6：删除类步骤必须有 --snapshot 且 snapshot-check 通过；受保护空间缺失也拒绝。
func TestDeletionGateRequiresSnapshot(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, false)
	seedTenants(t, env.DB, 10000, 10024)

	ran := 0
	registry := &Registry{Steps: []*Step{{
		Name:        "delete-step",
		Title:       "删除空间",
		Deletes:     true,
		Implemented: true,
		Run: func(context.Context, *Env) (StepResult, error) {
			ran++
			return StepResult{}, nil
		},
	}}}

	err := registry.Run(context.Background(), env, RunOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "必须先提供 --snapshot")
	require.Zero(t, ran, "没有快照时删除步骤不得执行")

	env.SnapshotPath = t.TempDir()
	err = registry.Run(context.Background(), env, RunOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "快照校验未通过")
	require.Zero(t, ran)

	env.SnapshotPath = snapshotFixture(t)
	require.NoError(t, registry.Run(context.Background(), env, RunOptions{}))
	require.Equal(t, 1, ran)
	rec, loadErr := env.loadStep("delete-step")
	require.NoError(t, loadErr)
	require.Equal(t, StepStatusCompleted, rec.Status)

	// 快照通过但 10000/10024 缺失：删除门禁仍必须拒绝。
	require.NoError(t, env.DB.Exec("DELETE FROM tenants WHERE id = 10024").Error)
	err = registry.Run(context.Background(), env, RunOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "受保护空间缺失")
	require.Equal(t, 1, ran, "受保护空间缺失时不得执行删除")
}

// AC-3/6：10000/10024 硬保护；nil DB 必须返回错误而不是放行（F11）。
func TestProtectedTenantHardProtection(t *testing.T) {
	require.True(t, IsProtectedTenant(10000))
	require.True(t, IsProtectedTenant(10024))
	require.False(t, IsProtectedTenant(10001))

	for _, id := range ProtectedTenantIDs {
		err := AssertNotProtected(id)
		require.Error(t, err)
		require.Contains(t, err.Error(), "受硬保护")
	}
	require.NoError(t, AssertNotProtected(10001))
	require.NoError(t, AssertNotProtected(10022))

	_, err := countProtectedTenants(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "需要数据库连接")

	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000)
	found, err := countProtectedTenants(env.DB)
	require.NoError(t, err)
	require.EqualValues(t, 1, found)
}
