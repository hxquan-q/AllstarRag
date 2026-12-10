package singletenant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// sha256Line 生成一行 sha256sum 格式（<hash>  <name>）。
func sha256Line(t *testing.T, path, name string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) + "  " + name
}

// snapshotFixture 构造一个 db/ 子目录布局的合法快照目录。
func snapshotFixture(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	writeTestFile(t, dir, filepath.Join("db", "weknora.dump"), "PGDMP\x00\x00\x00\x01dump-body")
	writeTestFile(t, dir, "globals.sql", "CREATE ROLE app;\n")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "files"), 0o755))
	sums := sha256Line(t, filepath.Join(dir, "db", "weknora.dump"), "db/weknora.dump") + "\n" +
		sha256Line(t, filepath.Join(dir, "globals.sql"), "globals.sql") + "\n"
	writeTestFile(t, dir, "SHA256SUMS", sums)
	return dir
}

func runSnapshotCheckForTest(t *testing.T, env *Env) (string, []string, error) {
	t.Helper()
	buf := &bytes.Buffer{}
	env.Out = buf
	result, err := RunSnapshotCheck(context.Background(), env)
	return buf.String(), result.Notes, err
}

// AC-4/F4/F5：自动识别 db/ 子目录；空 files 目录只 WARN；SHA256 流式重算通过。
func TestSnapshotCheckValidWithDBSubdirAndEmptyFiles(t *testing.T) {
	dir := snapshotFixture(t)
	t.Setenv("RETRIEVE_DRIVER", "postgres")

	out, notes, err := runSnapshotCheckForTest(t, &Env{SnapshotPath: dir})
	require.NoError(t, err)
	require.Contains(t, out, "[PASS] SHA256 重算：重算 2 个文件全部匹配")
	require.Contains(t, out, "[PASS] SHA256 覆盖：DB dump 与 globals 均在清单内")
	require.Contains(t, out, "[WARN] 文件目录")
	require.Contains(t, out, "[PASS] DB dump 格式")
	require.Contains(t, notes, "snapshot-check 通过")
}

// AC-4/F5：篡改 dump 后 SHA256 重算必须失败。
func TestSnapshotCheckTamperedDumpFails(t *testing.T) {
	dir := snapshotFixture(t)
	damaged := filepath.Join(dir, "db", "weknora.dump")
	require.NoError(t, os.WriteFile(damaged, []byte("PGDMP\x00\x00\x00\x01tampered"), 0o600))
	t.Setenv("RETRIEVE_DRIVER", "postgres")

	out, _, err := runSnapshotCheckForTest(t, &Env{SnapshotPath: dir})
	require.Error(t, err)
	require.Contains(t, err.Error(), "快照不可用于迁移")
	require.Contains(t, out, "匹配 1，缺失 0，哈希不符 1")
}

// AC-4/F5：DB dump 或 globals 未出现在清单内必须失败。
func TestSnapshotCheckDumpMissingFromManifest(t *testing.T) {
	for name, excluded := range map[string]string{
		"dump":    "weknora.dump",
		"globals": "globals.sql",
	} {
		t.Run(name, func(t *testing.T) {
			dir := snapshotFixture(t)
			dumpPath := filepath.Join(dir, "db", "weknora.dump")
			globalsPath := filepath.Join(dir, "globals.sql")
			var sums string
			if excluded != "weknora.dump" {
				sums += sha256Line(t, dumpPath, "db/weknora.dump") + "\n"
			}
			if excluded != "globals.sql" {
				sums += sha256Line(t, globalsPath, "globals.sql") + "\n"
			}
			writeTestFile(t, dir, "SHA256SUMS", sums)
			t.Setenv("RETRIEVE_DRIVER", "postgres")

			out, _, err := runSnapshotCheckForTest(t, &Env{SnapshotPath: dir})
			require.Error(t, err)
			require.Contains(t, out, "[FAIL] SHA256 覆盖：清单缺少："+excluded)
		})
	}
}

// AC-4/F5：qdrant 驱动必须提供离线 vector.directory；存在时只校验文件，不连线上。
func TestSnapshotCheckQdrantRequiresVectorDirectory(t *testing.T) {
	dir := snapshotFixture(t)
	manifestPath := filepath.Join(dir, "manifest.json")
	writeManifest := func(vector *SnapshotVector) {
		raw, err := json.Marshal(SnapshotManifest{
			CreatedAt:      "2026-12-10T00:00:00Z",
			DBDump:         "db/weknora.dump",
			Globals:        "globals.sql",
			FilesDir:       "files",
			SHA256Manifest: "SHA256SUMS",
			Vector:         vector,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(manifestPath, raw, 0o600))
	}
	t.Setenv("RETRIEVE_DRIVER", "qdrant")
	writeManifest(nil)

	out, _, err := runSnapshotCheckForTest(t, &Env{SnapshotPath: dir})
	require.Error(t, err)
	require.Contains(t, out, "清单必须提供 vector.directory")

	writeTestFile(t, dir, filepath.Join("vector-snap", "snapshot.bin"), "offline-vector")
	writeManifest(&SnapshotVector{Directory: "vector-snap", Collections: []string{"weknora_embeddings_1024"}})
	// 指向不可达地址：若实现偷偷连线上 Qdrant，本用例会失败或超时。
	t.Setenv("QDRANT_HOST", "203.0.113.10")
	t.Setenv("QDRANT_PORT", "6334")

	out, _, err = runSnapshotCheckForTest(t, &Env{SnapshotPath: dir})
	require.NoError(t, err, "离线快照校验不得连接线上 Qdrant")
	require.Contains(t, out, "[WARN] Qdrant 抽样")
	require.Contains(t, out, "离线快照只校验文件完整性与清单")
}
