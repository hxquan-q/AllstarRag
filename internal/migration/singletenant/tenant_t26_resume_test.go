package singletenant

// T26 §6 新设计红测（监管者 H 采纳）：
// 对象删除开始前按「空间 + 删除清单指纹」落「对象删除已开始」标记；
// 重跑见本空间本指纹标记时前缀缺失视为预期并继续收敛；
// 其它空间的 active 缺失不得继承豁免；换新指纹的计划也不得继承豁免。
// 当前实现没有标记与 apply 侧 active 缺失 fail-closed → 预期红。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// 跨空间不继承：10001 中途失败后留下本空间本指纹标记；10022 同指纹但无标记，
// 其 active 缺失在重跑时必须 FAIL，且不得删除任何空间/对象。
func TestT26ResumeMarkerCrossSpaceDoesNotInherit(t *testing.T) {
	te := newT26TestEnv(t, 10001, 10022)
	env := te.env
	t26SeedMixedFixture(t, te)
	kb22 := t26SeedTargetKB(t, te, 10022, "minio")
	markT18Prerequisites(t, env)

	// 10022 也使用 local 存储并有一个 active 本地文件；首轮它与 10001 同指纹。
	localCfg := fmt.Sprintf(`{"path_prefix":%q}`, t26LocalPathPrefix)
	t26SeedBackend(t, env, "sb-10022-local", 10022, "local", localCfg)
	t26WriteFile(t, te.localBase, "10022/l.txt", "local-10022")
	insertKnowledgePath(t, env, "k22L", 10022, kb22, "local://10022/l.txt", false)

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	digest := env.ConfirmTenants

	// 首轮：锁住 10001/res 让 RemoveAll 先删掉 10001/kb/a.txt 等，再在 r.bin 失败。
	locked := filepath.Join(te.localBase, "10001", "res")
	require.NoError(t, os.Chmod(locked, 0o500))
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "空间 10001 删除失败")
	_, statErr := os.Stat(filepath.Join(te.localBase, "10001", "kb", "a.txt"))
	require.True(t, os.IsNotExist(statErr),
		"首轮必须已删掉一部分 active 文件（10001/kb/a.txt）后才失败（中途失败）")
	_, statErr = os.Stat(filepath.Join(te.localBase, "10001", "res", "r.bin"))
	require.NoError(t, statErr, "10001/res/r.bin 应因注入权限失败而保留")
	require.EqualValues(t, 1, tenantCount(t, env, 10001))
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "首轮在 10001 失败后不得处理 10022")

	// 恢复权限，并让“其它空间” 10022 出现 active 缺失（它没有已开始标记）。
	require.NoError(t, os.Chmod(locked, 0o755))
	require.NoError(t, os.Remove(filepath.Join(te.localBase, "10022", "l.txt")))

	t26PrepareApply(t, te, 0)
	require.Equal(t, digest, env.ConfirmTenants, "重跑必须保持同一删除清单指纹")
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err,
		"其它空间 10022 的 active 缺失不得继承 10001 的已开始标记豁免，必须 FAIL")
	require.True(t, t26ContainsAny(err.Error(), "active", "缺失", "missing"),
		"错误必须指向 active 缺失；实际：%v", err)
	require.Contains(t, err.Error(), "10022", "错误必须指出未豁免的空间 10022")

	require.EqualValues(t, 1, tenantCount(t, env, 10001), "门禁失败不得删除 10001")
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "门禁失败不得删除 10022")
	_, statErr = os.Stat(filepath.Join(te.localBase, "10001", "res", "r.bin"))
	require.NoError(t, statErr, "门禁失败不得删除 10001 剩余本地文件")
	require.True(t, te.s3.has("weknora/10001/kb/m.txt"),
		"门禁失败不得删除 10001 的 MinIO 对象")
}

// 跨指纹不继承：10001 在旧指纹 F1 下中途失败留下标记；加入 10022 后生成新指纹 F2，
// 即使同一空间 10001 有标记，也不得继承 F1 的豁免，active 缺失仍须 FAIL 且零删除。
func TestT26ResumeMarkerCrossFingerprintDoesNotInherit(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	oldDigest := env.ConfirmTenants

	locked := filepath.Join(te.localBase, "10001", "res")
	require.NoError(t, os.Chmod(locked, 0o500))
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "空间 10001 删除失败")
	_, statErr := os.Stat(filepath.Join(te.localBase, "10001", "kb", "a.txt"))
	require.True(t, os.IsNotExist(statErr),
		"首轮必须已删掉一部分 active 文件（10001/kb/a.txt）后才失败（中途失败）")
	_, statErr = os.Stat(filepath.Join(te.localBase, "10001", "res", "r.bin"))
	require.NoError(t, statErr, "10001/res/r.bin 应因注入权限失败而保留")
	require.EqualValues(t, 1, tenantCount(t, env, 10001))
	require.NoError(t, os.Chmod(locked, 0o755))

	// 加入新目标 10022，删除清单指纹变化（F1 → F2）。
	seedTenants(t, env.DB, 10022)
	minioCfg := t26MinioConfig(t, te.minioHost, t26MinioBucket, t26MinioPathPrefix)
	t26SeedBackend(t, env, "sb-10022-minio", 10022, "minio", minioCfg)
	t26SetDefaultBackend(t, env, 10022, "sb-10022-minio")

	plan2 := t26PrepareApply(t, te, 0)
	require.NotEqual(t, oldDigest, plan2.Digest,
		"加入新目标后删除清单指纹必须变化")
	require.NotEqual(t, oldDigest, env.ConfirmTenants)

	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err,
		"换新指纹的计划不得继承旧指纹的已开始标记豁免，10001 active 缺失仍须 FAIL")
	require.True(t, t26ContainsAny(err.Error(), "active", "缺失", "missing"),
		"错误必须指向 active 缺失；实际：%v", err)
	require.Contains(t, err.Error(), "10001", "错误必须指出 active 缺失的空间 10001")

	require.EqualValues(t, 1, tenantCount(t, env, 10001), "换指纹门禁失败不得删除 10001")
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "换指纹门禁失败不得删除 10022")
	_, statErr = os.Stat(filepath.Join(te.localBase, "10001", "res", "r.bin"))
	require.NoError(t, statErr, "门禁失败不得删除 10001 剩余本地文件")
	require.True(t, te.s3.has("weknora/10001/kb/m.txt"),
		"门禁失败不得删除 10001 的 MinIO 对象")
}
