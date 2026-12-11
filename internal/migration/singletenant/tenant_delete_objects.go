package singletenant

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// objectStoreConfig 是清理对象前缀所需的最小存储配置；不打印凭据。
type objectStoreConfig struct {
	Provider        string
	Endpoint        string
	Bucket          string
	PathPrefix      string
	AccessKeyID     string
	SecretAccessKey string
	UseSSL          bool
	LocalBase       string
}

func (c objectStoreConfig) host() string {
	if c.Provider == "local" {
		return "local"
	}
	endpoint := strings.TrimSpace(c.Endpoint)
	endpoint = strings.TrimPrefix(endpoint, "https://")
	endpoint = strings.TrimPrefix(endpoint, "http://")
	if index := strings.IndexAny(endpoint, "/:"); index > 0 {
		endpoint = endpoint[:index]
	}
	return endpoint
}

func (c objectStoreConfig) describe() string {
	if c.Provider == "local" {
		return "local"
	}
	return fmt.Sprintf("%s host=%s bucket=%s", c.Provider, c.host(), c.Bucket)
}

func (c objectStoreConfig) dedupeKey() string {
	return strings.Join([]string{c.Provider, c.Endpoint, c.Bucket, c.PathPrefix, c.LocalBase}, "|")
}

// resolveTargetObjectStores 解析清理一个目标空间要用的存储配置：
// 目标空间自有后端、10024 默认后端；某个空间完全没有 DB 后端时才用环境回落。
func resolveTargetObjectStores(
	env *Env, tenantID uint64,
) ([]objectStoreConfig, []string, error) {
	var backends []types.StorageBackend
	if exists, err := tableExists(env, "storage_backends"); err != nil {
		return nil, nil, err
	} else if exists {
		loaded, err := loadStorageBackends(env.DB)
		if err != nil {
			return nil, nil, err
		}
		backends = loaded
	}
	var selected []types.StorageBackend
	targetHasBackend := false
	for _, backend := range backends {
		if backend.TenantID == tenantID && backend.Status == types.StorageBackendStatusActive {
			selected = append(selected, backend)
			targetHasBackend = true
		}
	}
	if !targetHasBackend {
		if backend := types.StorageBackendFromEnvironment(tenantID); backend != nil {
			selected = append(selected, *backend)
		}
	}
	if backend, err := selectTargetBackend(env.DB, backends, ProtectedTenantIDMain); err == nil {
		selected = append(selected, backend)
	} else if fallback := types.StorageBackendFromEnvironment(ProtectedTenantIDMain); fallback != nil {
		selected = append(selected, *fallback)
	}
	seen := map[string]bool{}
	var out []objectStoreConfig
	var notes []string
	for _, backend := range selected {
		config := objectStoreConfigFromBackend(backend)
		if config.Provider == "" || seen[config.dedupeKey()] {
			continue
		}
		seen[config.dedupeKey()] = true
		out = append(out, config)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].dedupeKey() < out[j].dedupeKey() })
	for _, config := range out {
		if config.Provider != "local" && config.Provider != "minio" {
			notes = append(notes, fmt.Sprintf(
				"[warn] 存储 %s 不支持按前缀列举删除；delete-tenants 会拒绝删除该空间", config.Provider))
		}
	}
	return out, notes, nil
}

func objectStoreConfigFromBackend(backend types.StorageBackend) objectStoreConfig {
	endpoint := strings.TrimSpace(backend.Config.Endpoint)
	accessKey := backend.Config.AccessKeyID
	secretKey := backend.Config.SecretAccessKey
	bucket := strings.TrimSpace(backend.Config.BucketName)
	// Mode=docker 的 MinIO 与应用一致：endpoint/凭据/桶名都取环境变量，
	// 否则会连错库或删错前缀（M10）。
	if strings.EqualFold(strings.TrimSpace(backend.Provider), "minio") &&
		strings.EqualFold(strings.TrimSpace(backend.Config.Mode), "docker") {
		endpoint = strings.TrimSpace(os.Getenv("MINIO_ENDPOINT"))
		accessKey = strings.TrimSpace(os.Getenv("MINIO_ACCESS_KEY_ID"))
		secretKey = strings.TrimSpace(os.Getenv("MINIO_SECRET_ACCESS_KEY"))
		if bucket == "" {
			bucket = strings.TrimSpace(os.Getenv("MINIO_BUCKET_NAME"))
		}
	}
	endpoint = strings.TrimPrefix(endpoint, "https://")
	endpoint = strings.TrimPrefix(endpoint, "http://")
	endpoint = strings.TrimRight(endpoint, "/")
	config := objectStoreConfig{
		Provider:        strings.ToLower(strings.TrimSpace(backend.Provider)),
		Endpoint:        endpoint,
		Bucket:          bucket,
		PathPrefix:      strings.TrimSpace(backend.Config.PathPrefix),
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		UseSSL:          backend.Config.UseSSL,
	}
	if config.Provider == "local" {
		config.LocalBase = resolveLocalStorageBase(config.PathPrefix)
	}
	return config
}

