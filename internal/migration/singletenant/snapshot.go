package singletenant

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SnapshotManifest 是快照清单的最小约定；相对路径按清单所在目录解析。
type SnapshotManifest struct {
	CreatedAt      string          `json:"created_at"`
	DBName         string          `json:"db_name"`
	SystemID       string          `json:"system_identifier"`
	FilesEmpty     bool            `json:"files_empty"`
	DBDump         string          `json:"db_dump"`
	Globals        string          `json:"globals"`
	FilesDir       string          `json:"files_dir"`
	SHA256Manifest string          `json:"sha256_manifest"`
	Vector         *SnapshotVector `json:"vector"`
}

// SnapshotVector 描述 Qdrant 离线快照目录；在线查询留给 T19 恢复演练。
type SnapshotVector struct {
	Directory   string   `json:"directory"`
	Collections []string `json:"collections"`
}

// RunSnapshotCheck 校验快照文件/目录存在、可读、非空、SHA256 可重算；
// 不做备份本身，也不连接线上 Qdrant（离线快照无法直接查询）。
func RunSnapshotCheck(_ context.Context, env *Env) (StepResult, error) {
	if env.SnapshotPath == "" {
		return StepResult{}, fmt.Errorf("snapshot-check 需要 --snapshot <清单文件或目录>")
	}
	manifest, manifestDir, notes, err := loadSnapshot(env.SnapshotPath)
	if err != nil {
		return StepResult{}, err
	}
	report := &preflightReport{counts: map[string]int64{}}
	report.add("快照来源", checkPass, env.SnapshotPath)
	checkSnapshotIdentity(report, env, manifest)
	dumpPath := resolvePath(manifestDir, manifest.DBDump)
	globalsPath := resolvePath(manifestDir, manifest.Globals)
	checkDumpFile(report, dumpPath)
	if globalsPath == "" {
		report.add("globals", checkWarn, "未提供 globals 文件；如用 pg_dumpall 请补上")
	} else {
		checkRegularFile(report, "globals", globalsPath)
	}
	filesDir := resolvePath(manifestDir, manifest.FilesDir)
	// 空文件目录必须显式声明的严格口径同样只对生产 PG 目标生效。
	allowEmptyFiles := !env.StrictSnapshot || env.Dialect != DialectPostgres
	checkDir(report, "文件目录", filesDir, allowEmptyFiles, manifest.FilesEmpty)
	shaPath := resolvePath(manifestDir, manifest.SHA256Manifest)
	entries := checkSHA256(report, shaPath, dumpPath, globalsPath)
	if env.StrictSnapshot {
		checkSnapshotCoverage(report, manifestDir, shaPath, entries)
	}
	checkVectorSnapshot(report, manifest, manifestDir)
	printReport(env, "snapshot-check", report)
	if report.failures() > 0 {
		return StepResult{}, fmt.Errorf("snapshot-check 有 %d 项失败；快照不可用于迁移", report.failures())
	}
	notes = append(notes, "snapshot-check 通过")
	return StepResult{Counts: report.counts, Notes: notes}, nil
}

// loadSnapshot 把 --snapshot 解释为清单 JSON 或快照目录，返回归一化清单。
func loadSnapshot(path string) (*SnapshotManifest, string, []string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", nil, fmt.Errorf("快照路径不可用：%w", err)
	}
	if !info.IsDir() {
		manifest, err := readSnapshotManifest(path)
		return manifest, filepath.Dir(path), nil, err
	}
	manifestPath := findManifestFile(path)
	if manifestPath != "" {
		manifest, err := readSnapshotManifest(manifestPath)
		return manifest, filepath.Dir(manifestPath), nil, err
	}
	manifest := autodetectSnapshot(path)
	return manifest, path, []string{"未发现 manifest.json，按目录内容自动识别"}, nil
}

func findManifestFile(dir string) string {
	for _, name := range []string{"manifest.json", "snapshot.json"} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func readSnapshotManifest(path string) (*SnapshotManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取快照清单失败：%w", err)
	}
	var manifest SnapshotManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("解析快照清单 %s 失败：%w", path, err)
	}
	return &manifest, nil
}

// autodetectSnapshot 识别常见备份布局，并下探 db/ 子目录。
func autodetectSnapshot(dir string) *SnapshotManifest {
	dumpPatterns := []string{"*.dump", "pg_dump*", "*.sql.gz", "*.tar", "*.tar.gz", "*.backup", "*.sql"}
	globalsPatterns := []string{"globals*", "*globals*.sql"}
	shaPatterns := []string{"SHA256SUMS*", "*sha256*", "*.sha256", "*checksums*"}
	manifest := &SnapshotManifest{
		DBDump:         firstInDirs(dir, true, dumpPatterns...),
		Globals:        firstInDirs(dir, false, globalsPatterns...),
		SHA256Manifest: firstInDirs(dir, false, shaPatterns...),
		FilesDir:       firstExistingDir(dir, "minio", "files", "storage", "data"),
	}
	if vectorDir := firstExistingDir(dir, "qdrant", "vectors", "vector-store"); vectorDir != "" {
		manifest.Vector = &SnapshotVector{Directory: vectorDir}
	}
	return manifest
}

