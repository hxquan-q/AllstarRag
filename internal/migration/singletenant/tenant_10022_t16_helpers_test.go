package singletenant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// newT16Env 构造 T16 测试环境：真实 SQLite 迁移链 + 临时本地存储目录。
func newT16Env(t *testing.T) (*Env, string) {
	t.Helper()
	baseDir := t.TempDir()
	t.Setenv("STORAGE_TYPE", "local")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", baseDir)
	t.Setenv("LOCAL_STORAGE_PATH_PREFIX", "")
	t.Setenv("APP_EXTERNAL_URL", "")
	env := newTestEnv(t, newMigratedSQLite(t), false)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	return env, baseDir
}

func writeLocalFile(t *testing.T, baseDir, rel, content string) {
	t.Helper()
	path := filepath.Join(baseDir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func readLocalFile(t *testing.T, baseDir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(baseDir, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(data)
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// seedT16Fixture 造出 1 KB、文档/切片/图片/修订/tag/wiki、资源与绑定、
// 2 个 agent（1 内置 1 自定义）、agent_share、会话与消息。
func seedT16Fixture(t *testing.T, env *Env, baseDir string) {
	t.Helper()
	writeLocalFile(t, baseDir, "10022/kb1/doc.txt", "hello-doc")
	writeLocalFile(t, baseDir, "10022/kb1/img.png", "PNG-DATA")
	writeLocalFile(t, baseDir, "10022/res/file.bin", "RESOURCE")

	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10024, Name: "embed", Type: "embedding"})
	insertKnowledgeBase(t, env, "kbT", 10024, "m1", "m1")
	insertKnowledgeBase(t, env, "kb1", 10022, "m1", "m1")
	require.NoError(t, env.DB.Exec(
		`UPDATE knowledge_bases SET wiki_config = ? WHERE id = 'kb1'`,
		`{"synthesis_model_id":"m1","icon":"local://10022/kb1/img.png"}`).Error)

	insertKnowledgePath(t, env, "k1", 10022, "kb1", "local://10022/kb1/doc.txt", false)
	insertKnowledgePath(t, env, "kDel", 10022, "kb1", "local://10022/kb1/deleted.txt", true)

	require.NoError(t, env.DB.Exec(
		"INSERT INTO chunks (id, tenant_id, knowledge_base_id, knowledge_id, content, "+
			"chunk_index, start_at, end_at, image_info) VALUES (?, ?, ?, ?, ?, 0, 0, 1, ?)",
		"c1", 10022, "kb1", "k1",
		"body ![img](local://10022/kb1/img.png)", `{"image":"local://10022/kb1/img.png"}`).Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO chunk_images (chunk_id, image_index, tenant_id, knowledge_base_id, knowledge_id, "+
			"chunk_type, image_key, url, original_url) VALUES ('c1', 1, 10022, 'kb1', 'k1', 'image', ?, ?, ?)",
		"local://10022/kb1/img.png", "local://10022/kb1/img.png",
		"local://10022/kb1/img.png").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO chunk_revisions (id, tenant_id, knowledge_base_id, knowledge_id, chunk_id, "+
			"revision, content) VALUES ('cr1', 10022, 'kb1', 'k1', 'c1', 1, ?)",
		"rev ![img](local://10022/kb1/img.png)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO knowledge_tags (id, tenant_id, knowledge_base_id, name) VALUES ('tag1', 10022, 'kb1', 't')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO wiki_pages (id, tenant_id, knowledge_base_id, slug, title, content, summary) "+
			"VALUES ('w1', 10022, 'kb1', 's', 'T', ?, '')",
		"wiki ![img](local://10022/kb1/img.png)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO wiki_page_revisions (id, tenant_id, knowledge_base_id, page_id, slug, version, content) "+
			"VALUES ('wr1', 10022, 'kb1', 'w1', 's', 1, ?)",
		"rev ![img](local://10022/kb1/img.png)").Error)

	insertResource(t, env, "r1", 10022, "local://10022/res/file.bin", "RESOURCE", false)
	insertResourceBinding(t, env, "rb1", "r1", 10022, "knowledge", "k1")
	insertResource(t, env, "rAttach", 10022, "local://10022/res/att.bin", "ATTACH", false)
	insertResourceBinding(t, env, "rbA", "rAttach", 10022, "message", "msg1")
	insertResource(t, env, "rDel", 10022, "local://10022/res/del.bin", "DELETED", true)

	require.NoError(t, env.DB.Exec(
		"INSERT INTO organizations (id, name, owner_id, owner_tenant_id) VALUES ('org1', 'org', 'u1', 10022)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO custom_agents (id, name, is_builtin, tenant_id, config) VALUES "+
			"('ag1', 'custom', 0, 10022, ?), ('agBuiltin', 'builtin', 1, 10022, '{}')",
		`{"model_id":"m1","knowledge_bases":["kb1"],"avatar":"local://10022/kb1/img.png"}`).Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO agent_shares (id, agent_id, organization_id, shared_by_user_id, source_tenant_id, permission) "+
			"VALUES ('sh1', 'ag1', 'org1', 'u1', 10022, 'viewer')").Error)

	require.NoError(t, env.DB.Exec(
		"INSERT INTO sessions (id, tenant_id) VALUES ('s1', 10022)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO messages (id, request_id, session_id, role, content) "+
			"VALUES ('msg1', 'req1', 's1', 'user', 'see local://10022/kb1/doc.txt')").Error)
}

func insertKnowledgePath(t *testing.T, env *Env, id string, tenantID uint64, kbID, filePath string, deleted bool) {
	t.Helper()
	var deletedAt any
	if deleted {
		deletedAt = "2026-01-01 00:00:00"
	}
	require.NoError(t, env.DB.Exec(
		"INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, source, file_path, deleted_at) "+
			"VALUES (?, ?, ?, 'document', ?, 'manual', ?, ?)",
		id, tenantID, kbID, "title-"+id, filePath, deletedAt).Error)
}

func insertResource(t *testing.T, env *Env, id string, tenantID uint64, path, content string, deleted bool) {
	t.Helper()
	var deletedAt any
	if deleted {
		deletedAt = "2026-01-01 00:00:00"
	}
	require.NoError(t, env.DB.Exec(
		"INSERT INTO resources (id, handle, tenant_id, provider, physical_path, location_hash, "+
			"original_name, size, lifecycle, state, deleted_at) "+
			"VALUES (?, ?, ?, 'local', ?, ?, ?, ?, 'persistent', 'active', ?)",
		id, "h-"+id, tenantID, path, sha256Hex(path), id, len(content), deletedAt).Error)
}

func insertResourceBinding(t *testing.T, env *Env, id, resourceID string, tenantID uint64, ownerType, ownerID string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO resource_bindings (id, resource_id, tenant_id, owner_type, owner_id, relation) "+
			"VALUES (?, ?, ?, ?, ?, 'attachment')",
		id, resourceID, tenantID, ownerType, ownerID).Error)
}

