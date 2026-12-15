package singletenant

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// tenantObjectPathStats 是 delete-tenants 对象路径的只读分析结果：
// 按存储类型 × 是否软删分组计数，并记录本地整段目录的边界校验与抽样核对。
// 所有计数都不打印完整本地根路径，避免泄露宿主目录。
type tenantObjectPathStats struct {
	LocalActive             int64
	LocalSoftDeleted        int64
	MinioActive             int64
	MinioSoftDeleted        int64
	EmptyPath               int64
	LocalActiveMissing      int64
	LocalSoftDeletedMissing int64
	LocalFiles              int64
	LocalDirs               int64
	LocalBaseOK             int64
	LocalBaseIssues         int64
	SampleChecked           int64
	InvalidPaths            int64
	PathPrefixes            []string

	prefixSeen map[string]bool
}

// targetObjectRecord 是一条待删空间的 file_path/physical_path 记录。
type targetObjectRecord struct {
	Path    string
	Deleted bool
}

// localBaseRef 是解析后的本地存储根目录（real 为 EvalSymlinks 结果）。
type localBaseRef struct {
	path string
	real string
}

// analyzeTenantObjectPaths 扫描全部待删空间记录与本地目录，填充 plan.ObjectPaths。
func analyzeTenantObjectPaths(env *Env, plan *tenantDeletePlan) error {
	stats := tenantObjectPathStats{prefixSeen: map[string]bool{}}
	for _, target := range plan.Targets {
		refs, issues := checkLocalBases(target.Stores)
		stats.LocalBaseIssues += int64(issues)
		addLocalPathPrefixes(target.Stores, &stats)
		if len(refs) > 0 {
			addLocalDirStats(refs, target.ID, &stats)
		}
		records, err := loadTargetObjectRecords(env, target.ID)
		if err != nil {
			return err
		}
		analyzeTargetRecords(records, target, refs, &stats)
	}
	if stats.LocalBaseIssues == 0 {
		stats.LocalBaseOK = 1
	}
	plan.ObjectPaths = stats
	return nil
}

// checkLocalBases 解析并校验本地存储根目录；缺失/不可用的数量作为问题数返回。
func checkLocalBases(stores []objectStoreConfig) ([]localBaseRef, int) {
	seen := map[string]bool{}
	var refs []localBaseRef
	issues := 0
	for _, store := range stores {
		if store.Provider != "local" || store.LocalBase == "" || seen[store.LocalBase] {
			continue
		}
		seen[store.LocalBase] = true
		info, err := os.Stat(store.LocalBase)
		if err != nil || !info.IsDir() {
			issues++
			continue
		}
		resolved, err := filepath.EvalSymlinks(store.LocalBase)
		if err != nil {
			issues++
			continue
		}
		refs = append(refs, localBaseRef{path: store.LocalBase, real: resolved})
	}
	return refs, issues
}

func addLocalPathPrefixes(stores []objectStoreConfig, stats *tenantObjectPathStats) {
	for _, store := range stores {
		if store.Provider != "local" {
			continue
		}
		prefix := strings.TrimSpace(store.PathPrefix)
		if stats.prefixSeen[prefix] {
			continue
		}
		stats.prefixSeen[prefix] = true
		stats.PathPrefixes = append(stats.PathPrefixes, prefix)
	}
}

// addLocalDirStats 统计 <base>/<tenant> 整段目录下的文件/目录数（不含兄弟目录）。
func addLocalDirStats(bases []localBaseRef, tenantID uint64, stats *tenantObjectPathStats) {
	tenantSeg := strconv.FormatUint(tenantID, 10)
	for _, base := range bases {
		dir := filepath.Join(base.path, tenantSeg)
		if _, err := os.Lstat(dir); err != nil {
			continue
		}
		_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if entry.IsDir() {
				stats.LocalDirs++
				return nil
			}
			stats.LocalFiles++
			return nil
		})
	}
}