// firstInDirs 先在快照根目录找，再下探 db/；skipGlobals 用于 DB dump。
func firstInDirs(dir string, skipGlobals bool, patterns ...string) string {
	for _, sub := range []string{"", "db"} {
		base := dir
		if sub != "" {
			base = filepath.Join(dir, sub)
		}
		if match := firstMatch(base, skipGlobals, patterns...); match != "" {
			return match
		}
	}
	return ""
}

func firstMatch(dir string, skipGlobals bool, patterns ...string) string {
	for _, pattern := range patterns {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, match := range matches {
			if skipGlobals && strings.Contains(strings.ToLower(filepath.Base(match)), "globals") {
				continue
			}
			if info, statErr := os.Stat(match); statErr == nil && !info.IsDir() {
				return match
			}
		}
	}
	return ""
}

func firstExistingDir(dir string, names ...string) string {
	for _, name := range names {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}

func checkDir(report *preflightReport, label, path string, allowEmpty, declaredEmpty bool) {
	if path == "" {
		report.add(label, checkFail, "清单未提供路径")
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		report.add(label, checkFail, fmt.Sprintf("%s 不存在或不可读：%v", path, err))
		return
	}
	if !info.IsDir() {
		report.add(label, checkFail, fmt.Sprintf("%s 不是目录", path))
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		report.add(label, checkFail, fmt.Sprintf("%s 不可读：%v", path, err))
		return
	}
	if len(entries) == 0 {
		if declaredEmpty {
			report.add(label, checkPass, fmt.Sprintf("%s（空目录，清单已声明 files_empty）", path))
			return
		}
		if !allowEmpty {
			report.add(label, checkFail,
				fmt.Sprintf("%s 为空目录；如确无文件，请在清单声明 \"files_empty\": true", path))
			return
		}
	}
	status := checkPass
	if len(entries) == 0 {
		status = checkWarn
	}
	report.add(label, status, fmt.Sprintf("%s（%d 个顶层条目）", path, len(entries)))
	report.count(strings.ReplaceAll(label, " ", "_")+"_entries", int64(len(entries)))
}

// checkSnapshotIdentity 校验快照的拍摄时间与所属数据库身份（INV-5）。
// 严格模式（删除门禁）要求时间可解析；PG 环境还要求 dbname/system_identifier
// 与当前连接一致，避免拿错库的快照当回滚点。
func checkSnapshotIdentity(report *preflightReport, env *Env, manifest *SnapshotManifest) {
	// 严格身份核对只对生产目标（PG）生效；SQLite 是 Lite/测试环境，没有
	// pg_control_system，无法核对库身份，按 WARN 处理。
	strictIdentity := env.StrictSnapshot && env.Dialect == DialectPostgres
	created := strings.TrimSpace(manifest.CreatedAt)
	switch {
	case created == "":
		status := checkWarn
		if strictIdentity {
			status = checkFail
		}
		report.add("快照时间", status, "清单未提供 created_at（拍摄时间）")
	case parsedTimeError(created) != nil:
		status := checkWarn
		if strictIdentity {
			status = checkFail
		}
		report.add("快照时间", status, "created_at 不是 RFC3339 时间："+created)
	default:
		report.add("快照时间", checkPass, created)
	}
	if !strictIdentity || env.DB == nil {
		return
	}
	var dbName string
	if err := env.DB.Raw("SELECT current_database()").Scan(&dbName).Error; err != nil {
		report.add("快照库身份", checkFail, "读取 current_database() 失败："+err.Error())
		return
	}
	var systemID string
	if err := env.DB.Raw("SELECT system_identifier FROM pg_control_system()").Scan(&systemID).Error; err != nil {
		report.add("快照库身份", checkFail, "读取 system_identifier 失败："+err.Error())
		return
	}
	if strings.TrimSpace(manifest.DBName) == "" || strings.TrimSpace(manifest.SystemID) == "" {
		report.add("快照库身份", checkFail,
			"清单必须记录 db_name 与 system_identifier，才能确认快照属于当前库")
		return
	}
	if manifest.DBName != dbName || strings.TrimSpace(manifest.SystemID) != strings.TrimSpace(systemID) {
		report.add("快照库身份", checkFail, "清单的 db_name/system_identifier 与当前连接不一致")
		return
	}
	report.add("快照库身份", checkPass, dbName+"@"+systemID)
}

func parsedTimeError(value string) error {
	_, err := time.Parse(time.RFC3339, value)
	return err
}

func checkVectorSnapshot(report *preflightReport, manifest *SnapshotManifest, manifestDir string) {
	if !retrieveDrivers()["qdrant"] {
		report.add("向量快照", checkPass, "向量存储在 DB dump 内（本环境未使用 Qdrant）")
		return
	}
	if manifest.Vector == nil || manifest.Vector.Directory == "" {
		report.add("向量快照", checkFail,
			"RETRIEVE_DRIVER 含 qdrant：清单必须提供 vector.directory（离线快照文件）")
		return
	}
	checkDir(report, "Qdrant 快照目录", resolvePath(manifestDir, manifest.Vector.Directory), false, false)
	detail := "离线快照只校验文件完整性与清单；在线查询留给 T19 恢复演练"
	if len(manifest.Vector.Collections) > 0 {
		detail += "；清单 collection：" + strings.Join(manifest.Vector.Collections, ", ")
	}
	report.add("Qdrant 抽样", checkWarn, detail)
}

func resolvePath(baseDir, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(baseDir, path)
}