func runT16Apply(t *testing.T, env *Env) (StepResult, error) {
	t.Helper()
	if env.ConfirmStorage == "" {
		env.ConfirmStorage = "local"
	}
	return RunMigrate10022(context.Background(), env)
}

// runT16ApplyViaRegistry 通过步骤 runner 执行 apply，写入 completed metadata，
// 供 bootstrap/verify 用例读取对账。
func runT16ApplyViaRegistry(t *testing.T, env *Env) error {
	t.Helper()
	env.ConfirmStorage = "local"
	env.DryRun = false
	registry := &Registry{Steps: []*Step{{
		Name:        "migrate-10022",
		Title:       "10022 重归属",
		Implemented: true,
		Run:         RunMigrate10022,
	}}}
	return registry.Run(context.Background(), env, RunOptions{Only: "migrate-10022"})
}

func readTenantOf(t *testing.T, env *Env, table, id string) uint64 {
	t.Helper()
	return readTenantWhere(t, env, table, "id = ?", id)
}

func readTenantWhere(t *testing.T, env *Env, table, where string, args ...any) uint64 {
	t.Helper()
	var tenantID uint64
	require.NoError(t, env.DB.Table(table).Select("tenant_id").Where(where, args...).Scan(&tenantID).Error)
	return tenantID
}