// loadTargetObjectRecords 读取 knowledges.file_path 与 resources.physical_path
// （含软删行），供 dry-run 分组与边界分析使用。
func loadTargetObjectRecords(env *Env, tenantID uint64) ([]targetObjectRecord, error) {
	var records []targetObjectRecord
	specs := []struct {
		table  string
		column string
	}{
		{"knowledges", "file_path"},
		{"resources", "physical_path"},
	}
	for _, spec := range specs {
		ready, err := tableReady(env, spec.table, "tenant_id", spec.column, "deleted_at")
		if err != nil {
			return nil, err
		}
		if !ready {
			continue
		}
		loaded, err := loadPathRecords(env, spec.table, spec.column, tenantID)
		if err != nil {
			return nil, err
		}
		records = append(records, loaded...)
	}
	return records, nil
}

func loadPathRecords(
	env *Env, table, column string, tenantID uint64,
) ([]targetObjectRecord, error) {
	query := fmt.Sprintf(
		"SELECT COALESCE(CAST(%s AS TEXT), ''), "+
			"CASE WHEN deleted_at IS NULL THEN 0 ELSE 1 END FROM %s WHERE tenant_id = ?",
		quoteIdentifier(env, column), quoteIdentifier(env, table))
	rows, err := env.DB.Raw(query, tenantID).Rows()
	if err != nil {
		return nil, fmt.Errorf("读取空间 %d 的 %s.%s 失败：%w", tenantID, table, column, err)
	}
	defer func() { _ = rows.Close() }()
	var out []targetObjectRecord
	for rows.Next() {
		var record targetObjectRecord
		var deleted int
		if scanErr := rows.Scan(&record.Path, &deleted); scanErr != nil {
			return nil, fmt.Errorf("读取空间 %d 的 %s.%s 失败：%w", tenantID, table, column, scanErr)
		}
		record.Deleted = deleted != 0
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取空间 %d 的 %s.%s 失败：%w", tenantID, table, column, err)
	}
	return out, nil
}

// analyzeTargetRecords 按每条记录的 scheme 分派统计：local/minio 分组，
// 空路径跳过；local 记录再做整段边界与存在性核对。
func analyzeTargetRecords(
	records []targetObjectRecord, target tenantDeleteTarget,
	refs []localBaseRef, stats *tenantObjectPathStats,
) {
	storeConfigured := hasLocalStore(target.Stores)
	for _, record := range records {
		raw := strings.TrimSpace(record.Path)
		if raw == "" {
			stats.EmptyPath++
			continue
		}
		scheme, rest := splitObjectScheme(raw)
		switch scheme {
		case "local":
			countLocalRecord(record.Deleted, stats)
			analyzeLocalObjectPath(rest, target.ID, refs, storeConfigured, record.Deleted, stats)
		case "minio":
			countMinioRecord(record.Deleted, stats)
		}
	}
}

func hasLocalStore(stores []objectStoreConfig) bool {
	for _, store := range stores {
		if store.Provider == "local" {
			return true
		}
	}
	return false
}

func splitObjectScheme(raw string) (string, string) {
	index := strings.Index(raw, "://")
	if index <= 0 {
		return "", raw
	}
	return strings.ToLower(strings.TrimSpace(raw[:index])), raw[index+3:]
}

func objectPathScheme(raw string) string {
	scheme, _ := splitObjectScheme(strings.TrimSpace(raw))
	return scheme
}

func countLocalRecord(deleted bool, stats *tenantObjectPathStats) {
	if deleted {
		stats.LocalSoftDeleted++
		return
	}
	stats.LocalActive++
}

func countMinioRecord(deleted bool, stats *tenantObjectPathStats) {
	if deleted {
		stats.MinioSoftDeleted++
		return
	}
	stats.MinioActive++
}

// analyzeLocalObjectPath 校验 local:// 记录：拒绝绝对路径、.. 与越界，
// realpath 后必须落在 <base>/<tenant> 整段目录内；缺失按 active/软删分别计数。
func analyzeLocalObjectPath(
	rest string, tenantID uint64, refs []localBaseRef,
	storeConfigured bool, deleted bool, stats *tenantObjectPathStats,
) {
	if !storeConfigured || len(refs) == 0 {
		if !storeConfigured {
			stats.InvalidPaths++
		}
		return
	}
	rel, ok := normalizeLocalRelative(rest, tenantID)
	if !ok {
		stats.InvalidPaths++
		return
	}
	tenantSeg := strconv.FormatUint(tenantID, 10)
	anyValid := false
	for _, base := range refs {
		exists, invalid := evaluateLocalObjectPath(base, rel, tenantSeg)
		if invalid {
			continue
		}
		anyValid = true
		if exists {
			stats.SampleChecked++
			return
		}
	}
	stats.SampleChecked++
	if anyValid {
		recordLocalMissing(deleted, stats)
		return
	}
	stats.InvalidPaths++
}

