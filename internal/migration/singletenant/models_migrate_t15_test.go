package singletenant

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// T15 AC-15/17：dry-run 只读计划，models tenant 不变、不建步骤表，输出计划/重名/跳过。
func TestT15MigrateModelsDryRunZeroWrite(t *testing.T) {
	env := newModelsEnv(t)
	env.DryRun = true
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10001, Name: "A", Type: "embedding"})
	seedModel(t, env, modelSeed{ID: "m2", TenantID: 10022, Name: "B", Type: "embedding"})
	seedModel(t, env, modelSeed{ID: "b1", TenantID: 10001, Name: "B1", Type: "embedding", Builtin: true})
	seedModel(t, env, modelSeed{ID: "d1", TenantID: 10001, Name: "D1", Type: "embedding", ManagedBy: "loader"})
	seedModel(t, env, modelSeed{ID: "s1", TenantID: 10001, Name: "S1", Type: "embedding", Deleted: true})
	seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "A", Type: "embedding"})

	result, err := RunMigrateModels(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Counts["planned"])
	require.EqualValues(t, 2, result.Counts["eligible"])
	require.EqualValues(t, 3, result.Counts["source_10001_models"])
	require.EqualValues(t, 1, result.Counts["skipped_builtin"])
	require.EqualValues(t, 1, result.Counts["skipped_managed"])
	require.EqualValues(t, 1, result.Counts["skipped_deleted"])
	require.EqualValues(t, 1, result.Counts["name_conflicts"])
	require.EqualValues(t, 1, result.Counts["renamed"])
	require.False(t, env.StepsTableExists(), "dry-run 不得创建步骤表")

	for id, wantTenant := range map[string]uint64{"m1": 10001, "m2": 10022} {
		tenantID, _, _, _ := readModel(t, env, id)
		require.Equal(t, wantTenant, tenantID, "dry-run 不得改动 %s 的 tenant_id", id)
	}

	buf := &bytes.Buffer{}
	env.Out = buf
	require.NoError(t, runMigrateViaRegistry(t, env, false))
	out := buf.String()
	require.Contains(t, out, "[plan] migrate-models")
	require.Contains(t, out, "[rename]")
	require.Contains(t, out, "[skip]")
}

// T15：apply 只迁可迁移行；内置/托管/软删跳过，源可迁残留 0，ID 不变。
func TestT15MigrateModelsApply(t *testing.T) {
	env := newModelsEnv(t)
	seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "embedding", IsDefault: true})
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10001, Name: "A", Type: "embedding", IsDefault: true})
	seedModel(t, env, modelSeed{ID: "m2", TenantID: 10022, Name: "B", Type: "rerank", IsDefault: true})
	seedModel(t, env, modelSeed{ID: "b1", TenantID: 10001, Name: "B1", Type: "embedding", Builtin: true})
	seedModel(t, env, modelSeed{ID: "d1", TenantID: 10001, Name: "D1", Type: "embedding", ManagedBy: "loader"})
	seedModel(t, env, modelSeed{ID: "s1", TenantID: 10001, Name: "S1", Type: "embedding", Deleted: true})

	result, err := RunMigrateModels(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Counts["migrated"])
	require.EqualValues(t, 1, result.Counts["target_before"])
	require.EqualValues(t, 3, result.Counts["target_after"])

	tenantID, name, isDefault, _ := readModel(t, env, "m1")
	require.Equal(t, uint64(10024), tenantID)
	require.Equal(t, "A", name)
	require.False(t, isDefault, "目标已有 embedding 默认，迁移模型必须 false")
	tenantID, _, isDefault, _ = readModel(t, env, "m2")
	require.Equal(t, uint64(10024), tenantID)
	require.True(t, isDefault, "目标无 rerank 默认，稳定顺序首个迁移模型保留默认")

	for id, wantTenant := range map[string]uint64{"b1": 10001, "d1": 10001, "s1": 10001} {
		tenantID, _, _, _ = readModel(t, env, id)
		require.Equal(t, wantTenant, tenantID, "%s 必须留在源空间", id)
	}
	require.EqualValues(t, 3, effectiveModelCount(t, env, 10024))
	residual, err := countMigratableModelResidual(env)
	require.NoError(t, err)
	require.Zero(t, residual, "源空间可迁移残留必须为 0")
}

