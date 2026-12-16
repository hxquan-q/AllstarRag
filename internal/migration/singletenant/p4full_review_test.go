package singletenant

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func runT16RegistryRerun(t *testing.T, env *Env) error {
	t.Helper()
	env.ConfirmStorage = "local"
	env.DryRun = false
	registry := &Registry{Steps: []*Step{{
		Name: "migrate-10022", Title: "重归属", Implemented: true, Run: RunMigrate10022,
	}}}
	return registry.Run(context.Background(), env, RunOptions{Only: "migrate-10022", Rerun: true})
}

// H1：软删 chunk/tag/wiki 不迁、不计数，软删 knowledge 名下 chunk 不成为 10024 孤儿。
func TestP4H1SoftDeletedKBChildren(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	insertSoftChunk(t, env, "cDel", "kDel")
	require.NoError(t, env.DB.Exec(
		"INSERT INTO knowledge_tags (id, tenant_id, knowledge_base_id, name, deleted_at) "+
			"VALUES ('tagDel', 10022, 'kb1', 'x', CURRENT_TIMESTAMP)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO wiki_pages (id, tenant_id, knowledge_base_id, slug, title, content, summary, deleted_at) "+
			"VALUES ('wDel', 10022, 'kb1', 's', 'T', 'x', '', CURRENT_TIMESTAMP)").Error)

	env.DryRun = true
	dry, err := RunMigrate10022(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, dry.Counts["source_chunks"], "软删 chunk 不计入源行")
	require.EqualValues(t, 1, dry.Counts["source_knowledge_tags"])
	require.EqualValues(t, 1, dry.Counts["source_wiki_pages"])
	env.DryRun = false

	_, err = runT16Apply(t, env)
	require.NoError(t, err)
	for _, item := range []struct{ table, id string }{
		{"chunks", "cDel"}, {"knowledge_tags", "tagDel"}, {"wiki_pages", "wDel"},
	} {
		require.Equal(t, uint64(10022), readTenantOf(t, env, item.table, item.id),
			"%s 软删行应留在 10022", item.table)
	}
	var orphan int64
	require.NoError(t, env.DB.Table("chunks").
		Where("tenant_id = 10024 AND knowledge_id = 'kDel'").Count(&orphan).Error)
	require.Zero(t, orphan, "软删 knowledge 名下 chunk 不得成为 10024 孤儿")
}

func insertSoftChunk(t *testing.T, env *Env, id, knowledgeID string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO chunks (id, tenant_id, knowledge_base_id, knowledge_id, content, "+
			"chunk_index, start_at, end_at, deleted_at) VALUES (?, 10022, 'kb1', ?, 'x', 0, 0, 1, CURRENT_TIMESTAMP)",
		id, knowledgeID).Error)
}

// H5：同时挂 knowledge+message binding 的 resource 随 KB 迁移；仅 message 的排除。
func TestP4H5SharedAttachmentResources(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	writeLocalFile(t, baseDir, "10022/res/dual.bin", "DUAL")
	insertResource(t, env, "rDual", 10022, "local://10022/res/dual.bin", "DUAL", false)
	insertResourceBinding(t, env, "rbDualK", "rDual", 10022, "knowledge", "k1")
	insertResourceBinding(t, env, "rbDualM", "rDual", 10022, "message", "msg1")
	writeLocalFile(t, baseDir, "10022/res/message-only.bin", "MSGONLY")
	insertResource(t, env, "rMsgOnly", 10022, "local://10022/res/message-only.bin", "MSGONLY", false)
	insertResourceBinding(t, env, "rbMsgOnly", "rMsgOnly", 10022, "message", "msg1")

	_, err := runT16Apply(t, env)
	require.NoError(t, err)
	require.Equal(t, uint64(10024), readTenantOf(t, env, "resources", "rDual"),
		"同时挂 knowledge binding 的共享附件必须随 KB 迁移")
	require.Equal(t, uint64(10024), readTenantOf(t, env, "resource_bindings", "rbDualK"))
	require.Equal(t, uint64(10022), readTenantOf(t, env, "resources", "rMsgOnly"))
	require.Equal(t, uint64(10022), readTenantOf(t, env, "resource_bindings", "rbMsgOnly"))
}

