package singletenant

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/logger"
)

// T16 用例 1：dry-run 零写，输出计划/排除项/存储描述。
func TestT16DryRunZeroWrite(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	env.DryRun = true

	result, err := RunMigrate10022(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Counts["source_kbs"])
	require.EqualValues(t, 1, result.Counts["planned_agents"])
	require.EqualValues(t, 1, result.Counts["skipped_builtin"])
	require.EqualValues(t, 1, result.Counts["excluded_attachments"])
	require.GreaterOrEqual(t, result.Counts["planned_objects"], int64(3))

	for id, want := range map[string]uint64{"kb1": 10022, "k1": 10022, "r1": 10022} {
		require.Equal(t, want, readTenantOf(t, env, tenantTableOf(id), id))
	}
	_, statErr := os.Stat(filepath.Join(baseDir, "10024"))
	require.True(t, os.IsNotExist(statErr), "dry-run 不得复制对象")
	require.False(t, env.StepsTableExists())

	notes := strings.Join(result.Notes, "\n")
	require.Contains(t, notes, "[storage] 目标：local")
	require.Contains(t, notes, "[files] 待复制对象")
	require.Contains(t, notes, "留在 10022")
}

func tenantTableOf(id string) string {
	switch id {
	case "kb1", "kbT":
		return "knowledge_bases"
	case "k1", "kDel":
		return "knowledges"
	default:
		return "resources"
	}
}

// T16 用例 2/3/7/11：apply 归属、文件复制与路径改写、agent_shares、logger 恢复。
func TestT16Apply(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	beforeLog := logger.Output()

	result, err := runT16Apply(t, env)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Counts["kb_migrated"])
	require.EqualValues(t, 3, result.Counts["objects_copied"])
	require.EqualValues(t, 3, result.Counts["objects_verified"])
	require.Equal(t, beforeLog, logger.Output(), "apply 后必须恢复 logger writer")

	require.Equal(t, uint64(10024), readTenantOf(t, env, "knowledge_bases", "kb1"))
	var backendID, vectorID *string
	require.NoError(t, env.DB.Table("knowledge_bases").
		Select("storage_backend_id, vector_store_id").Where("id = 'kb1'").
		Row().Scan(&backendID, &vectorID))
	require.Nil(t, backendID, "env 默认后端必须写 NULL")
	require.Nil(t, vectorID)

	var filePath string
	require.NoError(t, env.DB.Table("knowledges").Select("file_path").
		Where("id = 'k1'").Scan(&filePath).Error)
	require.True(t, strings.HasPrefix(filePath, "local://10024/k1/"), filePath)
	require.Equal(t, "hello-doc", readLocalFile(t, baseDir, strings.TrimPrefix(filePath, "local://")))

	var chunkContent string
	require.NoError(t, env.DB.Table("chunks").Select("content").Where("id = 'c1'").Scan(&chunkContent).Error)
	require.Contains(t, chunkContent, "local://10024/k1/")
	require.NotContains(t, chunkContent, "local://10022/")
	require.Equal(t, uint64(10024), readTenantWhere(t, env, "chunk_images",
		"chunk_id = ? AND image_index = ?", "c1", 1))
	require.Equal(t, uint64(10024), readTenantOf(t, env, "chunk_revisions", "cr1"))
	require.Equal(t, uint64(10024), readTenantOf(t, env, "knowledge_tags", "tag1"))
	require.Equal(t, uint64(10024), readTenantOf(t, env, "wiki_pages", "w1"))
	require.Equal(t, uint64(10024), readTenantOf(t, env, "wiki_page_revisions", "wr1"))

	var resPath, resHash string
	require.NoError(t, env.DB.Table("resources").Select("physical_path, location_hash").
		Where("id = 'r1'").Row().Scan(&resPath, &resHash))
	require.True(t, strings.HasPrefix(resPath, "local://10024/resources/"), resPath)
	require.Equal(t, sha256Hex(resPath), resHash)
	require.Equal(t, "RESOURCE", readLocalFile(t, baseDir, strings.TrimPrefix(resPath, "local://")))
	require.Equal(t, uint64(10024), readTenantOf(t, env, "resource_bindings", "rb1"))

	// 会话附件不迁；会话/消息留在 10022。
	require.Equal(t, uint64(10022), readTenantOf(t, env, "resources", "rAttach"))
	require.Equal(t, uint64(10022), readTenantOf(t, env, "resource_bindings", "rbA"))
	require.Equal(t, uint64(10022), readTenantOf(t, env, "sessions", "s1"))

	require.Equal(t, uint64(10024), readTenantOf(t, env, "custom_agents", "ag1"))
	require.Equal(t, uint64(10022), readTenantOf(t, env, "custom_agents", "agBuiltin"))
	var shareSource uint64
	require.NoError(t, env.DB.Table("agent_shares").Select("source_tenant_id").
		Where("id = 'sh1'").Scan(&shareSource).Error)
	require.Equal(t, uint64(10024), shareSource)
	var agentConfig string
	require.NoError(t, env.DB.Table("custom_agents").Select("config").
		Where("id = 'ag1'").Scan(&agentConfig).Error)
	require.Contains(t, agentConfig, "local://10024/")

	// 旧对象保留。
	require.Equal(t, "hello-doc", readLocalFile(t, baseDir, "10022/kb1/doc.txt"))
	require.Equal(t, "PNG-DATA", readLocalFile(t, baseDir, "10022/kb1/img.png"))
	require.Equal(t, "RESOURCE", readLocalFile(t, baseDir, "10022/res/file.bin"))
}

