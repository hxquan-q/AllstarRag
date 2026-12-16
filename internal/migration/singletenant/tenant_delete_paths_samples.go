package singletenant

import (
	"fmt"
	"strings"
)

const maxObjectPathSamples = 3

// objectPathSample 是非法/未识别对象路径的脱敏样例：表名 + 记录 id + scheme + 前缀段。
// 不打印完整本地根路径。
type objectPathSample struct {
	Table    string
	RecordID string
	Scheme   string
	Preview  string
}

func appendObjectPathSample(samples []objectPathSample, sample objectPathSample) []objectPathSample {
	if len(samples) >= maxObjectPathSamples {
		return samples
	}
	return append(samples, sample)
}

func rawPathScheme(raw string) string {
	scheme, _ := splitObjectScheme(strings.TrimSpace(raw))
	if scheme == "" {
		return "legacy"
	}
	return scheme
}

func newObjectPathSample(record targetObjectRecord, raw, scheme string) objectPathSample {
	if scheme == "" {
		scheme = "legacy"
	}
	return objectPathSample{
		Table:    record.Table,
		RecordID: record.ID,
		Scheme:   scheme,
		Preview:  objectPathPreview(raw, scheme),
	}
}

func markInvalidRecordPath(
	space *spaceObjectStats, stats *tenantObjectPathStats,
	record targetObjectRecord, raw, scheme string,
) {
	stats.InvalidPaths++
	space.InvalidPaths++
	space.InvalidSamples = appendObjectPathSample(space.InvalidSamples,
		newObjectPathSample(record, raw, scheme))
}

// objectPathPreview 生成脱敏路径前缀：绝对本地路径不打印具体目录段，
// minio 只打印 bucket 和 key 前两段，避免回显完整本地根目录。
func objectPathPreview(raw, scheme string) string {
	trimmed := strings.TrimSpace(raw)
	_, rest := splitObjectScheme(trimmed)
	rest = strings.ReplaceAll(rest, "\\", "/")
	if scheme == "minio" {
		bucket, key, ok := splitMinioBucketKey(rest)
		if ok {
			return "minio://" + bucket + "/" + firstPathSegments(key, 2)
		}
	}
	if strings.HasPrefix(rest, "/") {
		return scheme + ":///<绝对路径>"
	}
	if rest == "" {
		return scheme + "://"
	}
	return scheme + "://" + firstPathSegments(rest, 3)
}

func firstPathSegments(value string, limit int) string {
	parts := strings.Split(value, "/")
	if len(parts) > limit {
		parts = parts[:limit]
	}
	return strings.Join(parts, "/")
}

func objectPathSpaceSummary(
	spaces []spaceObjectStats, pick func(spaceObjectStats) int64,
) string {
	var parts []string
	for _, space := range spaces {
		if count := pick(space); count > 0 {
			parts = append(parts, fmt.Sprintf("%d:%d", space.TenantID, count))
		}
	}
	if len(parts) == 0 {
		return "未知"
	}
	return strings.Join(parts, ",")
}

// gateTargetObjectPaths 是 apply 的对象路径门禁：本地根不可用、遍历失败、非法路径
// 与未识别路径都 fail-closed 拒绝删除，并给出下一步与定位空间（N-M5）。
// active 记录缺失由 gateActiveMissingAllowed 按「空间 + 删除清单指纹」标记判定。
func gateTargetObjectPaths(plan *tenantDeletePlan) error {
	stats := plan.ObjectPaths
	if stats.LocalBaseIssues > 0 {
		return fmt.Errorf("本地存储根目录不可用：%d 个本地存储后端无法解析；"+
			"下一步：请检查挂载卷/卷名与 LOCAL_STORAGE_BASE_DIR，确认数据卷已挂载后重跑；停手报用户",
			stats.LocalBaseIssues)
	}
	if stats.WalkErrors > 0 {
		return fmt.Errorf("本地对象路径遍历失败 %d 处（权限或 Lstat/Walk 错误）；"+
			"下一步：请检查目录权限（chmod）与挂载卷/卷名后重跑；停手报用户", stats.WalkErrors)
	}
	if stats.InvalidPaths > 0 {
		summary := objectPathSpaceSummary(stats.Spaces,
			func(space spaceObjectStats) int64 { return space.InvalidPaths })
		return fmt.Errorf("存在非法对象路径 %d 条（空间 %s；路径越界/绝对路径/符号链接/"+
			"BackendID 不匹配/minio bucket 或前缀不匹配）；"+
			"下一步：按 dry-run 样例核对表名/记录 id/scheme 并修复后重跑；停手报用户",
			stats.InvalidPaths, summary)
	}
	if stats.Unrecognized > 0 {
		summary := objectPathSpaceSummary(stats.Spaces,
			func(space spaceObjectStats) int64 { return space.Unrecognized })
		return fmt.Errorf("存在未识别的对象路径 %d 条（空间 %s；未知 scheme 或旧绝对路径）；"+
			"下一步：按 dry-run 样例核对表名/记录 id/scheme 并修复后重跑；停手报用户",
			stats.Unrecognized, summary)
	}
	return nil
}
