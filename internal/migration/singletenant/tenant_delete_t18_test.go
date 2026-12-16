package singletenant

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// T18 场景 4/7/9/10/11/13/14：完整删除 + 停写 + 孤儿审计 + 对象/DB 残留 + verify。
func TestT18HappyPathAndVerify(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)

	require.NoError(t, runT18ViaRegistry(t, env, 2))

	for _, id := range []uint64{10001, 10022} {
		require.Zero(t, tenantCount(t, env, id), "空间 %d 应已删除", id)
	}
	require.EqualValues(t, 1, tenantCount(t, env, 10000))
	require.EqualValues(t, 1, tenantCount(t, env, 10024))

	for _, table := range []string{"knowledge_bases", "knowledges", "resources", "custom_agents", "sessions"} {
		var n int64
		require.NoError(t, env.DB.Table(table).Where("tenant_id IN ?", []uint64{10001, 10022}).Count(&n).Error)
		require.Zero(t, n, "%s 残留应为 0", table)
	}
	var msgCount int64
	require.NoError(t, env.DB.Table("messages").Where("id = 'msg22'").Count(&msgCount).Error)
	require.Zero(t, msgCount, "messages 必须按 sessions 父表删除")

	// audit_logs 保留；孤儿与空间删除审计存在；users 不删。
	var keepAudit, purged, orphanAudits int64
	require.NoError(t, env.DB.Table("audit_logs").Where("action = 'test.keep'").Count(&keepAudit).Error)
	require.NoError(t, env.DB.Table("audit_logs").Where("action = 'tenant.purged'").Count(&purged).Error)
	require.NoError(t, env.DB.Table("audit_logs").
		Where("action = 'tenant.orphan_accepted'").Count(&orphanAudits).Error)
	require.EqualValues(t, 1, keepAudit, "audit_logs 必须保留")
	require.EqualValues(t, 2, purged)
	require.EqualValues(t, 2, orphanAudits)
	var users int64
	require.NoError(t, env.DB.Table("users").Count(&users).Error)
	require.EqualValues(t, 3, users, "users 不删")

	var orphanHome sql.NullInt64
	require.NoError(t, env.DB.Table("users").Select("tenant_id").
		Where("id = 'u-orphan22'").Row().Scan(&orphanHome))
	require.False(t, orphanHome.Valid, "删除后孤儿账号 home 应变 NULL")
	var orphanPrefs string
	require.NoError(t, env.DB.Table("users").Select("preferences").
		Where("id = 'u-orphan22'").Scan(&orphanPrefs).Error)
	require.NotContains(t, orphanPrefs, "10022", "孤儿 last_active 不得再指向已删空间")
	rec, err := env.loadStep("delete-tenants")
	require.NoError(t, err)
	require.Contains(t, rec.Metadata, `"orphan_homes_cleared":2`, "只按 accept 清单置空 2 个")

	// 跨租户/组织/收藏清理；10024 对象保留、待删前缀清空。
	var orgs, shares, favorites int64
	require.NoError(t, env.DB.Table("organizations").Where("id = 'org22'").Count(&orgs).Error)
	require.NoError(t, env.DB.Table("kb_shares").Where("id = 'share22'").Count(&shares).Error)
	require.NoError(t, env.DB.Table("user_resource_favorites").
		Where("resource_id = 'kb22'").Count(&favorites).Error)
	require.Zero(t, orgs)
	require.Zero(t, shares)
	require.Zero(t, favorites)
	require.Equal(t, "keep24", readLocalFile(t, baseDir, "10024/kbT/doc.txt"))
	for _, id := range []string{"10022", "10001"} {
		_, statErr := os.Stat(filepath.Join(baseDir, id))
		require.True(t, os.IsNotExist(statErr), "对象前缀 %s 应已删除", id)
	}

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT18Deletion(context.Background(), env, report))
	require.Zero(t, report.failures(), "删除后 T18 verify 应 PASS")

	// 二次 apply：整体步骤 completed，runner 直接 skip。
	before := tenantCount(t, env, 10024)
	require.NoError(t, runT18ViaRegistry(t, env, 2))
	require.Equal(t, before, tenantCount(t, env, 10024))
}

// T18 场景 3：前置步骤未完成时 apply 被拒，DB/对象零改动。
func TestT18PrerequisiteGate(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	t18SetConfirm(t, env, 2)
	require.NoError(t, env.markFailed("migrate-models", context.Canceled))

	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "migrate-models 未完成")
	require.EqualValues(t, 1, tenantCount(t, env, 10022))
	_, statErr := os.Stat(filepath.Join(baseDir, "10022"))
	require.NoError(t, statErr, "门禁失败不得删除对象")
}