func recordLocalMissing(deleted bool, stats *tenantObjectPathStats) {
	if deleted {
		stats.LocalSoftDeletedMissing++
		return
	}
	stats.LocalActiveMissing++
}

// normalizeLocalRelative 把 local:// 后的相对路径规范化，并要求落在租户整段目录下。
func normalizeLocalRelative(rest string, tenantID uint64) (string, bool) {
	rel := strings.ReplaceAll(strings.TrimSpace(rest), "\\", "/")
	if rel == "" || strings.HasPrefix(rel, "/") || path.IsAbs(rel) {
		return "", false
	}
	for _, segment := range strings.Split(rel, "/") {
		if segment == ".." {
			return "", false
		}
	}
	clean := path.Clean(rel)
	tenantSeg := strconv.FormatUint(tenantID, 10)
	if clean != tenantSeg && !strings.HasPrefix(clean, tenantSeg+"/") {
		return "", false
	}
	return clean, true
}

// evaluateLocalObjectPath 对单个本地根目录做 lexical + realpath 边界校验。
// 返回 exists 与 invalid；父目录符号链接逃出本地根目录也视为越界。
func evaluateLocalObjectPath(base localBaseRef, rel, tenantSeg string) (bool, bool) {
	full := filepath.Join(base.path, filepath.FromSlash(rel))
	tenantRoot := filepath.Join(base.path, tenantSeg)
	if !pathWithinDir(tenantRoot, full) {
		return false, true
	}
	tenantRootReal := filepath.Join(base.real, tenantSeg)
	parentReal, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		if os.IsNotExist(err) {
			return false, false
		}
		return false, true
	}
	if !pathWithinDir(tenantRootReal, parentReal) {
		return true, true
	}
	if _, err := os.Lstat(full); err != nil {
		if os.IsNotExist(err) {
			return false, false
		}
		return false, true
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return true, true
	}
	if !pathWithinDir(tenantRootReal, resolved) {
		return true, true
	}
	return true, false
}

func pathWithinDir(root, candidate string) bool {
	return candidate == root || strings.HasPrefix(candidate, root+string(filepath.Separator))
}

// gateTargetObjectPaths 是 apply 的对象路径门禁：本地根不可用、非法路径
// 都 fail-closed 拒绝删除。active 记录缺失由 dry-run gate 单独判定
// （部分失败重跑时文件可能已被上一轮清掉，需允许收敛）。
func gateTargetObjectPaths(plan *tenantDeletePlan) error {
	stats := plan.ObjectPaths
	if stats.LocalBaseIssues > 0 {
		return fmt.Errorf("本地存储根目录不可用：%d 个本地存储后端无法解析",
			stats.LocalBaseIssues)
	}
	if stats.InvalidPaths > 0 {
		return fmt.Errorf("存在非法本地存储路径 %d 条（路径越界/绝对路径/符号链接逃逸）",
			stats.InvalidPaths)
	}
	return nil
}

// gateDryRunActiveMissing 是 dry-run 的 fail-closed 判定：active 记录对应
// 文件缺失时 apply 将 FAIL，不提供仅提示或显式覆盖。
func gateDryRunActiveMissing(plan *tenantDeletePlan) error {
	missing := plan.ObjectPaths.LocalActiveMissing
	if missing > 0 {
		return fmt.Errorf("active 记录缺失 %d 条（对应文件不存在，fail-closed）", missing)
	}
	return nil
}

// notes 生成 dry-run 输出说明：按存储类型 × 软删分组、local base 解析结果与抽样核对，
// 不打印完整本地根路径。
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
			"[objects] 非法路径 %d 条（越界/绝对路径/符号链接逃逸）；apply 将拒绝",
			s.InvalidPaths),
	}
	if s.LocalBaseIssues > 0 {
		notes = append(notes, fmt.Sprintf(
			"[objects] 本地存储根目录不可用：%d 个本地存储后端", s.LocalBaseIssues))
	}
	return notes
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
}
