package singletenant

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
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

const sha256EntryLimit = 100000

var sha256LinePattern = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(.+)$`)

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
	checkDir(report, "文件目录", filesDir, !env.StrictSnapshot, manifest.FilesEmpty)
	shaPath := resolvePath(manifestDir, manifest.SHA256Manifest)
	entries := checkSHA256(report, shaPath, dumpPath, globalsPath)
	if env.StrictSnapshot {
		checkSnapshotCoverage(report, manifestDir, filesDir, shaPath, entries)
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

func checkRegularFile(report *preflightReport, label, path string) {
	if path == "" {
		report.add(label, checkFail, "清单未提供路径")
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		report.add(label, checkFail, fmt.Sprintf("%s 不存在或不可读：%v", path, err))
		return
	}
	if info.IsDir() {
		report.add(label, checkFail, fmt.Sprintf("%s 是目录，期望文件", path))
		return
	}
	if info.Size() <= 0 {
		report.add(label, checkFail, fmt.Sprintf("%s 为空文件", path))
		return
	}
	file, err := os.Open(path)
	if err != nil {
		report.add(label, checkFail, fmt.Sprintf("%s 不可读：%v", path, err))
		return
	}
	defer func() { _ = file.Close() }()
	report.add(label, checkPass, fmt.Sprintf("%s（%d 字节）", path, info.Size()))
}

func checkDumpFile(report *preflightReport, path string) {
	if path == "" {
		report.add("DB dump", checkFail, "清单未提供路径")
		return
	}
	checkRegularFile(report, "DB dump", path)
	if err := validateDumpFormat(path); err != nil {
		report.add("DB dump 格式", checkFail, err.Error())
		return
	}
	report.add("DB dump 格式", checkPass, "PGDMP/tar/文本 SQL 可识别")
}

// validateDumpFormat 至少确认 dump 是 PGDMP、tar 或文本 SQL，而不是任意字节。
func validateDumpFormat(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开失败：%w", err)
	}
	defer func() { _ = file.Close() }()
	head := make([]byte, 512)
	n, _ := file.Read(head)
	head = head[:n]
	if bytes.HasPrefix(head, []byte("PGDMP")) {
		return nil
	}
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		return validateGzipDump(path)
	}
	if len(head) >= 262 && string(head[257:262]) == "ustar" {
		return validateTarDump(path)
	}
	if looksLikeSQL(head) {
		return nil
	}
	return fmt.Errorf("%s 不是 PGDMP、tar 或文本 SQL", path)
}

func validateGzipDump(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("gzip 解压失败：%w", err)
	}
	defer func() { _ = reader.Close() }()
	head := make([]byte, 512)
	n, _ := reader.Read(head)
	head = head[:n]
	if bytes.HasPrefix(head, []byte("PGDMP")) || looksLikeSQL(head) {
		return nil
	}
	if len(head) >= 262 && string(head[257:262]) == "ustar" {
		return nil
	}
	return fmt.Errorf("%s 解压后既不是 PGDMP、tar 也不是文本 SQL", path)
}

func validateTarDump(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	reader := tar.NewReader(file)
	if _, err := reader.Next(); err != nil {
		return fmt.Errorf("tar 无可读条目：%w", err)
	}
	return nil
}

func looksLikeSQL(head []byte) bool {
	if len(head) == 0 || !utf8.Valid(head) || bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	trimmed := strings.TrimSpace(string(head))
	if trimmed == "" {
		return false
	}
	for _, prefix := range []string{"--", "SET ", "CREATE ", "COPY ", "SELECT ", "INSERT ", "\\"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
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
	created := strings.TrimSpace(manifest.CreatedAt)
	switch {
	case created == "":
		status := checkWarn
		if env.StrictSnapshot {
			status = checkFail
		}
		report.add("快照时间", status, "清单未提供 created_at（拍摄时间）")
	case parsedTimeError(created) != nil:
		status := checkWarn
		if env.StrictSnapshot {
			status = checkFail
		}
		report.add("快照时间", status, "created_at 不是 RFC3339 时间："+created)
	default:
		report.add("快照时间", checkPass, created)
	}
	if !env.StrictSnapshot || env.Dialect != DialectPostgres || env.DB == nil {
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

// checkSnapshotCoverage 在严格模式要求快照目录内每个文件都出现在 SHA256 清单里，
// 而不只是 dump/globals；否则文件目录可能被替换/漏备份而门禁仍 PASS。
func checkSnapshotCoverage(
	report *preflightReport, manifestDir, filesDir, shaPath string, entries []sha256Entry,
) {
	if len(entries) == 0 {
		return
	}
	listed := map[string]bool{}
	for _, entry := range entries {
		listed[filepath.ToSlash(filepath.Clean(entry.name))] = true
	}
	skip := map[string]bool{
		filepath.Clean(shaPath): true,
		filepath.Join(manifestDir, "manifest.json"): true,
		filepath.Join(manifestDir, "snapshot.json"): true,
	}
	var missing []string
	walkErr := filepath.WalkDir(manifestDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || skip[filepath.Clean(path)] {
			return nil
		}
		rel, relErr := filepath.Rel(manifestDir, path)
		if relErr != nil {
			return relErr
		}
		if !listed[filepath.ToSlash(rel)] {
			missing = append(missing, filepath.ToSlash(rel))
		}
		return nil
	})
	if walkErr != nil {
		report.add("SHA256 覆盖全部文件", checkFail, "遍历快照目录失败："+walkErr.Error())
		return
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		if len(missing) > 10 {
			missing = missing[:10]
		}
		report.add("SHA256 覆盖全部文件", checkFail,
			fmt.Sprintf("%d 个文件未列入 SHA256（示例：%s）", len(missing), strings.Join(missing, ", ")))
		return
	}
	report.add("SHA256 覆盖全部文件", checkPass, "快照目录内所有文件均在清单内")
}

// checkSHA256 重算清单内每个文件的 SHA256，并要求 dump/globals 出现在清单里。
func checkSHA256(
	report *preflightReport, path, dumpPath, globalsPath string,
) []sha256Entry {
	if path == "" {
		report.add("SHA256 清单", checkFail, "清单未提供路径")
		return nil
	}
	checkRegularFile(report, "SHA256 清单", path)
	entries, err := readSHA256Entries(path)
	if err != nil {
		report.add("SHA256 清单格式", checkFail, err.Error())
		return nil
	}
	if len(entries) == 0 {
		report.add("SHA256 清单格式", checkFail, "没有可识别的 sha256 行")
		return nil
	}
	report.add("SHA256 清单格式", checkPass, fmt.Sprintf("%d 行校验和", len(entries)))
	report.count("sha256_entries", int64(len(entries)))
	verifySHA256Entries(report, filepath.Dir(path), entries)
	requireInSHA256(report, entries, dumpPath, globalsPath)
	return entries
}

type sha256Entry struct {
	hash string
	name string
}

func readSHA256Entries(path string) ([]sha256Entry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var entries []sha256Entry
	for scanner.Scan() && len(entries) < sha256EntryLimit {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		match := sha256LinePattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		entries = append(entries, sha256Entry{hash: strings.ToLower(match[1]), name: match[2]})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取失败：%w", err)
	}
	return entries, nil
}

func verifySHA256Entries(report *preflightReport, baseDir string, entries []sha256Entry) {
	checked, missing, mismatched := 0, 0, 0
	for _, entry := range entries {
		target := resolvePath(baseDir, entry.name)
		actual, err := hashFile(target)
		if err != nil {
			missing++
			continue
		}
		if actual != entry.hash {
			mismatched++
			continue
		}
		checked++
	}
	status, detail := checkPass, fmt.Sprintf("重算 %d 个文件全部匹配", checked)
	if missing > 0 || mismatched > 0 {
		status = checkFail
		detail = fmt.Sprintf("匹配 %d，缺失 %d，哈希不符 %d", checked, missing, mismatched)
	}
	report.add("SHA256 重算", status, detail)
	report.count("sha256_verified", int64(checked))
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// requireInSHA256 要求 DB dump 与 globals 的 basename 出现在校验和清单里。
func requireInSHA256(report *preflightReport, entries []sha256Entry, paths ...string) {
	names := map[string]bool{}
	for _, entry := range entries {
		names[filepath.Base(filepath.Clean(entry.name))] = true
	}
	var missing []string
	for _, path := range paths {
		if path == "" {
			continue
		}
		if !names[filepath.Base(path)] {
			missing = append(missing, filepath.Base(path))
		}
	}
	if len(missing) > 0 {
		report.add("SHA256 覆盖", checkFail, "清单缺少："+strings.Join(missing, ", "))
		return
	}
	report.add("SHA256 覆盖", checkPass, "DB dump 与 globals 均在清单内")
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
