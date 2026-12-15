package singletenant

import (
	"fmt"
	"strings"
)

// minioStoreView 是 dry-run 逐空间展示的 MinIO 后端摘要（不打印凭据）。
type minioStoreView struct {
	Bucket     string
	PathPrefix string
}

// spaceObjectStats 是单个待删空间的对象统计。
type spaceObjectStats struct {
	TenantID         uint64
	LocalDirs        int64
	LocalFiles       int64
	LocalActive      int64
	LocalSoftDeleted int64
	MinioRecords     int64
	Unrecognized     int64
	MinioStores      []minioStoreView
}

func minioStoreViews(stores []objectStoreConfig) []minioStoreView {
	seen := map[string]bool{}
	var views []minioStoreView
	for _, store := range stores {
		if store.Provider != "minio" {
			continue
		}
		key := store.Bucket + "|" + store.PathPrefix
		if seen[key] {
			continue
		}
		seen[key] = true
		views = append(views, minioStoreView{
			Bucket:     store.Bucket,
			PathPrefix: store.PathPrefix,
		})
	}
	return views
}

func displayPathPrefix(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "(空)"
	}
	return trimmed
}

// notes 生成 dry-run 输出说明：按存储类型 × 软删分组、local base 解析结果与抽样核对、
// 逐空间对象明细，不打印完整本地根路径，也不连接 MinIO。
func (s tenantObjectPathStats) notes() []string {
	prefixes := s.PathPrefixes
	if len(prefixes) == 0 {
		prefixes = []string{""}
	}
	displayPrefix := strings.Join(prefixes, ",")
	if displayPrefix == "" {
		displayPrefix = "(空)"
	}
	notes := []string{
		fmt.Sprintf(
			"[objects] 存储分组：local active=%d 软删=%d；minio active=%d 软删=%d；空路径跳过=%d",
			s.LocalActive, s.LocalSoftDeleted, s.MinioActive, s.MinioSoftDeleted, s.EmptyPath),
		fmt.Sprintf(
			"[objects] local base 解析：ok=%d；path_prefix=%s；抽样路径存在性核对 %d 条；"+
				"缺失 active=%d 软删=%d",
			s.LocalBaseOK, displayPrefix, s.SampleChecked, s.LocalActiveMissing,
			s.LocalSoftDeletedMissing),
		fmt.Sprintf(
			"[objects] 本地将删：文件 %d 个，目录 %d 个"+
				"（仅 <base>/<tenant> 整段目录，不含 10001x/100010 等兄弟目录）",
			s.LocalFiles, s.LocalDirs),
		fmt.Sprintf(
			"[objects] 非法路径 %d 条（越界/绝对路径/符号链接逃逸/minio bucket 或前缀不匹配）；"+
				"未识别路径 %d 条（未知 scheme/旧绝对路径）；apply 将拒绝",
			s.InvalidPaths, s.Unrecognized),
	}
	if s.WalkErrors > 0 {
		notes = append(notes, fmt.Sprintf(
			"[objects] 本地对象路径遍历失败 %d 处（权限/Lstat/Walk 错误）；apply 将拒绝",
			s.WalkErrors))
	}
	if s.LocalBaseIssues > 0 {
		notes = append(notes, fmt.Sprintf(
			"[objects] 本地存储根目录不可用：%d 个本地存储后端", s.LocalBaseIssues))
	}
	for _, space := range s.Spaces {
		notes = append(notes, fmt.Sprintf(
			"[objects] space=%d local_dirs=%d local_files=%d 整段目录",
			space.TenantID, space.LocalDirs, space.LocalFiles))
		notes = append(notes, space.minioNotes()...)
	}
	return notes
}

func (space spaceObjectStats) minioNotes() []string {
	if len(space.MinioStores) == 0 {
		if space.MinioRecords == 0 && space.Unrecognized == 0 {
			return nil
		}
		return []string{space.minioNoteLine("(未匹配store)", "(空)")}
	}
	notes := make([]string, 0, len(space.MinioStores))
	for _, store := range space.MinioStores {
		notes = append(notes, space.minioNoteLine(store.Bucket, store.PathPrefix))
	}
	return notes
}

func (space spaceObjectStats) minioNoteLine(bucket, pathPrefix string) string {
	return fmt.Sprintf(
		"[objects] space=%d minio_bucket=%s minio_prefix=%d/ minio_records=%d "+
			"minio_path_prefix=%s unrecognized=%d 对象存在性未核对",
		space.TenantID, bucket, space.TenantID, space.MinioRecords,
		displayPathPrefix(pathPrefix), space.Unrecognized)
}

func addObjectPathCounts(counts map[string]int64, stats tenantObjectPathStats) {
	counts["objects_local_active"] = stats.LocalActive
	counts["objects_local_soft_deleted"] = stats.LocalSoftDeleted
	counts["objects_minio_active"] = stats.MinioActive
	counts["objects_minio_soft_deleted"] = stats.MinioSoftDeleted
	counts["objects_empty_path"] = stats.EmptyPath
	counts["objects_local_active_missing"] = stats.LocalActiveMissing
	counts["objects_local_soft_deleted_missing"] = stats.LocalSoftDeletedMissing
	counts["objects_local_files"] = stats.LocalFiles
	counts["objects_local_dirs"] = stats.LocalDirs
	counts["objects_local_base_ok"] = stats.LocalBaseOK
	counts["objects_local_sample_checked"] = stats.SampleChecked
	counts["objects_invalid_paths"] = stats.InvalidPaths
	counts["objects_unrecognized"] = stats.Unrecognized
}
