package singletenant

import (
	"strconv"
	"strings"
)

// parsedTargetObjectPath 是解包 storage://<backend-id>/... 之后的对象路径解析结果。
type parsedTargetObjectPath struct {
	Scheme       string
	Rest         string
	BackendID    string
	Unrecognized bool
}

func splitObjectScheme(raw string) (string, string) {
	index := strings.Index(raw, "://")
	if index <= 0 {
		return "", raw
	}
	return strings.ToLower(strings.TrimSpace(raw[:index])), raw[index+3:]
}

// parseTargetObjectPath 先解包 storage://<backend-id>/<inner>，再按内层 scheme 分派；
// 未知 scheme 与旧绝对路径标记 Unrecognized（H3/M2）。
func parseTargetObjectPath(raw string) parsedTargetObjectPath {
	scheme, rest := splitObjectScheme(strings.TrimSpace(raw))
	if scheme == "" {
		return parsedTargetObjectPath{Unrecognized: true}
	}
	if scheme == "storage" {
		backendID, inner, ok := splitBackendPathRest(rest)
		if !ok {
			return parsedTargetObjectPath{Unrecognized: true}
		}
		innerScheme, innerRest := splitObjectScheme(inner)
		if innerScheme != "local" && innerScheme != "minio" {
			return parsedTargetObjectPath{Unrecognized: true, BackendID: backendID}
		}
		return parsedTargetObjectPath{Scheme: innerScheme, Rest: innerRest, BackendID: backendID}
	}
	if scheme == "resource" {
		// resource://<id> 是已知非对象引用（实体在 resources.physical_path），
		// 不计未识别也不按存储前缀删除（B2）。
		return parsedTargetObjectPath{Scheme: scheme, Rest: rest}
	}
	if scheme != "local" && scheme != "minio" {
		return parsedTargetObjectPath{Unrecognized: true}
	}
	return parsedTargetObjectPath{Scheme: scheme, Rest: rest}
}

func splitBackendPathRest(rest string) (string, string, bool) {
	index := strings.Index(rest, "/")
	if index <= 0 || index == len(rest)-1 {
		return "", "", false
	}
	return rest[:index], rest[index+1:], true
}

// objectPathUsage 返回路径引用的 backend-id（storage:// 包装时）与 provider scheme，
// 供存储使用集合判定（M2）。
func objectPathUsage(raw string) (string, string) {
	scheme, rest := splitObjectScheme(strings.TrimSpace(raw))
	if scheme == "" {
		return "", ""
	}
	if scheme != "storage" {
		return "", scheme
	}
	backendID, inner, ok := splitBackendPathRest(rest)
	if !ok {
		return "", ""
	}
	innerScheme, _ := splitObjectScheme(inner)
	return backendID, innerScheme
}

// hasStoreIDProvider 判断 Stores 中是否存在同 id+同 provider 的 store（M-2）。
func hasStoreIDProvider(stores []objectStoreConfig, backendID, provider string) bool {
	for _, store := range stores {
		if store.BackendID == backendID && store.Provider == provider {
			return true
		}
	}
	return false
}

func hasMatchingMinioStore(stores []objectStoreConfig, backendID, bucket string) bool {
	for _, store := range stores {
		if store.BackendID == backendID && store.Provider == "minio" && store.Bucket == bucket {
			return true
		}
	}
	return false
}

// validateMinioRecord 校验 minio://<bucket>/<key>：bucket 必须命中本空间 Stores 里
// Provider=minio 且 Bucket 相同的 store；storage:// 包装时还要求同 id（M-2）；
// key 必须整段落在 <tenant>/ 下（H3）。
func validateMinioRecord(
	rest string, tenantID uint64, stores []objectStoreConfig, backendID string,
) bool {
	bucket, key, ok := splitMinioBucketKey(rest)
	if !ok {
		return false
	}
	if backendID != "" {
		if !hasMatchingMinioStore(stores, backendID, bucket) {
			return false
		}
	} else if !hasMinioStoreBucket(stores, bucket) {
		return false
	}
	tenantPrefix := strconv.FormatUint(tenantID, 10) + "/"
	if !strings.HasPrefix(key, tenantPrefix) {
		return false
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == ".." {
			return false
		}
	}
	return true
}

func splitMinioBucketKey(rest string) (string, string, bool) {
	index := strings.Index(rest, "/")
	if index <= 0 || index == len(rest)-1 {
		return "", "", false
	}
	return rest[:index], rest[index+1:], true
}

func hasMinioStoreBucket(stores []objectStoreConfig, bucket string) bool {
	for _, store := range stores {
		if store.Provider == "minio" && store.Bucket == bucket {
			return true
		}
	}
	return false
}
