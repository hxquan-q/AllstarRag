package singletenant

// T26 r4 真实入口红/绿补测（N-H1）：
// 通过 DefaultRegistry().Run 验证入口写权限探测发生在任何 DB 写（含步骤表）之前，
// 且全链开头轻量探测不会误拦可写 local base 下的 T15。

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26r4EntryCounts(t *testing.T, env *Env) map[string]int64 {
	t.Helper()
	tables := []string{
		"tenants", "audit_logs", "knowledge_bases", "knowledges", "resources",
		"storage_backends", "tenant_members", "users", "models",
	}
	counts := map[string]int64{}
	for _, table := range tables {
		var n int64
		require.NoError(t, env.DB.Table(table).Count(&n).Error)
		counts[table] = n
	}
	return counts
}

func t26r4IDTenant(t *testing.T, env *Env, table, id string) uint64 {
	t.Helper()
	var row struct {
		TenantID uint64 `gorm:"column:tenant_id"`
	}
	require.NoError(t, env.DB.Table(table).Select("tenant_id").
		Where("id = ?", id).Take(&row).Error)
	return row.TenantID
}

func t26r4UserHome(t *testing.T, env *Env, id string) sql.NullInt64 {
	t.Helper()
	var row struct {
		TenantID sql.NullInt64 `gorm:"column:tenant_id"`
	}
	require.NoError(t, env.DB.Table("users").Select("tenant_id").
		Where("id = ?", id).Take(&row).Error)
	return row.TenantID
}

func t26r4MemberTenant(t *testing.T, env *Env, userID string) uint64 {
	t.Helper()
	var row struct {
		TenantID uint64 `gorm:"column:tenant_id"`
	}
	require.NoError(t, env.DB.Table("tenant_members").Select("tenant_id").
		Where("user_id = ?", userID).Take(&row).Error)
	return row.TenantID
}

// t26r4SeedFullChainPendingFixture 造 T15–T17 前置尚未满足的原始夹具：
// 10001/10022 模型、10022 KB/文档/资源、10022 账号与成员仍留在源空间。
func t26r4SeedFullChainPendingFixture(t *testing.T, te *t26TestEnv) {
	t.Helper()
	env := te.env
	t26SeedProtectedBasics(t, te)
	seedModel(t, env, modelSeed{ID: "src-model-01", TenantID: 10001, Name: "src-model-01", Type: "embedding"})
	seedModel(t, env, modelSeed{ID: "src-model-22", TenantID: 10022, Name: "src-model-22", Type: "embedding"})
	insertKnowledgeBase(t, env, "kb-src22", 10022, "src-model-22", "src-model-22")
	insertKnowledgePath(t, env, "k-src22", 10022, "kb-src22",
		"minio://"+t26MinioBucket+"/10022/kb/doc.txt", false)
	te.s3.put("10022/kb/doc.txt", "remote-10022")
	t26InsertResource(t, env, "r-src22", 10022, "minio",
		"minio://"+t26MinioBucket+"/10022/res/r.bin", "res", false)
	te.s3.put("10022/res/r.bin", "remote-10022-res")
	seedT17User(t, env, t17UserSeed{ID: "u-src22", Email: "u22@example.com", Home: 10022})
	seedT17Member(t, env, "u-src22", 10022, "viewer", "active", false)
	t26WriteFile(t, te.localBase, "10001/kb/a.txt", "local-a")
	te.s3.put("10001/kb/m.txt", "remote-10001")
}

func t26r4AssertNoProbeTempFiles(t *testing.T, base string) {
	t.Helper()
	entries, err := os.ReadDir(base)
	require.NoError(t, err)
	for _, entry := range entries {
		if len(entry.Name()) >= len(".single-tenant-write-probe-") &&
			entry.Name()[:len(".single-tenant-write-probe-")] == ".single-tenant-write-probe-" {
			t.Fatalf("写权限探测临时文件未清理：%s", entry.Name())
		}
	}
}

func TestT26NH1EntryOnlyDeleteTenantsReadOnlyBaseRejectsBeforeStepsTable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("需要非 root 用户验证 chmod 0500 写权限探测")
	}
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO audit_logs (tenant_id, action) VALUES (10024, 'test.keep')").Error)
	env.SnapshotPath = snapshotFixture(t)
	env.DryRun = false

	countsBefore := t26r4EntryCounts(t, env)
	keysBefore := te.s3.keys()
	localFile := filepath.Join(te.localBase, "10001", "kb", "a.txt")
	contentBefore, readErr := os.ReadFile(localFile)
	require.NoError(t, readErr)

	require.NoError(t, os.Chmod(te.localBase, 0o500))
	t.Cleanup(func() { _ = os.Chmod(te.localBase, 0o755) })

	err := DefaultRegistry().Run(context.Background(), env, RunOptions{Only: "delete-tenants"})
	require.Error(t, err, "真实入口 Only:delete-tenants 在只读 local base 下必须拒绝")
	require.True(t,
		t26ContainsAny(err.Error(), "写", "权限", "可写", "只读", "writable", "permission", "read-only"),
		"入口错误必须指向 local base 写权限/只读挂载；实际：%v", err)
	require.True(t, t26r4HasNextStepHint(err.Error()),
		"入口只读挂载报错必须给出下一步指引；实际：%v", err)

	require.False(t, env.StepsTableExists(), "入口探测失败不得创建 %s 表", StepsTable)
	require.False(t, env.DB.Migrator().HasTable(StepsTable), "入口探测失败不得创建步骤表")
	require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
		"入口探测失败不得写审计或任何业务行")
	contentAfter, readErr := os.ReadFile(localFile)
	require.NoError(t, readErr)
	require.Equal(t, string(contentBefore), string(contentAfter))
	require.Equal(t, keysBefore, te.s3.keys(), "入口探测失败不得删除/改动 MinIO 对象")
	require.EqualValues(t, 1, t26r4Count(t, env,
		"SELECT COUNT(*) FROM audit_logs WHERE action = ?", "test.keep"),
		"原有审计行应保留")
}