// H3：提交后失败重跑保留 metadata 身份，bootstrap 不把迁入 HR agent 绑进全员组。
func TestP4H3MetadataSurvivesRerun(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))

	rec, err := env.loadStep("migrate-10022")
	require.NoError(t, err)
	require.Contains(t, rec.Metadata, `"kb_id_kb1":1`)
	require.Contains(t, rec.Metadata, `"agent_id_ag1":1`)

	require.NoError(t, runT16RegistryRerun(t, env))
	rec, err = env.loadStep("migrate-10022")
	require.NoError(t, err)
	require.Contains(t, rec.Metadata, `"kb_id_kb1":1`, "重跑不得丢 KB 身份")
	require.Contains(t, rec.Metadata, `"agent_id_ag1":1`, "重跑不得丢 agent 身份")

	_, err = RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)
	var agentBindings int64
	require.NoError(t, env.DB.Table("permission_group_agents").Count(&agentBindings).Error)
	require.Zero(t, agentBindings, "迁入 agent 默认不进全员组")
	var kbBindings int64
	require.NoError(t, env.DB.Table("permission_group_knowledge_bases").Count(&kbBindings).Error)
	require.EqualValues(t, 2, kbBindings, "baseline kbT + 迁入 kb1")
}

// Q4/M6：baseline 只采一次；重跑 bootstrap 不把后建私有 KB 公开；baseline 缺失 apply FAIL。
func TestP4Q4BaselineOnce(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))
	_, err := RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)

	baselineBefore, ok, err := loadStepMetadata(env, t16BaselineStep)
	require.NoError(t, err)
	require.True(t, ok)
	insertKnowledgeBase(t, env, "kbNew", 10024, "m1", "m1")
	_, err = RunBootstrapGroups(context.Background(), env)
	require.NoError(t, err)

	var newBindings int64
	require.NoError(t, env.DB.Table("permission_group_knowledge_bases").
		Where("kb_id = 'kbNew'").Count(&newBindings).Error)
	require.Zero(t, newBindings, "baseline 之外的新建 KB 不得被重跑自动绑入")
	baselineAfter, ok, err := loadStepMetadata(env, t16BaselineStep)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, baselineBefore, baselineAfter, "baseline 重跑不重取")

	fresh, freshBase := newT16Env(t)
	seedT16Fixture(t, fresh, freshBase)
	_, err = RunBootstrapGroups(context.Background(), fresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "baseline 缺失")
}

// H4：T17 verify 负例——只有旧空间 active / 双 active FAIL；跳过账号 PASS。
func TestP4H4T17VerifyNegatives(t *testing.T) {
	env := newT17Env(t)
	require.NoError(t, env.ensureStepsTable())
	require.NoError(t, env.markRunning("merge-users"))
	require.NoError(t, env.markCompleted("merge-users", "{}"))
	seedT17User(t, env, t17UserSeed{ID: "old-only", Email: "old@example.com", Home: 10022})
	seedT17Member(t, env, "old-only", 10022, "viewer", "active", false)
	seedT17User(t, env, t17UserSeed{ID: "dual", Email: "dual@example.com", Home: 10022})
	seedT17Member(t, env, "dual", 10022, "viewer", "active", false)
	seedT17Member(t, env, "dual", 10024, "viewer", "active", false)

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT17Migration(env, report))
	require.Positive(t, report.failures())
	var residual, multi bool
	for _, item := range report.items {
		if item.name == "T17 旧空间 active 成员" && item.status == checkFail {
			residual = true
		}
		if item.name == "T17 一人一空间" && item.status == checkFail {
			multi = true
		}
	}
	require.True(t, residual, "只有旧空间 active 应 FAIL")
	require.True(t, multi, "双 active 应 FAIL")

	skipped := newT17Env(t)
	require.NoError(t, skipped.ensureStepsTable())
	require.NoError(t, skipped.markRunning("merge-users"))
	require.NoError(t, skipped.markCompleted("merge-users", "{}"))
	seedT17User(t, skipped, t17UserSeed{ID: "u-susp", Email: "susp@example.com", Home: 10001})
	seedT17Member(t, skipped, "u-susp", 10001, "viewer", "active", false)
	seedT17Member(t, skipped, "u-susp", 10024, "viewer", "suspended", false)
	skippedReport := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT17Migration(skipped, skippedReport))
	require.Zero(t, skippedReport.failures(), "10024 suspended 跳过账号不应让 verify FAIL")
}

// M2：模型引用面覆盖 asr/auto_tag/profile、tenants retrieval/memory/web_search、follow_ups。
func TestP4M2ModelReferenceCoverage(t *testing.T) {
	keys := map[string]bool{}
	for _, ref := range modelReferences {
		keys[ref.countKey()] = true
	}
	for _, want := range []string{
		"knowledge_bases_asr_config_model_id",
		"knowledge_bases_auto_tag_config_model_id",
		"knowledge_bases_profile_config_model_id",
		"tenants_retrieval_config_rerank_model_id",
		"tenants_memory_config_extract_model_id",
		"tenants_memory_config_embedding_model_id",
		"tenants_web_search_config_embedding_model_id",
		"tenants_web_search_config_rerank_model_id",
		"custom_agents_config_question_suggestions.follow_ups.model_id",
	} {
		require.True(t, keys[want], "缺少模型引用面 %s", want)
	}
}

