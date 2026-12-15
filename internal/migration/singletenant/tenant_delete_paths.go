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
	Unrecognized            int64
	ResourceRefs            int64
	WalkErrors              int64
	PathPrefixes            []string
	ActiveMissingTenants    map[uint64]int64
	Spaces                  []spaceObjectStats

	prefixSeen map[string]bool
}

// targetObjectRecord 是一条待删空间的 file_path/physical_path 记录。
type targetObjectRecord struct {
	Table   string
	ID      string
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
	stats := tenantObjectPathStats{
		prefixSeen:           map[string]bool{},
		ActiveMissingTenants: map[uint64]int64{},
	}
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			stats.Spaces = append(stats.Spaces, spaceObjectStats{
				TenantID:     target.ID,
				MarkerState:  objectsDoneMarkerStatus,
				MarkerDigest: plan.Digest,
				EnvStore:     target.EnvStore,
			})
			continue
		}
		refs, issues := checkLocalBases(target.Stores)
		stats.LocalBaseIssues += int64(issues)
		addLocalPathPrefixes(target.Stores, &stats)
		space := spaceObjectStats{
			TenantID:    target.ID,
			MinioStores: minioStoreViews(target.Stores),
			EnvStore:    target.EnvStore,
		}
		if target.ObjectsStarted {
			if err := fillSpaceMarkerState(env, target, plan.Digest, &space); err != nil {
				return err
			}
		}
		if len(refs) > 0 {
			addLocalDirStats(refs, target.ID, &space, &stats)
		}
		records, err := loadTargetObjectRecords(env, target.ID)
		if err != nil {
			return err
		}
		analyzeTargetRecords(records, target, refs, &space, &stats)
		if space.MarkerState != "" && space.LocalActiveMissing > 0 {
			space.ExemptedMissing = space.LocalActiveMissing
		}
		stats.Spaces = append(stats.Spaces, space)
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

// addLocalDirStats 统计 <base>/<tenant> 整段目录下的文件/目录数（不含兄弟目录）；
// 目录本身是符号链接计为非法，Lstat/Walk 非 NotExist 错误计入遍历失败（M4/M5）。
func addLocalDirStats(
	bases []localBaseRef, tenantID uint64,
	space *spaceObjectStats, stats *tenantObjectPathStats,
) {
	tenantSeg := strconv.FormatUint(tenantID, 10)
	for _, base := range bases {
		dir := filepath.Join(base.path, tenantSeg)
		info, err := os.Lstat(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				stats.WalkErrors++
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			stats.InvalidPaths++
			space.InvalidPaths++
			continue
		}
		walkErr := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				stats.WalkErrors++
				return nil
			}
			if entry.IsDir() {
				space.LocalDirs++
				stats.LocalDirs++
				return nil
			}
			space.LocalFiles++
			stats.LocalFiles++
			return nil
		})
		if walkErr != nil {
			stats.WalkErrors++
		}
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
		"SELECT CAST(id AS TEXT), COALESCE(CAST(%s AS TEXT), ''), "+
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
		if scanErr := rows.Scan(&record.ID, &record.Path, &deleted); scanErr != nil {
			return nil, fmt.Errorf("读取空间 %d 的 %s.%s 失败：%w", tenantID, table, column, scanErr)
		}
		record.Table = table
		record.Deleted = deleted != 0
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取空间 %d 的 %s.%s 失败：%w", tenantID, table, column, err)
	}
	return out, nil
}

