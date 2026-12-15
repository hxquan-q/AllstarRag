package singletenant

import (
	"fmt"
	"os"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// envDefaultStoreState 记录 env 默认 MinIO store 是否纳入某空间 Stores 及原因，
// 供 dry-run 逐空间输出（B1）。
type envDefaultStoreState struct {
	Included bool
	Bucket   string
	Host     string
	Reason   string
}

// envDefaultMinioConfig 从环境变量构造 env 默认 MinIO store（不打印凭据）。
// MINIO_BUCKET_NAME 或 MINIO_ENDPOINT 缺失时返回 false。
func envDefaultMinioConfig() (objectStoreConfig, bool) {
	bucket := strings.TrimSpace(os.Getenv("MINIO_BUCKET_NAME"))
	endpoint := strings.TrimSpace(os.Getenv("MINIO_ENDPOINT"))
	if bucket == "" || endpoint == "" {
		return objectStoreConfig{}, false
	}
	backend := types.StorageBackend{
		Provider: "minio",
		Config: types.StorageBackendConfig{
			Mode:            "remote",
			Endpoint:        endpoint,
			AccessKeyID:     os.Getenv("MINIO_ACCESS_KEY_ID"),
			SecretAccessKey: os.Getenv("MINIO_SECRET_ACCESS_KEY"),
			BucketName:      bucket,
			PathPrefix:      strings.TrimSpace(os.Getenv("MINIO_PATH_PREFIX")),
			UseSSL:          strings.EqualFold(os.Getenv("MINIO_USE_SSL"), "true"),
		},
	}
	return objectStoreConfigFromBackend(backend), true
}

// tenantReferencesEnvBucket 判断空间是否存在 bucket 等于 env 默认桶的 minio:// 记录；
// knowledges.file_path 与 resources.physical_path 都检查（含软删行）。
func tenantReferencesEnvBucket(env *Env, tenantID uint64, bucket string) (bool, error) {
	records, err := loadTargetObjectRecords(env, tenantID)
	if err != nil {
		return false, err
	}
	for _, record := range records {
		parsed := parseTargetObjectPath(strings.TrimSpace(record.Path))
		if parsed.Unrecognized || parsed.Scheme != "minio" {
			continue
		}
		recordBucket, _, ok := splitMinioBucketKey(parsed.Rest)
		if ok && recordBucket == bucket {
			return true, nil
		}
	}
	return false, nil
}

// envStoreHostMismatch 检查空间已有 minio store 的 host 是否与 env 默认 host 一致；
// 返回空串表示一致，否则返回未纳入原因（B1）。
func envStoreHostMismatch(stores []objectStoreConfig, envHost string) string {
	for _, store := range stores {
		if store.Provider != "minio" {
			continue
		}
		host := store.host()
		if host == "" {
			return "空间 minio store 缺少 endpoint/host，无法确认与 env MINIO_ENDPOINT 一致"
		}
		if host != envHost {
			return fmt.Sprintf(
				"host 不一致（空间 minio store host=%s 与 env MINIO_ENDPOINT host=%s 不匹配）",
				host, envHost)
		}
	}
	return ""
}

// attachEnvDefaultMinioStore 按 B1 条件把 env 默认 MinIO store 补进空间 Stores：
// 仅当空间确有 bucket 等于 MINIO_BUCKET_NAME 的 minio:// 记录且空间 minio store
// 的 host 与 MINIO_ENDPOINT 一致时才纳入，避免无条件给所有空间并入。
func attachEnvDefaultMinioStore(
	env *Env, tenantID uint64, stores []objectStoreConfig,
) ([]objectStoreConfig, envDefaultStoreState, error) {
	envCfg, ok := envDefaultMinioConfig()
	if !ok {
		return stores, envDefaultStoreState{
			Reason: "env MINIO_BUCKET_NAME 或 MINIO_ENDPOINT 未配置，缺少 env 默认 store",
		}, nil
	}
	state := envDefaultStoreState{Bucket: envCfg.Bucket, Host: envCfg.host()}
	referenced, err := tenantReferencesEnvBucket(env, tenantID, envCfg.Bucket)
	if err != nil {
		return nil, state, err
	}
	if !referenced {
		state.Reason = fmt.Sprintf(
			"空间没有引用 bucket=%s 的 minio:// 记录（不无条件并入）", envCfg.Bucket)
		return stores, state, nil
	}
	if mismatch := envStoreHostMismatch(stores, state.Host); mismatch != "" {
		state.Reason = mismatch
		return stores, state, nil
	}
	state.Included = true
	state.Reason = fmt.Sprintf(
		"空间存在 bucket=%s 的 minio:// 记录且 host=%s 与 env MINIO_ENDPOINT 一致",
		envCfg.Bucket, state.Host)
	for _, store := range stores {
		if store.dedupeKey() == envCfg.dedupeKey() {
			return stores, state, nil
		}
	}
	out := append(append([]objectStoreConfig(nil), stores...), envCfg)
	return out, state, nil
}