// M3：快照身份/空文件声明/全量 SHA256 覆盖。
func TestP4M3SnapshotIdentityAndCoverage(t *testing.T) {
	db, mock := newPostgresSQLMock(t)
	env := &Env{DB: db, Dialect: DialectPostgres, StrictSnapshot: true}
	createdAt := "2026-01-01T00:00:00Z"
	expectIdentity := func() {
		mock.ExpectQuery(`SELECT current_database\(\)`).
			WillReturnRows(sqlmock.NewRows([]string{"current_database"}).AddRow("weknora"))
		mock.ExpectQuery(`(?i)SELECT\s+.*system_identifier.*FROM\s+pg_control_system`).
			WillReturnRows(sqlmock.NewRows([]string{"system_identifier"}).
				AddRow("7341234567890123456"))
	}
	statusOf := func(report *preflightReport, name string) string {
		for _, item := range report.items {
			if item.name == name {
				return item.status
			}
		}
		return ""
	}

	expectIdentity()
	report := &preflightReport{}
	checkSnapshotIdentity(report, env, &SnapshotManifest{CreatedAt: createdAt})
	require.Equal(t, checkFail, statusOf(report, "快照库身份"), "缺 db_name/sysid 必须 FAIL")

	expectIdentity()
	report = &preflightReport{}
	checkSnapshotIdentity(report, env, &SnapshotManifest{
		CreatedAt: createdAt, DBName: "other", SystemID: "7341234567890123456",
	})
	require.Equal(t, checkFail, statusOf(report, "快照库身份"), "库身份不符必须 FAIL")

	expectIdentity()
	report = &preflightReport{}
	checkSnapshotIdentity(report, env, &SnapshotManifest{
		CreatedAt: createdAt, DBName: "weknora", SystemID: "7341234567890123456",
	})
	require.Equal(t, checkPass, statusOf(report, "快照库身份"))

	dir := t.TempDir()
	empty := t.TempDir()
	declared := &preflightReport{}
	checkDir(declared, "文件目录", empty, false, true)
	require.Equal(t, checkPass, declared.items[0].status)
	undeclared := &preflightReport{}
	checkDir(undeclared, "文件目录", empty, false, false)
	require.Equal(t, checkFail, undeclared.items[0].status)

	writeTestFile(t, dir, "a.txt", "a")
	writeTestFile(t, dir, "b.txt", "b")
	entries := []sha256Entry{{hash: "x", name: "a.txt"}}
	coverage := &preflightReport{}
	checkSnapshotCoverage(coverage, dir, filepath.Join(dir, "SHA256SUMS"), entries)
	require.Equal(t, checkFail, coverage.items[0].status, "目录内未列入清单的文件必须 FAIL")
	entries = append(entries, sha256Entry{hash: "y", name: "b.txt"})
	coverage = &preflightReport{}
	checkSnapshotCoverage(coverage, dir, filepath.Join(dir, "SHA256SUMS"), entries)
	require.Equal(t, checkPass, coverage.items[0].status)
}

// M4：数值/时间/ID 列不参与路径扫描。
func TestP4M4NumericColumnsNotScanned(t *testing.T) {
	for _, column := range []columnInfo{
		{Name: "file_size", Typ: "bigint"},
		{Name: "message_count", Typ: "integer"},
		{Name: "created_at", Typ: "timestamp with time zone"},
		{Name: "resource_id", Typ: "character varying"},
	} {
		require.True(t, nonPathColumn(column), "%s 不应被当路径列", column.Name)
	}
	for _, column := range []columnInfo{
		{Name: "file_path", Typ: "text"},
		{Name: "avatar_url", Typ: "character varying"},
	} {
		require.False(t, nonPathColumn(column), "%s 应参与路径扫描", column.Name)
	}
}

// Q1：lhg 单条软删 10024 行恢复 owner（例外），普通软删账号不复活。
func TestP4Q1LhgRestoreException(t *testing.T) {
	env := newT17Env(t)
	seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10001})
	rowID := seedT17Member(t, env, "lhg-id", 10024, "viewer", "active", true)
	env.LhgUser = "lhg@example.com"
	result, err := RunTransferOwner(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Counts["lhg_created"])
	var restored int64
	require.NoError(t, env.DB.Raw(
		"SELECT id FROM tenant_members WHERE user_id = 'lhg-id' AND tenant_id = 10024").Scan(&restored).Error)
	require.Equal(t, rowID, restored, "lhg 按行 id 恢复")
}