// analyzeTargetRecords 按每条记录的 scheme 分派统计：先解包 storage://，再分派
// local/minio；空路径跳过；未知 scheme/旧绝对路径计未识别；minio 校验 bucket/store
// 与整段前缀；local 记录再做整段边界与存在性核对。
func analyzeTargetRecords(
	records []targetObjectRecord, target tenantDeleteTarget,
	refs []localBaseRef, space *spaceObjectStats, stats *tenantObjectPathStats,
) {
	storeConfigured := hasLocalStore(target.Stores)
	for _, record := range records {
		raw := strings.TrimSpace(record.Path)
		if raw == "" {
			stats.EmptyPath++
			continue
		}
		parsed := parseTargetObjectPath(raw)
		if parsed.Unrecognized {
			stats.Unrecognized++
			space.Unrecognized++
			space.UnrecognizedSamples = appendObjectPathSample(space.UnrecognizedSamples,
				newObjectPathSample(record, raw, rawPathScheme(raw)))
			continue
		}
		if parsed.BackendID != "" &&
			!hasStoreIDProvider(target.Stores, parsed.BackendID, parsed.Scheme) {
			markInvalidRecordPath(space, stats, record, raw, parsed.Scheme)
			continue
		}
		switch parsed.Scheme {
		case "resource":
			countResourceRef(space, stats)
		case "local":
			countLocalRecord(record.Deleted, space, stats)
			analyzeLocalObjectPath(record, parsed, target.ID, refs, storeConfigured, space, stats)
		case "minio":
			countMinioRecord(record.Deleted, space, stats)
			if !validateMinioRecord(parsed.Rest, target.ID, target.Stores, parsed.BackendID) {
				markInvalidRecordPath(space, stats, record, raw, parsed.Scheme)
			}
		}
	}
}

func countResourceRef(space *spaceObjectStats, stats *tenantObjectPathStats) {
	stats.ResourceRefs++
	space.ResourceRefs++
}

func hasLocalStore(stores []objectStoreConfig) bool {
	for _, store := range stores {
		if store.Provider == "local" {
			return true
		}
	}
	return false
}

func countLocalRecord(deleted bool, space *spaceObjectStats, stats *tenantObjectPathStats) {
	if deleted {
		stats.LocalSoftDeleted++
		space.LocalSoftDeleted++
		return
	}
	stats.LocalActive++
	space.LocalActive++
}

func countMinioRecord(deleted bool, space *spaceObjectStats, stats *tenantObjectPathStats) {
	space.MinioRecords++
	if deleted {
		stats.MinioSoftDeleted++
		return
	}
	stats.MinioActive++
}

// analyzeLocalObjectPath 校验 local:// 记录：拒绝绝对路径、.. 与越界，
// realpath 后必须落在 <base>/<tenant> 整段目录内；缺失按 active/软删分别计数。
func analyzeLocalObjectPath(
	record targetObjectRecord, parsed parsedTargetObjectPath, tenantID uint64,
	refs []localBaseRef, storeConfigured bool, space *spaceObjectStats,
	stats *tenantObjectPathStats,
) {
	if !storeConfigured || len(refs) == 0 {
		if !storeConfigured {
			markInvalidRecordPath(space, stats, record, record.Path, parsed.Scheme)
		}
		return
	}
	rel, ok := normalizeLocalRelative(parsed.Rest, tenantID)
	if !ok {
		markInvalidRecordPath(space, stats, record, record.Path, parsed.Scheme)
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
		recordLocalMissing(tenantID, record.Deleted, space, stats)
		return
	}
	markInvalidRecordPath(space, stats, record, record.Path, parsed.Scheme)
}

func recordLocalMissing(
	tenantID uint64, deleted bool, space *spaceObjectStats, stats *tenantObjectPathStats,
) {
	if deleted {
		stats.LocalSoftDeletedMissing++
		return
	}
	stats.LocalActiveMissing++
	space.LocalActiveMissing++
	stats.ActiveMissingTenants[tenantID]++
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

// fillSpaceMarkerState 读取本空间本指纹的 objects-started 标记并填 dry-run 状态（N-M4）。
func fillSpaceMarkerState(
	env *Env, target tenantDeleteTarget, digest string, space *spaceObjectStats,
) error {
	space.MarkerState = objectDeleteMarkerStatus
	space.MarkerDigest = digest
	rec, err := loadMarkerStep(env,
		objectDeleteMarkerStep(target.ID, digest), objectDeleteMarkerStatus)
	if err != nil {
		return err
	}
	if rec == nil {
		return nil
	}
	if meta, ok := parseObjectDeleteMarkerMeta(rec.Metadata); ok {
		space.MarkerLocalFiles = meta.LocalFiles
	}
	return nil
}