func resolveLocalStorageBase(pathPrefix string) string {
	base := strings.TrimSpace(os.Getenv("LOCAL_STORAGE_BASE_DIR"))
	if base == "" {
		base = "/data/files"
	}
	if strings.TrimSpace(pathPrefix) == "" {
		return base
	}
	if joined, err := secutils.SafeJoinUnderBase(base, pathPrefix); err == nil {
		return joined
	}
	return base
}

// resolveVerifyObjectStores 是 verify 的在线复检口径：目标空间已删除，
// 只剩 10024 默认后端与环境后端可解析。
func resolveVerifyObjectStores(env *Env) ([]objectStoreConfig, []string, error) {
	var backends []types.StorageBackend
	if exists, err := tableExists(env, "storage_backends"); err != nil {
		return nil, nil, err
	} else if exists {
		loaded, err := loadStorageBackends(env.DB)
		if err != nil {
			return nil, nil, err
		}
		backends = loaded
	}
	var selected []types.StorageBackend
	if backend, err := selectTargetBackend(env.DB, backends, ProtectedTenantIDMain); err == nil {
		selected = append(selected, backend)
	}
	if backend := types.StorageBackendFromEnvironment(ProtectedTenantIDMain); backend != nil {
		selected = append(selected, *backend)
	}
	seen := map[string]bool{}
	var out []objectStoreConfig
	var notes []string
	for _, backend := range selected {
		config := objectStoreConfigFromBackend(backend)
		if config.Provider == "" || seen[config.dedupeKey()] {
			continue
		}
		seen[config.dedupeKey()] = true
		out = append(out, config)
	}
	if len(out) == 0 {
		notes = append(notes, "没有可解析的 10024/环境存储后端，跳过在线对象复检")
	}
	return out, notes, nil
}

// countTenantObjectsOnStores 在线统计目标前缀在两套存储上的对象数。
func countTenantObjectsOnStores(
	stores []objectStoreConfig, tenantID uint64,
) (int64, error) {
	total := int64(0)
	for _, store := range stores {
		switch store.Provider {
		case "local":
			if _, err := os.Stat(store.LocalBase); err != nil {
				return total, fmt.Errorf("本地存储根目录不可用：%w", err)
			}
			dir := filepath.Join(store.LocalBase, strconv.FormatUint(tenantID, 10))
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				continue
			}
			n, err := countLocalFiles(dir)
			if err != nil {
				return total, err
			}
			total += n
		case "minio":
			client, err := newPurgeMinioClient(store)
			if err != nil {
				return total, err
			}
			prefix := strconv.FormatUint(tenantID, 10) + "/"
			n, err := countMinioTenantPrefix(context.Background(), client, store.Bucket, prefix, tenantID)
			if err != nil {
				return total, err
			}
			total += n
		default:
			return total, fmt.Errorf("存储 provider %s 不支持在线列举", store.Provider)
		}
	}
	return total, nil
}

// purgeTargetObjects 删除目标空间的对象前缀；删除后重新列举，残留必须为 0。
func purgeTargetObjects(
	ctx context.Context, target tenantDeleteTarget,
) (map[string]int64, error) {
	counts := map[string]int64{}
	for _, store := range target.Stores {
		var deleted, residual int64
		var err error
		switch store.Provider {
		case "local":
			deleted, residual, err = purgeLocalPrefix(store, target.ID)
		case "minio":
			deleted, residual, err = purgeMinioPrefix(ctx, store, target.ID)
		default:
			return nil, fmt.Errorf("存储 provider %s 不支持按前缀删除空间 %d 的对象；"+
				"请先用该 provider 工具清理 %s 后重跑", store.Provider, target.ID, target.ObjectPrefix)
		}
		if err != nil {
			return nil, err
		}
		counts["object_deleted"] += deleted
		counts["object_residual"] += residual
		if residual > 0 {
			return nil, fmt.Errorf("空间 %d 删除后仍有 %d 个对象残留在 %s",
				target.ID, residual, target.ObjectPrefix)
		}
	}
	return counts, nil
}

func purgeLocalPrefix(store objectStoreConfig, tenantID uint64) (int64, int64, error) {
	if _, err := os.Stat(store.LocalBase); err != nil {
		return 0, 0, fmt.Errorf("本地存储根目录不可用：%w", err)
	}
	dir := filepath.Join(store.LocalBase, strconv.FormatUint(tenantID, 10))
	if _, err := secutils.SafePathUnderBase(store.LocalBase, dir); err != nil {
		return 0, 0, fmt.Errorf("本地存储空间 %d 目录不安全：%w", tenantID, err)
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return 0, 0, nil
	}
	deleted, err := countLocalFiles(dir)
	if err != nil {
		return 0, 0, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return deleted, 0, fmt.Errorf("删除本地对象前缀失败（空间 %d）：%w", tenantID, err)
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return deleted, 0, nil
	}
	residual, err := countLocalFiles(dir)
	return deleted, residual, err
}

