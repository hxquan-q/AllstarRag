package singletenant

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const sha256EntryLimit = 100000

var sha256LinePattern = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(.+)$`)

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
	for scanner.Scan() {
		if len(entries) >= sha256EntryLimit {
			return nil, fmt.Errorf("SHA256 清单超过 %d 行上限；拒绝静默截断", sha256EntryLimit)
		}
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

// checkSnapshotCoverage 在严格模式要求快照目录内每个文件都出现在 SHA256 清单里，
// 而不只是 dump/globals；否则文件目录可能被替换/漏备份而门禁仍 PASS。
func checkSnapshotCoverage(
	report *preflightReport, manifestDir, shaPath string, entries []sha256Entry,
) {
	if len(entries) == 0 {
		return
	}
	listed := map[string]bool{}
	for _, entry := range entries {
		listed[filepath.ToSlash(filepath.Clean(entry.name))] = true
	}
	skip := map[string]bool{
		filepath.Clean(shaPath):                     true,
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