// T15：重名策略 suffix/keep 与非法策略。
func TestT15MigrateModelsNameConflict(t *testing.T) {
	t.Run("suffix second source keeps first", func(t *testing.T) {
		env := newModelsEnv(t)
		seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "embedding"})
		seedModel(t, env, modelSeed{ID: "a", TenantID: 10001, Name: "X", Type: "embedding"})
		seedModel(t, env, modelSeed{ID: "b", TenantID: 10022, Name: "X", Type: "embedding"})

		result, err := RunMigrateModels(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 1, result.Counts["name_conflicts"])
		require.EqualValues(t, 1, result.Counts["renamed"])
		_, firstName, _, _ := readModel(t, env, "a")
		_, secondName, _, _ := readModel(t, env, "b")
		require.Equal(t, "X", firstName, "第一个 X 无冲突，保留原名")
		require.Equal(t, "X (10022)", secondName, "第二个 X 加源空间后缀")
	})

	t.Run("keep keeps original names", func(t *testing.T) {
		env := newModelsEnv(t)
		env.OnConflict = "keep"
		seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "embedding"})
		seedModel(t, env, modelSeed{ID: "a", TenantID: 10001, Name: "X", Type: "embedding"})
		seedModel(t, env, modelSeed{ID: "b", TenantID: 10022, Name: "X", Type: "embedding"})

		result, err := RunMigrateModels(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 1, result.Counts["name_conflicts"])
		require.EqualValues(t, 0, result.Counts["renamed"])
		_, firstName, _, _ := readModel(t, env, "a")
		_, secondName, _, _ := readModel(t, env, "b")
		require.Equal(t, "X", firstName)
		require.Equal(t, "X", secondName)
	})

	t.Run("invalid policy rejected", func(t *testing.T) {
		env := newModelsEnv(t)
		env.OnConflict = "bogus"
		_, err := RunMigrateModels(context.Background(), env)
		require.Error(t, err)
		require.Contains(t, err.Error(), "只支持 keep 或 suffix")
	})
}

// T15：默认模型收敛——目标已有该 type 默认则全 false；否则稳定顺序保留一个。
func TestT15MigrateModelsDefaultConvergence(t *testing.T) {
	t.Run("target already has default", func(t *testing.T) {
		env := newModelsEnv(t)
		seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "embedding", IsDefault: true})
		seedModel(t, env, modelSeed{ID: "m1", TenantID: 10001, Name: "A", Type: "embedding", IsDefault: true})
		seedModel(t, env, modelSeed{ID: "m2", TenantID: 10022, Name: "B", Type: "embedding", IsDefault: true})

		_, err := RunMigrateModels(context.Background(), env)
		require.NoError(t, err)
		for _, id := range []string{"m1", "m2"} {
			_, _, isDefault, _ := readModel(t, env, id)
			require.False(t, isDefault, "%s 必须置 false", id)
		}
	})

	t.Run("target has no default picks stable first", func(t *testing.T) {
		env := newModelsEnv(t)
		seedModel(t, env, modelSeed{ID: "t1", TenantID: 10024, Name: "T", Type: "other"})
		seedModel(t, env, modelSeed{ID: "r1", TenantID: 10001, Name: "R1", Type: "rerank", IsDefault: true})
		seedModel(t, env, modelSeed{ID: "r2", TenantID: 10022, Name: "R2", Type: "rerank", IsDefault: true})

		_, err := RunMigrateModels(context.Background(), env)
		require.NoError(t, err)
		_, _, firstDefault, _ := readModel(t, env, "r1")
		_, _, secondDefault, _ := readModel(t, env, "r2")
		require.True(t, firstDefault, "稳定顺序（tenant_id,id）首个保留默认")
		require.False(t, secondDefault)

		var defaults int64
		require.NoError(t, env.DB.Table("models").
			Where("tenant_id = ? AND type = ? AND is_default = ? AND deleted_at IS NULL",
				10024, "rerank", true).Count(&defaults).Error)
		require.EqualValues(t, 1, defaults, "每 type 至多 1 个默认")
	})
}

