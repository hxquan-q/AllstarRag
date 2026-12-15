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
	TenantID            uint64
	LocalDirs           int64
	LocalFiles          int64
	LocalActive         int64
	LocalSoftDeleted    int64
	LocalActiveMissing  int64
	ExemptedMissing     int64
	InvalidPaths        int64
	MinioRecords        int64
	Unrecognized        int64
	ResourceRefs        int64
	MarkerState         string
	MarkerDigest        string
	MarkerLocalFiles    int64
	MinioStores         []minioStoreView
	EnvStore            envDefaultStoreState
	InvalidSamples      []objectPathSample
	UnrecognizedSamples []objectPathSample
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
		fmt.Sprintf(
			"[objects] resource:// 非对象引用 %d 条（实体在 resources.physical_path，resources 随空间删除）",
			s.ResourceRefs),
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
		notes = append(notes, space.resumeNotes()...)
		notes = append(notes, fmt.Sprintf(
			"[objects] space=%d local_dirs=%d local_files=%d 整段目录",
			space.TenantID, space.LocalDirs, space.LocalFiles))
		notes = append(notes, space.minioNotes()...)
		notes = append(notes, space.envStoreNotes()...)
		notes = append(notes, space.pathFindingNotes()...)
	}
	return notes
}

// envStoreNotes 逐空间输出 env 默认 store 已纳入/未纳入及原因（B1）。
func (space spaceObjectStats) envStoreNotes() []string {
	status := "未纳入"
	if space.EnvStore.Included {
		status = "已纳入"
	}
	bucket := space.EnvStore.Bucket
	if bucket == "" {
		bucket = "(未配置)"
	}
	host := space.EnvStore.Host
	if host == "" {
		host = "(未配置)"
	}
	return []string{fmt.Sprintf(
		"[objects] space=%d env 默认 store 状态=%s（bucket=%s host=%s；原因：%s）",
		space.TenantID, status, bucket, host, space.EnvStore.Reason)}
}

// resumeNotes 逐空间输出 marker/objects-done 状态与被豁免缺失条数（N-M4）。
func (space spaceObjectStats) resumeNotes() []string {
	switch space.MarkerState {
	case objectsDoneMarkerStatus:
		return []string{fmt.Sprintf(
			"[resume] space=%d 状态=%s 对象阶段已完成 指纹=%s",
			space.TenantID, objectsDoneMarkerStatus, space.MarkerDigest)}
	case objectDeleteMarkerStatus:
		return []string{fmt.Sprintf(
			"[resume] space=%d 状态=%s 已开始 指纹=%s 首轮 local_files=%d 当前 local_files=%d；"+
				"active 缺失 %d 条已按本指纹标记豁免",
			space.TenantID, objectDeleteMarkerStatus, space.MarkerDigest,
			space.MarkerLocalFiles, space.LocalFiles, space.ExemptedMissing)}
	default:
		return nil
	}
}

// pathFindingNotes 逐空间输出 invalid/unrecognized/缺失计数与前 3 条脱敏样例（N-M5）。
func (space spaceObjectStats) pathFindingNotes() []string {
	notes := []string{fmt.Sprintf(
		"[objects] space=%d invalid=%d unrecognized=%d active_missing=%d exempted_missing=%d",
		space.TenantID, space.InvalidPaths, space.Unrecognized,
		space.LocalActiveMissing, space.ExemptedMissing)}
	for _, sample := range space.InvalidSamples {
		notes = append(notes, fmt.Sprintf(
			"[objects] space=%d invalid 样例：%s id=%s scheme=%s path=%s",
			space.TenantID, sample.Table, sample.RecordID, sample.Scheme, sample.Preview))
	}
	for _, sample := range space.UnrecognizedSamples {
		notes = append(notes, fmt.Sprintf(
			"[objects] space=%d unrecognized 样例：%s id=%s scheme=%s path=%s",
			space.TenantID, sample.Table, sample.RecordID, sample.Scheme, sample.Preview))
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
	counts["objects_resource_refs"] = stats.ResourceRefs
}
