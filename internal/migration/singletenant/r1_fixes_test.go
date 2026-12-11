package singletenant

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func runT16RegistryResume(t *testing.T, env *Env) error {
	t.Helper()
	env.ConfirmStorage = "local"
	env.DryRun = false
	registry := &Registry{Steps: []*Step{{
		Name: "migrate-10022", Title: "重归属", Implemented: true, Run: RunMigrate10022,
	}}}
	return registry.Run(context.Background(), env, RunOptions{Only: "migrate-10022", Resume: true})
}

// H3：事务已提交但 markCompleted 失败（步骤 running）后 --resume，metadata 身份保留，
// bootstrap 仍不把迁入 HR agent 绑进全员组。
func TestR1H3CommittedThenMarkCompletedFailure(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))

	// 模拟提交成功、verify/markCompleted 失败：步骤停在 running。
	require.NoError(t, env.markRunning("migrate-10022"))
	require.NoError(t, runT16RegistryResume(t, env))

	rec, err := env.loadStep("migrate-10022")
	require.NoError(t, err)
	require.Equal(t, StepStatusCompleted, rec.Status)
	require.Contains(t, rec.Metadata, `"kb_id_kb1":1`, "resume 后必须保留 KB 身份")
	require.Contains(t, rec.Metadata, `"agent_id_ag1":1`, "resume 后必须保留 agent 身份")

	_, err = RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)
	var agentBindings int64
	require.NoError(t, env.DB.Table("permission_group_agents").Count(&agentBindings).Error)
	require.Zero(t, agentBindings, "HR agent 默认不得绑入全员组")
}

// H-2：KB 存储默认值放行；bucket/endpoint/secret 非空或 provider 不一致拒绝；
// dry-run 输出 dry_run_gate_failures。
func TestR1H2KBStorageDefaultValues(t *testing.T) {
	env, _ := newT18Env(t)
	insertKnowledgeBase(t, env, "kb22", 10022, "m1", "m1")
	plan := &tenantDeletePlan{
		AllIDs: []uint64{10022},
		Targets: []tenantDeleteTarget{{
			ID:     10022,
			Stores: []objectStoreConfig{{Provider: "minio"}},
		}},
	}
	setKBStorage := func(cos, provider string) {
		require.NoError(t, env.DB.Exec(
			`UPDATE knowledge_bases SET cos_config = ?, storage_provider_config = ? WHERE id = 'kb22'`,
			cos, provider).Error)
	}

	setKBStorage(`{}`, `{"provider":"minio"}`)
	require.NoError(t, gateTargetKBStorageOverrides(env, plan), "全空默认值应放行")
	setKBStorage(`{"bucket_name":"b"}`, `{"provider":"minio"}`)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "bucket 非空必须拒绝")
	setKBStorage(`{"endpoint":"e"}`, `{"provider":"minio"}`)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "endpoint 非空必须拒绝")
	setKBStorage(`{"secret_id":"s"}`, `{"provider":"minio"}`)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "secret 非空必须拒绝")
	setKBStorage(`{}`, `{"provider":"local"}`)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "provider 不一致必须拒绝")
	setKBStorage(`{}`, `{"provider":"minio","mode":"docker"}`)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "额外 mode 字段必须拒绝")

	// dry-run 输出 dry_run_gate_failures（目标默认 local，KB 写 minio 为不一致）。
	setKBStorage(`{}`, `{"provider":"minio"}`)
	env.DryRun = true
	buf := &bytes.Buffer{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err)
	require.Positive(t, result.Counts["dry_run_gate_failures"])
	require.Contains(t, strings.Join(result.Notes, "\n"), "[dry-run gate] KB 独立存储")
}

// H-3：10001/个人空间自己的双 binding 资源不拦；只有 knowledge binding 指向
// 10024 已迁 knowledge、resource 仍在待删空间才 FAIL。
func TestR1H3SharedAttachmentScope(t *testing.T) {
	env, _ := newT18Env(t)
	insertKnowledgePath(t, env, "k22", 10022, "kb22", "", false)
	insertKnowledgePath(t, env, "k24", 10024, "kb24", "", false)
	insertResource(t, env, "rOwn", 10022, "local://10022/rOwn.bin", "x", false)
	insertResourceBinding(t, env, "rbOwnM", "rOwn", 10022, "message", "m1")
	insertResourceBinding(t, env, "rbOwnK", "rOwn", 10022, "knowledge", "k22")
	plan := &tenantDeletePlan{AllIDs: []uint64{10022}}
	require.NoError(t, gateSharedAttachmentResources(env, plan),
		"knowledge 仍在 10022 的自身双 binding 资源不得误拦")

	insertResource(t, env, "rMigrated", 10022, "local://10022/rMigrated.bin", "y", false)
	insertResourceBinding(t, env, "rbMigM", "rMigrated", 10022, "message", "m1")
	insertResourceBinding(t, env, "rbMigK", "rMigrated", 10022, "knowledge", "k24")
	require.Error(t, gateSharedAttachmentResources(env, plan),
		"knowledge 已迁 10024、resource 仍在待删空间必须 FAIL")
}

// M-1：SHA256SUMS 放快照根目录可用；超过行数上限显式 FAIL，不静默截断。
func TestR1M1SHA256RootAndLimit(t *testing.T) {
	dir := snapshotFixture(t)
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	buf := &bytes.Buffer{}
	env := &Env{SnapshotPath: dir, Out: buf}
	_, err := RunSnapshotCheck(context.Background(), env)
	require.NoError(t, err, "根目录 SHA256SUMS 布局应通过")
	require.Contains(t, buf.String(), "SHA256 重算")

	path := filepath.Join(t.TempDir(), "SHA256SUMS")
	var builder strings.Builder
	for i := 0; i <= sha256EntryLimit; i++ {
		builder.WriteString(strings.Repeat("a", 64) + "  f" + string(rune('a'+i%26)) + ".txt\n")
	}
	require.NoError(t, os.WriteFile(path, []byte(builder.String()), 0o600))
	_, err = readSHA256Entries(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "拒绝静默截断")
}

// H-1：源空间已删除但存在 completed delete-tenants:* 子步骤时 preflight 降 WARN 不 FAIL。
func TestR1H1PreflightAfterPartialDelete(t *testing.T) {
	env, _ := newT18Env(t)
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	require.NoError(t, env.DB.Exec("DELETE FROM tenants WHERE id IN (10001, 10022)").Error)
	require.NoError(t, env.ensureStepsTable())
	require.NoError(t, env.markRunning(deleteSubStepPrefix+"10001"))
	require.NoError(t, env.markCompleted(deleteSubStepPrefix+"10001", "{}"))
	env.DryRun = true
	env.ExpectedSchemaVersion = 56
	buf := &bytes.Buffer{}
	env.Out = buf

	_, err := RunPreflight(context.Background(), env)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "已删除（delete-tenants 已部分完成，重跑允许）")
	require.Contains(t, buf.String(), "预检结论：PASS")
}