// T16 用例 4：软删 knowledge/resource 不复制、不计残留，按 H2 应留在源空间。
func TestT16SoftDeletedRows(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)

	env.DryRun = true
	dry, err := RunMigrate10022(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, dry.Counts["source_resources"], "软删资源不计入可迁移")
	env.DryRun = false

	_, err = runT16Apply(t, env)
	require.NoError(t, err)
	assert.Equal(t, uint64(10022), readTenantOf(t, env, "knowledges", "kDel"),
		"软删 knowledge 按 H2 应留在 10022（不迁）")
	assert.Equal(t, uint64(10022), readTenantOf(t, env, "resources", "rDel"),
		"软删 resource 按 H2 应留在 10022（不迁）")
}

// T16 用例 3/6：重跑 0 复制、0 迁移。
func TestT16Idempotent(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	_, err := runT16Apply(t, env)
	require.NoError(t, err)

	second, err := runT16Apply(t, env)
	require.NoError(t, err)
	require.EqualValues(t, 0, second.Counts["kb_migrated"])
	require.EqualValues(t, 0, second.Counts["objects_copied"])
}

// T16 用例 6：vector_store 同名/同配置映射、10022 自有改归属、10000 不动、歧义 FAIL。
func TestT16VectorStoreRemap(t *testing.T) {
	env, _ := newT16Env(t)
	insertVectorStore(t, env, "vsT", 10024, "same", "qdrant", `{"host":"h"}`)
	insertVectorStore(t, env, "vsSrc", 10022, "src-only", "qdrant", `{"host":"s"}`)
	insertVectorStore(t, env, "vsPlatform", 10000, "platform", "qdrant", `{"host":"p"}`)
	insertVectorStore(t, env, "vsOther", 10001, "other", "qdrant", `{"host":"o"}`)

	id, _, move, err := remapVectorStore(env, kbRow{ID: "kb1", VectorStore: strPtr("")})
	require.NoError(t, err)
	require.Empty(t, id)
	require.False(t, move)

	id, _, move, err = remapVectorStore(env, kbRow{ID: "kb1", VectorStore: strPtr("vsT")})
	require.NoError(t, err)
	require.Equal(t, "vsT", id)
	require.False(t, move)

	id, _, move, err = remapVectorStore(env, kbRow{ID: "kb1", VectorStore: strPtr("vsSrc")})
	require.NoError(t, err)
	require.Equal(t, "vsSrc", id)
	require.True(t, move, "10022 自有实例应改归属")

	id, _, move, err = remapVectorStore(env, kbRow{ID: "kb1", VectorStore: strPtr("vsPlatform")})
	require.NoError(t, err)
	require.Equal(t, "vsPlatform", id)
	require.False(t, move, "10000 平台实例不动")

	_, _, _, err = remapVectorStore(env, kbRow{ID: "kb1", VectorStore: strPtr("vsOther")})
	require.Error(t, err, "非 10022/10000 且无匹配实例必须拒绝")
}