func TestT26NH1EntryFullChainBaseWritabilityProbe(t *testing.T) {
	t.Run("readonly-base-writes-nothing-not-even-steps-table", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("需要非 root 用户验证 chmod 0500 写权限探测")
		}
		te := newT26TestEnv(t, 10001, 10022)
		env := te.env
		t26r4SeedFullChainPendingFixture(t, te)
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false

		countsBefore := t26r4EntryCounts(t, env)
		keysBefore := te.s3.keys()
		localFile := filepath.Join(te.localBase, "10001", "kb", "a.txt")
		contentBefore, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)

		require.NoError(t, os.Chmod(te.localBase, 0o500))
		t.Cleanup(func() { _ = os.Chmod(te.localBase, 0o755) })

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{})
		require.Error(t, err, "全链入口在只读 local base 下必须在任何 DB 写之前拒绝")
		require.True(t,
			t26ContainsAny(err.Error(), "写", "权限", "可写", "只读", "writable", "permission", "read-only"),
			"入口错误必须指向写权限/只读挂载；实际：%v", err)
		require.True(t, t26r4HasNextStepHint(err.Error()),
			"只读挂载报错必须给出下一步指引；实际：%v", err)

		require.False(t, env.StepsTableExists(), "入口探测失败不得创建 %s 表", StepsTable)
		require.False(t, env.DB.Migrator().HasTable(StepsTable), "入口探测失败不得创建步骤表")
		require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
			"入口探测失败不得写 T15–T17 业务数据或审计行")
		require.Equal(t, uint64(10001), t26r4IDTenant(t, env, "models", "src-model-01"),
			"T15 模型不得被迁移")
		require.Equal(t, uint64(10022), t26r4IDTenant(t, env, "models", "src-model-22"),
			"T15 模型不得被迁移")
		require.Equal(t, uint64(10022), t26r4IDTenant(t, env, "knowledge_bases", "kb-src22"),
			"T16 KB 不得被重归属")
		require.Equal(t, uint64(10022), t26r4IDTenant(t, env, "knowledges", "k-src22"),
			"T16 文档不得被重归属")
		require.Equal(t, uint64(10022), t26r4IDTenant(t, env, "resources", "r-src22"),
			"T16 资源不得被重归属")
		require.Equal(t, int64(10022), t26r4UserHome(t, env, "u-src22").Int64,
			"T17 账号 home 不得被改动")
		require.Equal(t, uint64(10022), t26r4MemberTenant(t, env, "u-src22"),
			"T17 成员关系不得被改动")
		contentAfter, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)
		require.Equal(t, string(contentBefore), string(contentAfter))
		require.Equal(t, keysBefore, te.s3.keys(), "入口探测失败不得改动对象存储")
	})

	t.Run("writable-base-passes-entry-probe-and-starts-t15", func(t *testing.T) {
		te := newT26TestEnv(t, 10001, 10022)
		env := te.env
		t26r4SeedFullChainPendingFixture(t, te)
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false
		require.NoError(t, os.MkdirAll(te.localBase, 0o755))

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{})
		if err != nil {
			require.False(t,
				t26ContainsAny(err.Error(), "写权限探测", "根目录不可写", "只读挂载",
					"读写方式挂载", "read-only file system", "permission denied"),
				"local base 可写时入口探测不得误拦；实际：%v", err)
		}
		require.True(t, env.StepsTableExists(), "入口探测通过后应创建步骤表并进入步骤链")
		rec, loadErr := env.loadStep("migrate-models")
		require.NoError(t, loadErr)
		require.NotNil(t, rec, "base 可写时全链入口不得误拦，T15 必须开始并产生步骤行")
		require.Equal(t, StepStatusCompleted, rec.Status,
			"T15 应正常执行完成；步骤记录：%+v；全链 err：%v", rec, err)
		require.Equal(t, uint64(10024), t26r4IDTenant(t, env, "models", "src-model-01"),
			"T15 应实际执行并把 10001 模型迁到 10024")
		t26r4AssertNoProbeTempFiles(t, te.localBase)
	})
}
