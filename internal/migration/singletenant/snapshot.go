package singletenant

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SnapshotManifest 是快照清单的最小约定；字段都写绝对路径或相对清单的路径。
type SnapshotManifest struct {
	CreatedAt      string          `json:"created_at"`
	DBDump         string          `json:"db_dump"`
	Globals        string          `json:"globals"`
	FilesDir       string          `json:"files_dir"`
	SHA256Manifest string          `json:"sha256_manifest"`
	Vector         *SnapshotVector `json:"vector"`
}

// SnapshotVector 描述向量快照；postgres 驱动下向量在 DB dump 内，可留空。
type SnapshotVector struct {
	Driver      string   `json:"driver"`
	Directory   string   `json:"directory"`
	Collections []string `json:"collections"`
}

const sha256ManifestEntryLimit = 100000

var sha256LinePattern = regexp.MustCompile(`^[0-9a-fA-F]{64}\s+\*?.+$`)

// RunSnapshotCheck 校验快照文件/目录存在、可读、非空；不做备份本身。
// 支持目录自动识别（8084-2026-12-10 形态）或显式 JSON 清单。
func RunSnapshotCheck(ctx context.Context, env *Env) (StepResult, error) {
	if env.SnapshotPath == "" {
		return StepResult{}, fmt.Errorf("snapshot-check 需要 --snapshot <清单文件或目录>")
	}
	manifest, manifestDir, notes, err := loadSnapshot(env.SnapshotPath)
	if err != nil {
		return StepResult{}, err
	}
	report := &preflightReport{counts: map[string]int64{}}
	report.add("快照来源", checkPass, env.SnapshotPath)
	if manifest.CreatedAt != "" {
		report.add("快照时间", checkPass, manifest.CreatedAt)
	}
	checkFile(report, "DB dump", resolvePath(manifestDir, manifest.DBDump))
	checkDir(report, "文件目录", resolvePath(manifestDir, manifest.FilesDir))
	checkFile(report, "SHA256 清单", resolvePath(manifestDir, manifest.SHA256Manifest))
	if manifest.Globals == "" {
		report.add("globals", checkWarn, "未提供 globals 文件；如用 pg_dumpall 请补上")
	} else {
		checkFile(report, "globals", resolvePath(manifestDir, manifest.Globals))
	}
	if err := checkVectorSnapshot(ctx, report, manifest, manifestDir); err != nil {
		return StepResult{}, err
	}
	printChecks(env, "snapshot-check", report)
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

// autodetectSnapshot 识别常见的备份目录布局：
// db dump、globals、minio/files 目录、sha256 清单，以及可选的 qdrant 目录。
func autodetectSnapshot(dir string) *SnapshotManifest {
	manifest := &SnapshotManifest{
		DBDump: firstMatchNonGlobals(dir,
			"*.dump", "pg_dump*", "*.sql.gz", "*.tar", "*.tar.gz", "*.backup", "*.sql"),
		Globals:        firstMatch(dir, "globals*", "*globals*.sql"),
		SHA256Manifest: firstMatch(dir, "SHA256SUMS*", "*sha256*", "*.sha256", "*checksums*"),
		FilesDir:       firstExistingDir(dir, "minio", "files", "storage", "data"),
	}
	vectorDir := firstExistingDir(dir, "qdrant", "vectors", "vector-store")
	if vectorDir != "" {
		manifest.Vector = &SnapshotVector{Directory: filepath.Join(dir, vectorDir)}
	}
	return manifest
}

func firstMatch(dir string, patterns ...string) string {
	for _, pattern := range patterns {
		if match := firstPatternMatch(dir, pattern, false); match != "" {
			return match
		}
	}
	return ""
}

// firstMatchNonGlobals 为 DB dump 专用：排除 globals.sql，避免把全局对象 dump 当成整库快照。
func firstMatchNonGlobals(dir string, patterns ...string) string {
	for _, pattern := range patterns {
		if match := firstPatternMatch(dir, pattern, true); match != "" {
			return match
		}
	}
	return ""
}

func firstPatternMatch(dir, pattern string, skipGlobals bool) string {
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return ""
	}
	sort.Strings(matches)
	for _, match := range matches {
		if skipGlobals && strings.Contains(strings.ToLower(filepath.Base(match)), "globals") {
			continue
		}
		info, statErr := os.Stat(match)
		if statErr == nil && !info.IsDir() {
			return match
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

func checkFile(report *preflightReport, label, path string) {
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
	if _, err := readHead(path); err != nil {
		report.add(label, checkFail, fmt.Sprintf("%s 不可读：%v", path, err))
		return
	}
	report.add(label, checkPass, fmt.Sprintf("%s（%d 字节）", path, info.Size()))
	if label == "SHA256 清单" {
		checkSHA256Manifest(report, path)
	}
}

func checkDir(report *preflightReport, label, path string) {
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
		report.add(label, checkFail, fmt.Sprintf("%s 为空目录", path))
		return
	}
	report.add(label, checkPass, fmt.Sprintf("%s（%d 个顶层条目）", path, len(entries)))
	report.count(strings.ReplaceAll(label, " ", "_")+"_entries", int64(len(entries)))
}

func checkSHA256Manifest(report *preflightReport, path string) {
	file, err := os.Open(path)
	if err != nil {
		report.add("SHA256 清单格式", checkFail, err.Error())
		return
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	valid, lines := 0, 0
	for scanner.Scan() && lines < sha256ManifestEntryLimit {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		lines++
		if sha256LinePattern.MatchString(line) {
			valid++
		}
	}
	if err := scanner.Err(); err != nil {
		report.add("SHA256 清单格式", checkFail, fmt.Sprintf("读取失败：%v", err))
		return
	}
	if valid == 0 {
		report.add("SHA256 清单格式", checkFail,
			"没有可识别的 sha256 行（应为 64 位十六进制 + 文件名）")
		return
	}
	report.add("SHA256 清单格式", checkPass, fmt.Sprintf("%d 行有效校验和", valid))
	report.count("sha256_entries", int64(valid))
}

func checkVectorSnapshot(ctx context.Context, report *preflightReport,
	manifest *SnapshotManifest, manifestDir string,
) error {
	drivers := retrieveDrivers()
	if !drivers["qdrant"] {
		report.add("向量快照", checkPass, "向量存储在 DB dump 内（本环境未使用 Qdrant）")
		return nil
	}
	if manifest.Vector == nil || len(manifest.Vector.Collections) == 0 {
		report.add("向量快照", checkFail,
			"RETRIEVE_DRIVER 含 qdrant：清单必须列出 vector.collections 以做抽样检查")
		return nil
	}
	if manifest.Vector.Directory != "" {
		checkDir(report, "Qdrant 快照目录", resolvePath(manifestDir, manifest.Vector.Directory))
	}
	for _, collection := range manifest.Vector.Collections {
		info, err := sampleQdrantCollection(ctx, collection, 1)
		if err != nil {
			report.add("Qdrant 抽样 "+collection, checkFail, err.Error())
			continue
		}
		report.add("Qdrant 抽样 "+collection, checkPass,
			fmt.Sprintf("可读，抽样 %d 个点", info.SampledPoints))
	}
	return nil
}

func resolvePath(baseDir, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(baseDir, path)
}

func readHead(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	buf := make([]byte, 1)
	n, err := file.Read(buf)
	if err != nil && n == 0 {
		return nil, err
	}
	return buf[:n], nil
}

func printChecks(env *Env, title string, report *preflightReport) {
	env.Logf("== %s ==", title)
	for _, item := range report.items {
		env.Logf("[%s] %s：%s", item.status, item.name, item.detail)
	}
	for _, key := range sortedKeys(report.counts) {
		env.Logf("  [count] %s=%d", key, report.counts[key])
	}
}