// T15：parameters 加密串迁移前后字节不变，不解密/不重写。
func TestT15MigrateModelsParametersUnchanged(t *testing.T) {
	env := newModelsEnv(t)
	const parameters = `{"api_key":"enc:v1:abcd","base_url":"https://example.test"}`
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10001, Name: "A", Type: "embedding", Parameters: parameters})
	_, _, _, before := readModel(t, env, "m1")

	_, err := RunMigrateModels(context.Background(), env)
	require.NoError(t, err)
	_, _, _, after := readModel(t, env, "m1")
	require.Equal(t, before, after)
	require.Equal(t, parameters, after)
}

// T15：重复 apply 幂等：第二次迁移数 0，目标计数不变。
func TestT15MigrateModelsIdempotent(t *testing.T) {
	env := newModelsEnv(t)
	env.Out = &bytes.Buffer{}
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10001, Name: "A", Type: "embedding"})
	require.NoError(t, runMigrateViaRegistry(t, env, false))

	rec, err := env.loadStep("migrate-models")
	require.NoError(t, err)
	require.Equal(t, StepStatusCompleted, rec.Status)
	require.Contains(t, rec.Metadata, `"migrated":1`)
	require.EqualValues(t, 1, effectiveModelCount(t, env, 10024))

	require.NoError(t, runMigrateViaRegistry(t, env, true))
	rec, err = env.loadStep("migrate-models")
	require.NoError(t, err)
	require.Contains(t, rec.Metadata, `"migrated":0`)
	require.EqualValues(t, 1, effectiveModelCount(t, env, 10024), "重跑不得重复迁移")
}

// T15：10000 硬保护与源=目标拒绝。
func TestT15MigrateModelsHardProtection(t *testing.T) {
	t.Run("source 10000", func(t *testing.T) {
		env := newModelsEnv(t)
		env.SourceModelTenantID = 10000
		_, err := RunMigrateModels(context.Background(), env)
		require.Error(t, err)
		require.Contains(t, err.Error(), "受硬保护")
	})
	t.Run("target 10000", func(t *testing.T) {
		env := newModelsEnv(t)
		env.TargetTenantID = 10000
		_, err := RunMigrateModels(context.Background(), env)
		require.Error(t, err)
		require.Contains(t, err.Error(), "受硬保护")
	})
	t.Run("source equals target", func(t *testing.T) {
		env := newModelsEnv(t)
		env.TargetTenantID = 10001
		env.SourceModelTenantID = 10001
		_, err := RunMigrateModels(context.Background(), env)
		require.Error(t, err)
		require.Contains(t, err.Error(), "源空间与目标空间相同")
	})
}

// T15：dry-run 输出被跳过但仍有引用的 [ref] 清单。
func TestT15MigrateModelsDryRunRefList(t *testing.T) {
	env := newModelsEnv(t)
	env.DryRun = true
	seedModel(t, env, modelSeed{ID: "b1", TenantID: 10001, Name: "B1", Type: "embedding", Builtin: true})
	insertKnowledgeBase(t, env, "kb1", 10024, "b1", "")

	result, err := RunMigrateModels(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Counts["skipped_referenced"])
	require.True(t, strings.Contains(strings.Join(result.Notes, "\n"), "[ref]"))

	buf := &bytes.Buffer{}
	env.Out = buf
	require.NoError(t, runMigrateViaRegistry(t, env, false))
	require.Contains(t, buf.String(), "仍被 1 处引用")
}
