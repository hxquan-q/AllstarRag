package singletenant

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// migratedModelsEnv 完成一次真实 T15 迁移并清掉源空间行，供 verify 用例使用。
func migratedModelsEnv(t *testing.T) *Env {
	t.Helper()
	env := newModelsEnv(t)
	seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "embedding", IsDefault: true})
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10001, Name: "A", Type: "embedding"})
	seedModel(t, env, modelSeed{ID: "b1", TenantID: 10001, Name: "B1", Type: "embedding", Builtin: true})
	env.Out = &bytes.Buffer{}
	require.NoError(t, runMigrateViaRegistry(t, env, false))
	dropTenantRows(t, env, 10001, 10022)
	return env
}

// T15 verify 基线：迁移后无引用时应全绿。
func TestT15VerifyBaselineClean(t *testing.T) {
	env := migratedModelsEnv(t)
	out, err := runVerify15(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[PASS] 模型源空间残留：可迁移残留 0")
	require.Contains(t, out, "[PASS] 目标模型计数")
}

// T15 verify：源空间可迁移残留必须 FAIL。
func TestT15VerifySourceResidual(t *testing.T) {
	env := migratedModelsEnv(t)
	seedModel(t, env, modelSeed{ID: "late", TenantID: 10001, Name: "Late", Type: "rerank"})

	out, err := runVerify15(t, env)
	require.Error(t, err)
	require.Contains(t, out, "[FAIL] 模型源空间残留：可迁移残留 1")
	// N-H2：delete-tenants 未完成时，models 的通用残留行与其余非保护空间残留
	// 同口径降 WARN；T15 自己的「模型源空间残留」仍单独 FAIL。
	require.Contains(t, out, "[WARN] 残留 models：delete-tenants 未完成，预期残留：1")
}

// T15 verify：目标实际数与 metadata 对账失败必须 FAIL。
func TestT15VerifyTargetCountMismatch(t *testing.T) {
	env := migratedModelsEnv(t)
	require.NoError(t, env.DB.Exec("DELETE FROM models WHERE id = 'm1'").Error)

	out, err := runVerify15(t, env)
	require.Error(t, err)
	require.Contains(t, out, "[FAIL] 目标模型计数：实际 1，预期 2")
}

// T15 verify：同 type 重复默认必须 FAIL。
func TestT15VerifyDefaultsDuplicate(t *testing.T) {
	env := migratedModelsEnv(t)
	seedModel(t, env, modelSeed{ID: "t2", TenantID: 10024, Name: "T2", Type: "embedding", IsDefault: true})

	out, err := runVerify15(t, env)
	require.Error(t, err)
	require.Contains(t, out, "多个 type 存在重复默认：embedding=2")
}

// T15 verify：悬空 model_id 必须 FAIL（wiki_config / memory_item_embeddings）。
func TestT15VerifyDanglingModelRefs(t *testing.T) {
	env := migratedModelsEnv(t)
	insertKnowledgeBase(t, env, "kb1", 10024, "m1", "m1")
	require.NoError(t, env.DB.Exec(
		`UPDATE knowledge_bases SET wiki_config = '{"synthesis_model_id":"missing-wiki"}' WHERE id = 'kb1'`).Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO memory_item_embeddings (item_id, tenant_id, subject_id, model_id, dims) "+
			"VALUES ('mi1', 10024, 'sub1', 'missing-mem', 8)").Error)

	out, err := runVerify15(t, env)
	require.Error(t, err)
	require.Contains(t, out, "knowledge_bases_wiki_config_synthesis_model_id=1")
	require.Contains(t, out, "memory_item_embeddings_model_id=1")
}

// T15 verify：10024 资源引用 10001 被跳过模型 FAIL；改引 10024/10000 内置模型 PASS。
func TestT15VerifyTenantConsistency(t *testing.T) {
	env := migratedModelsEnv(t)
	insertKnowledgeBase(t, env, "kb1", 10024, "b1", "t1")

	out, err := runVerify15(t, env)
	require.Error(t, err)
	require.Contains(t, out, "[FAIL] 模型引用租户一致")
	require.Contains(t, out, "引用了非 10024/10000 模型（knowledge_bases_embedding_model_id=1）")
	require.Contains(t, out, "dangling_knowledge_bases_embedding_model_id=1",
		"10001 模型不属于运行时认可范围，悬空检查同样应报")

	require.NoError(t, env.DB.Exec(
		"UPDATE knowledge_bases SET embedding_model_id = 'm1' WHERE id = 'kb1'").Error)
	_, err = runVerify15(t, env)
	require.NoError(t, err, "引用 10024 已迁模型应 PASS")

	// Q2：10000 非内置模型运行时不可用，门禁必须 FAIL。
	seedModel(t, env, modelSeed{ID: "p1", TenantID: 10000, Name: "P1", Type: "embedding"})
	require.NoError(t, env.DB.Exec(
		"UPDATE knowledge_bases SET embedding_model_id = 'p1' WHERE id = 'kb1'").Error)
	_, err = runVerify15(t, env)
	require.Error(t, err, "10000 非内置模型应 FAIL")
	require.Contains(t, out, "knowledge_bases_embedding_model_id=1")

	require.NoError(t, env.DB.Exec("UPDATE models SET is_builtin = 1 WHERE id = 'p1'").Error)
	_, err = runVerify15(t, env)
	require.NoError(t, err, "10000 内置模型应 PASS")
}

// T15 verify：metadata 缺失——目标有模型严格 FAIL；源/目标都为 0 则 WARN 通过。
func TestT15VerifyMetadataMissing(t *testing.T) {
	t.Run("target has models fails", func(t *testing.T) {
		env := newModelsEnv(t)
		dropTenantRows(t, env, 10001, 10022)
		seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "embedding"})

		out, err := runVerify15(t, env)
		require.Error(t, err)
		require.Contains(t, out, "缺少已完成的 migrate-models metadata")
	})

	t.Run("zero source and target warns", func(t *testing.T) {
		env := newModelsEnv(t)
		dropTenantRows(t, env, 10001, 10022)

		out, err := runVerify15(t, env)
		require.NoError(t, err)
		require.Contains(t, out, "源/目标迁移计数均为 0")
		require.Contains(t, out, "跳过对账")
	})
}
