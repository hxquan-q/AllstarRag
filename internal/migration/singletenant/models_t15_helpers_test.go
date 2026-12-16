package singletenant

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// modelSeed 描述一条测试模型行；parameters 为空时用默认密文样例。
type modelSeed struct {
	ID         string
	TenantID   uint64
	Name       string
	Type       string
	Builtin    bool
	ManagedBy  string
	IsDefault  bool
	Deleted    bool
	Parameters string
}

func seedModel(t *testing.T, env *Env, m modelSeed) {
	t.Helper()
	params := m.Parameters
	if params == "" {
		params = `{"api_key":"enc:secret"}`
	}
	var deletedAt any
	if m.Deleted {
		deletedAt = "2026-01-01 00:00:00"
	}
	require.NoError(t, env.DB.Exec(
		"INSERT INTO models (id, tenant_id, name, type, source, parameters, is_default, "+
			"is_builtin, managed_by, deleted_at) VALUES (?, ?, ?, ?, 'remote', ?, ?, ?, ?, ?)",
		m.ID, m.TenantID, m.Name, m.Type, params, m.IsDefault, m.Builtin, m.ManagedBy, deletedAt,
	).Error)
}

func newModelsEnv(t *testing.T) *Env {
	t.Helper()
	env := newTestEnv(t, newMigratedSQLite(t), false)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	return env
}

func runMigrateViaRegistry(t *testing.T, env *Env, rerun bool) error {
	t.Helper()
	registry := &Registry{Steps: []*Step{{
		Name:        "migrate-models",
		Title:       "模型迁移",
		Implemented: true,
		Run:         RunMigrateModels,
	}}}
	return registry.Run(context.Background(), env, RunOptions{Only: "migrate-models", Rerun: rerun})
}

func readModel(t *testing.T, env *Env, id string) (tenantID uint64, name string, isDefault bool, params string) {
	t.Helper()
	var row struct {
		TenantID   uint64 `gorm:"column:tenant_id"`
		Name       string `gorm:"column:name"`
		IsDefault  bool   `gorm:"column:is_default"`
		Parameters string `gorm:"column:parameters"`
	}
	require.NoError(t, env.DB.Table("models").
		Select("tenant_id, name, is_default, parameters").
		Where("id = ?", id).Take(&row).Error)
	return row.TenantID, row.Name, row.IsDefault, row.Parameters
}

func effectiveModelCount(t *testing.T, env *Env, tenantID uint64) int64 {
	t.Helper()
	n, err := countEffectiveModels(env.DB, tenantID)
	require.NoError(t, err)
	return n
}

func dropTenantRows(t *testing.T, env *Env, ids ...uint64) {
	t.Helper()
	require.NoError(t, env.DB.Exec("DELETE FROM tenants WHERE id IN ?", ids).Error)
}

func insertKnowledgeBase(t *testing.T, env *Env, id string, tenantID uint64, embeddingID, summaryID string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO knowledge_bases (id, name, tenant_id, embedding_model_id, summary_model_id) "+
			"VALUES (?, ?, ?, ?, ?)",
		id, "kb-"+id, tenantID, embeddingID, summaryID,
	).Error)
}

func runVerify15(t *testing.T, env *Env) (string, error) {
	t.Helper()
	buf := &bytes.Buffer{}
	env.Out = buf
	_, err := RunVerify(context.Background(), env)
	return buf.String(), err
}
