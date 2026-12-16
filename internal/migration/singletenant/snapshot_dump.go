package singletenant

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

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