func countLocalFiles(root string) (int64, error) {
	var count int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			count++
		}
		return nil
	})
	return count, err
}

func purgeMinioPrefix(
	ctx context.Context, store objectStoreConfig, tenantID uint64,
) (int64, int64, error) {
	client, err := newPurgeMinioClient(store)
	if err != nil {
		return 0, 0, err
	}
	prefix := strconv.FormatUint(tenantID, 10) + "/"
	deleted, err := removeMinioTenantPrefix(ctx, client, store.Bucket, prefix, tenantID)
	if err != nil {
		return deleted, 0, err
	}
	residual, err := countMinioTenantPrefix(ctx, client, store.Bucket, prefix, tenantID)
	if err != nil {
		return deleted, 0, err
	}
	return deleted, residual, nil
}

func newPurgeMinioClient(store objectStoreConfig) (*minio.Client, error) {
	if store.Endpoint == "" || store.Bucket == "" {
		return nil, fmt.Errorf("MinIO 存储配置缺少 endpoint 或 bucket")
	}
	client, err := minio.New(store.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(store.AccessKeyID, store.SecretAccessKey, ""),
		Secure: store.UseSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化 MinIO 客户端失败：%w", err)
	}
	return client, nil
}

// removeMinioTenantPrefix 按 <tenantID>/ 前缀分批删除；NoSuchBucket 视为已清理。
func removeMinioTenantPrefix(
	ctx context.Context, client *minio.Client, bucket, prefix string, tenantID uint64,
) (int64, error) {
	batch := make([]minio.ObjectInfo, 0, 1000)
	deleted := int64(0)
	objects := client.ListObjects(ctx, bucket, minio.ListObjectsOptions{
		Prefix: prefix, Recursive: true,
	})
	for object := range objects {
		if object.Err != nil {
			if isMinioNoSuchBucket(object.Err) {
				return deleted, nil
			}
			return deleted, fmt.Errorf("列举空间 %d 对象失败：%w", tenantID, object.Err)
		}
		if !hasTenantSegment(object.Key, tenantID) || isProtectedObjectKey(object.Key) {
			continue
		}
		batch = append(batch, object)
		if len(batch) < 1000 {
			continue
		}
		if err := removeMinioBatch(ctx, client, bucket, batch); err != nil {
			return deleted, err
		}
		deleted += int64(len(batch))
		batch = batch[:0]
	}
	if len(batch) > 0 {
		if err := removeMinioBatch(ctx, client, bucket, batch); err != nil {
			return deleted, err
		}
		deleted += int64(len(batch))
	}
	return deleted, nil
}

func removeMinioBatch(
	ctx context.Context, client *minio.Client, bucket string, objects []minio.ObjectInfo,
) error {
	channel := make(chan minio.ObjectInfo, len(objects))
	for _, object := range objects {
		channel <- object
	}
	close(channel)
	for result := range client.RemoveObjects(ctx, bucket, channel, minio.RemoveObjectsOptions{}) {
		if result.Err == nil {
			continue
		}
		if isMinioNoSuchBucket(result.Err) {
			return nil
		}
		return fmt.Errorf("删除 MinIO 对象失败：%w", result.Err)
	}
	return nil
}

func countMinioTenantPrefix(
	ctx context.Context, client *minio.Client, bucket, prefix string, tenantID uint64,
) (int64, error) {
	count := int64(0)
	objects := client.ListObjects(ctx, bucket, minio.ListObjectsOptions{
		Prefix: prefix, Recursive: true,
	})
	for object := range objects {
		if object.Err != nil {
			if isMinioNoSuchBucket(object.Err) {
				return 0, nil
			}
			return count, fmt.Errorf("列举空间 %d 对象失败：%w", tenantID, object.Err)
		}
		if hasTenantSegment(object.Key, tenantID) && !isProtectedObjectKey(object.Key) {
			count++
		}
	}
	return count, nil
}

func isMinioNoSuchBucket(err error) bool {
	if err == nil {
		return false
	}
	return minio.ToErrorResponse(err).Code == "NoSuchBucket"
}

// hasTenantSegment 确认对象 key 含完整的 tenantID 路径段（避免 100220 误命中 10022）。
func hasTenantSegment(key string, tenantID uint64) bool {
	segment := strconv.FormatUint(tenantID, 10)
	for _, part := range strings.Split(strings.ReplaceAll(key, "\\", "/"), "/") {
		if part == segment {
			return true
		}
	}
	return false
}

// isProtectedObjectKey 是对象删除的最后一道硬保护：key 中出现 10000/10024
// 的完整路径段时拒绝删除。
func isProtectedObjectKey(key string) bool {
	for _, tenantID := range ProtectedTenantIDs {
		if hasTenantSegment(key, tenantID) {
			return true
		}
	}
	return false
}