func insertVectorStore(t *testing.T, env *Env, id string, tenantID uint64, name, engine, config string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO vector_stores (id, name, engine_type, connection_config, tenant_id) "+
			"VALUES (?, ?, ?, ?, ?)", id, name, engine, config, tenantID).Error)
}

func strPtr(value string) *string { return &value }

// T16 用例 9：--confirm-storage 缺失/不符/源目标主机不一致均拒绝，错误不回显主机。
func TestT16ConfirmStorage(t *testing.T) {
	env, _ := newT16Env(t)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO storage_backends (id, tenant_id, name, provider, config, source, status) "+
			"VALUES ('sbSrc', 10022, 'src', 'minio', ?, 'user', 'active')",
		`{"mode":"remote","endpoint":"10.9.8.7:9000","bucket_name":"b"}`).Error)
	mover, err := newStorageFileMover(env)
	require.NoError(t, err)
	require.Equal(t, "local", mover.TargetHost())
	require.Contains(t, mover.DescribeTarget(), "local")

	env.ConfirmStorage = ""
	err = confirmStorageTarget(env, mover)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--confirm-storage")

	env.ConfirmStorage = "wrong-host"
	err = confirmStorageTarget(env, mover)
	require.Error(t, err)
	require.Contains(t, err.Error(), "存储确认不一致")

	env.ConfirmStorage = "local"
	err = confirmStorageTarget(env, mover)
	require.Error(t, err, "源存储主机与目标不一致必须拒绝")
	require.Contains(t, err.Error(), "源存储与目标存储主机不一致")
	require.NotContains(t, err.Error(), "10.9.8.7", "错误不得回显具体主机")
}

// T16 用例 10：路径扫描覆盖正文/资源/wiki/配置；干净数据 Retained=0，非源行残留>0。
func TestT16PathScanner(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)

	report, err := CountTenantPrefixReferences(context.Background(), env, 10022, []uint64{10001, 10022})
	require.NoError(t, err)
	require.Positive(t, report.Total)
	require.Zero(t, report.Retained, "源空间自身行不算 Retained")
	require.Contains(t, strings.Join(report.Scanned, ","), "chunks.content")
	require.Contains(t, strings.Join(report.Scanned, ","), "chunk_revisions.content")

	insertKnowledgeBase(t, env, "kbBad", 10024, "m1", "m1")
	require.NoError(t, env.DB.Exec(
		`UPDATE knowledge_bases SET wiki_config = ? WHERE id = 'kbBad'`,
		`{"icon":"local://10022/kb1/img.png"}`).Error)
	report, err = CountTenantPrefixReferences(context.Background(), env, 10022, []uint64{10001, 10022})
	require.NoError(t, err)
	require.Positive(t, report.Retained, "非源空间行残留必须计入 Retained")
}

// T16 用例 12/14：复制失败错误不回显完整路径，logger 仍恢复。
func TestT16CopyErrorRedaction(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, os.Remove(filepath.Join(baseDir, "10022/kb1/doc.txt")))
	beforeLog := logger.Output()

	_, err := runT16Apply(t, env)
	require.Error(t, err)
	require.NotContains(t, err.Error(), baseDir, "错误不得回显完整本地路径")
	require.NotContains(t, err.Error(), "10022/kb1", "错误不得回显源路径")
	require.Equal(t, beforeLog, logger.Output(), "复制失败也必须恢复 logger")
}