// T18 场景 5：provider 非 local/minio 时门禁 FAIL，DB 零改动。
func TestT18ProviderGate(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO storage_backends (id, tenant_id, name, provider, config, source, status) "+
			"VALUES ('sb-s3', 10022, 's3', 's3', ?, 'user', 'active')",
		`{"endpoint":"s3.example.test","bucket_name":"b"}`).Error)
	// T26：未被任何 KB/资源引用的空云后端不阻塞；本用例要验证「实际使用」的
	// 不支持 provider 仍在门禁阶段拒绝，因此让 kb22 显式引用 sb-s3。
	require.NoError(t, env.DB.Exec(
		"UPDATE knowledge_bases SET storage_backend_id = 'sb-s3', "+
			"storage_provider_config = ? WHERE id = 'kb22'",
		`{"provider":"s3"}`).Error)
	t18SetConfirm(t, env, 2)

	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "不支持按前缀删除")
	require.EqualValues(t, 1, tenantCount(t, env, 10022))
	_, statErr := os.Stat(filepath.Join(baseDir, "10022"))
	require.NoError(t, statErr)
}

// T18 场景 6：local 根目录不存在时 FAIL，不能当已清理。
func TestT18LocalRootMissing(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	t18SetConfirm(t, env, 2)
	t.Setenv("LOCAL_STORAGE_BASE_DIR", filepath.Join(baseDir, "missing-root"))

	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "本地存储根目录不可用")
	require.EqualValues(t, 1, tenantCount(t, env, 10022))
}

// T18 场景 1/2：对象步骤失败（最后一个空间）后重跑可收敛到 completed。
func TestT18ObjectFailureAndLastSpaceRerun(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	t18SetConfirm(t, env, 2)

	// T26 §6 新设计（监管者 H 采纳）：允许“删到一半失败”后同指纹重跑收敛，
	// 对象删除开始前按「空间 + 指纹」落已开始标记，重跑见本空间本指纹标记时
	// 才豁免前缀缺失。这里只锁 kb22 子目录（0500）：os.RemoveAll 会继续清理
	// 其他子目录，因此 res/r22.bin 在失败前已被删除，而 kb22/doc.txt 因父目录
	// 不可写保留——证明首轮确实是“删到一部分 active 文件后失败”，不是删除前失败。
	activeDir := filepath.Join(baseDir, "10022", "kb22")
	require.NoError(t, os.Chmod(activeDir, 0o500))
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "空间 10022 删除失败")
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "最后一个空间失败时 tenants 行仍在")
	require.Zero(t, tenantCount(t, env, 10001), "前一个空间应已完成")
	// 断言首轮确实删掉了一部分 active 文件、同时仍有 active 文件因注入失败保留（中途失败）。
	var deletedActive, remainingActive int
	for _, rel := range []string{"10022/kb22/doc.txt", "10022/res/r22.bin"} {
		_, statErr := os.Stat(filepath.Join(baseDir, filepath.FromSlash(rel)))
		if os.IsNotExist(statErr) {
			deletedActive++
			continue
		}
		require.NoError(t, statErr)
		remainingActive++
	}
	require.Positive(t, deletedActive,
		"首轮必须在删除一部分 active 文件后才失败（中途失败注入，不能只测删除前失败）")
	require.Positive(t, remainingActive,
		"失败时必须仍有 active 文件尚未删除（证明失败发生在删完之前）")

	// 10022 未删：停写动作应已生效且可核对。
	var revoked sql.NullString
	require.NoError(t, env.DB.Table("tenant_api_keys").Select("revoked_at").
		Where("tenant_id = 10022").Row().Scan(&revoked))
	require.True(t, revoked.Valid, "API key 应吊销")
	var enabled bool
	require.NoError(t, env.DB.Table("im_channels").Select("enabled").
		Where("id = 'im22'").Scan(&enabled).Error)
	require.False(t, enabled, "IM 渠道应禁用")
	var dsStatus string
	require.NoError(t, env.DB.Table("data_sources").Select("status").
		Where("id = 'ds22'").Scan(&dsStatus).Error)
	require.Equal(t, "paused", dsStatus)
	var syncStatus string
	require.NoError(t, env.DB.Table("sync_logs").Select("status").
		Where("id = 'sl22'").Scan(&syncStatus).Error)
	require.NotEqual(t, "running", syncStatus)

	require.NoError(t, os.Chmod(activeDir, 0o755))
	t18SetConfirm(t, env, 2)
	_, err = RunDeleteTenants(context.Background(), env)
	require.NoError(t, err, "修复对象权限后重跑应完成")
	require.Zero(t, tenantCount(t, env, 10022))
	for _, id := range []string{"10022", "10001"} {
		_, statErr := os.Stat(filepath.Join(baseDir, id))
		require.True(t, os.IsNotExist(statErr), "重跑后对象前缀 %s 应清空", id)
	}
	var completed int64
	require.NoError(t, env.DB.Table(StepsTable).
		Where("step IN ? AND status = ?", []string{"delete-tenants:10001", "delete-tenants:10022"},
			StepStatusCompleted).Count(&completed).Error)
	require.EqualValues(t, 2, completed)
}

