package singletenant

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// T16 用例 8：bootstrap 全员组绑定、迁入 agent 默认不进、幂等、--bind-all-agents。
func TestT16BootstrapGroups(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))

	result, err := RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Counts["target_kbs"])
	require.EqualValues(t, 0, result.Counts["target_agents"], "迁入 agent 默认不进全员组")
	require.EqualValues(t, 2, result.Counts["kb_bindings"])
	require.EqualValues(t, 1, result.Counts["group_created"])

	var groupID string
	require.NoError(t, env.DB.Table("permission_groups").
		Select("id").Where("tenant_id = ? AND is_all_members = ?", 10024, true).
		Scan(&groupID).Error)
	require.NotEmpty(t, groupID)
	var kbBindings int64
	require.NoError(t, env.DB.Table("permission_group_knowledge_bases").
		Where("group_id = ?", groupID).Count(&kbBindings).Error)
	require.EqualValues(t, 2, kbBindings)

	second, err := RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 0, second.Counts["kb_bindings"], "幂等：不重复绑定")
	require.EqualValues(t, 0, second.Counts["group_created"])

	env.BindAllAgents = true
	all, err := RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, all.Counts["target_agents"])
	require.EqualValues(t, 1, all.Counts["agent_bindings"], "--bind-all-agents 绑定全部 10024 自定义 agent")
}

// T16 用例 8：无 T16 metadata 时 apply 拒绝全绑，dry-run 不绑定。
func TestT16BootstrapRequiresMetadata(t *testing.T) {
	env, _ := newT16Env(t)
	insertKnowledgeBase(t, env, "kbT", 10024, "m1", "m1")
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10024, Name: "embed", Type: "embedding"})
	require.NoError(t, env.DB.Exec(
		"INSERT INTO custom_agents (id, name, is_builtin, tenant_id, config) "+
			"VALUES ('agT', 't', 0, 10024, '{}')").Error)

	_, err := RunBootstrapGroups(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "未找到已完成的 migrate-10022 metadata")

	env.DryRun = true
	result, err := RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 0, result.Counts["planned_agent_binds"])
	require.Contains(t, strings.Join(result.Notes, "\n"), "dry-run 不绑定 agent")
}

// T16 用例 13：T16 专项 verify 在迁移后 PASS；全局 verify 的 10022 残留属 T18 预期。
func TestT16VerifySpecific(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT16Migration(context.Background(), env, report))
	for _, item := range report.items {
		t.Logf("[report] %s %s：%s", item.status, item.name, item.detail)
	}
	require.Zero(t, report.failures(), "T16 专项 verify 应 PASS")
	require.EqualValues(t, 1, report.counts["t16_migrated_kbs"])

	// 未执行 bootstrap：全员组检查应 FAIL。
	bootstrapReport := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkBootstrapGroups(env, bootstrapReport))
	require.Equal(t, 1, bootstrapReport.failures())
	require.Contains(t, bootstrapReport.items[0].detail, "缺少 is_all_members=true 的全员组")

	// 全局 verify 仍会因 10022 的会话/成员/内置 agent 残留 FAIL（T18 预期）。
	buf := &strings.Builder{}
	env.Out = buf
	_, verifyErr := RunVerify(context.Background(), env)
	require.Error(t, verifyErr)
	require.Contains(t, buf.String(), "残留 tenants")
	require.Contains(t, buf.String(), "T16 孤儿对象")
}

// T16 用例 13 补充：bootstrap 后全员组检查 PASS。
func TestT16VerifyBootstrapPasses(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))
	_, err := RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkBootstrapGroups(env, report))
	require.Zero(t, report.failures())
	require.EqualValues(t, 0, report.counts["t16_unbound_kbs"])
}