// T18 场景 4：孤儿账号接受数不一致必须拒绝。
func TestT18OrphanCountGate(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)

	for _, accept := range []int64{0, 1} {
		t18SetConfirm(t, env, accept)
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err)
		require.Contains(t, err.Error(), "孤儿账号 2 个")
		require.EqualValues(t, 1, tenantCount(t, env, 10022))
	}
}

// T18 用例 7/8/15：dry-run 清单/脱敏零写、confirm-tenants 门禁、10000/10024 硬保护。
func TestT18ManifestAndHardProtection(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	plan := t18SetConfirm(t, env, 2)

	env.DryRun = true
	buf := &strings.Builder{}
	env.Out = buf
	_, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err)
	out := buf.String()
	require.Contains(t, out, "[plan] 待删空间 2 个")
	require.Contains(t, out, "[target] 10022")
	require.Contains(t, out, "对象前缀=10022")
	require.Contains(t, out, plan.Digest)
	require.NotContains(t, out, baseDir, "dry-run 不得打印完整本地根路径")
	require.NotContains(t, out, "u-orphan22", "孤儿账号必须脱敏")
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "dry-run 零写")
	_, statErr := os.Stat(filepath.Join(baseDir, "10022"))
	require.NoError(t, statErr)

	env.DryRun = false
	env.ConfirmTenants = ""
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--confirm-tenants")

	env.ConfirmTenants = "wrong"
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "删除清单与 dry-run 不一致")

	// 通过子步骤把 10024 混入清单：硬保护必须拒绝。
	env.ConfirmTenants = plan.Digest + ""
	require.NoError(t, env.markRunning(deleteSubStepPrefix+"10024"))
	require.NoError(t, env.markCompleted(deleteSubStepPrefix+"10024", "{}"))
	plan2, err := buildTenantDeletePlan(env)
	require.NoError(t, err)
	env.ConfirmTenants = plan2.Digest
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "受硬保护")
}

// T18 用例 8：Retained>0 时门禁拒绝（10024 行引用 10022 前缀）。
func TestT18RetainedGate(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	insertKnowledgePath(t, env, "kBad", 10024, "kbT", "local://10022/kb22/doc.txt", false)
	t18SetConfirm(t, env, 2)

	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "仍被非待删数据引用路径前缀")
	require.EqualValues(t, 1, tenantCount(t, env, 10022))
}

// T18 D18-1 窄条件：accept 清单外的未软删账号仍以目标空间为 home 时必须 FAIL，
// 不能把清单外账号一起置空。
func TestT18OrphanListNarrowness(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	seedT17User(t, env, t17UserSeed{ID: "u-extra", Email: "extra@example.com", Home: 10022})

	counts := map[string]int64{}
	err := clearTargetOrphanHomes(env,
		tenantDeleteTarget{ID: 10022, OrphanIDs: []string{"u-orphan22"}}, counts)
	require.Error(t, err)
	require.Contains(t, err.Error(), "不在 accept 孤儿清单内")
	var home sql.NullInt64
	require.NoError(t, env.DB.Table("users").Select("tenant_id").
		Where("id = 'u-orphan22'").Row().Scan(&home))
	require.True(t, home.Valid, "门禁失败时不得部分置空")
	require.EqualValues(t, 10022, home.Int64)
}

// T18 用例 12：Qdrant 只按删除前 KB ID 列表构造过滤，不用宽过滤。
func TestT18QdrantKBsFilter(t *testing.T) {
	filter := qdrantKBsFilter([]string{"kb-a", "kb-b"})
	require.Len(t, filter.Must, 1)
	require.Empty(t, filter.MustNot)
	field := filter.Must[0].GetField()
	require.Equal(t, "knowledge_base_id", field.Key)
	require.Equal(t, []string{"kb-a", "kb-b"}, field.GetMatch().GetKeywords().GetStrings())
}
