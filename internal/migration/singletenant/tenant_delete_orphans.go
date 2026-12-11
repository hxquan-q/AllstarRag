package singletenant

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/minio/minio-go/v7"

	"github.com/Tencent/WeKnora/internal/types"
)

// t18OrphanObjectSources 是收集 10024 对象引用时的已知路径列（T16-notes §6.1）。
var t18OrphanObjectSources = []struct {
	table  string
	column string
}{
	{"knowledges", "file_path"},
	{"resources", "physical_path"},
	{"chunk_images", "url"},
	{"chunk_images", "original_url"},
	{"chunks", "image_info"},
	{"chunks", "content"},
	{"wiki_pages", "content"},
	{"wiki_pages", "summary"},
	{"wiki_page_revisions", "content"},
	{"custom_agents", "config"},
	{"knowledge_bases", "wiki_config"},
	{"knowledge_bases", "extract_config"},
}

// checkT18OrphanObjects 报告 10024 前缀下未被 DB 引用的对象数（只 WARN，不删除）。
// 这是 T16 遗留的孤儿对象；人工确认后再清理，T18 不自动删。
func checkT18OrphanObjects(ctx context.Context, env *Env, report *preflightReport) {
	stores, notes, err := resolveVerifyObjectStores(env)
	if err != nil || len(stores) == 0 {
		report.add("T18 10024 孤儿对象", checkWarn, "无法解析 10024 存储后端，跳过孤儿对象检测")
		return
	}
	for _, note := range notes {
		report.add("T18 10024 孤儿对象", checkWarn, note)
	}
	referenced, err := collectProtectedObjectRefs(env)
	if err != nil {
		report.add("T18 10024 孤儿对象", checkWarn, "收集 DB 引用失败："+err.Error())
		return
	}
	orphans, err := listOrphanObjectKeys(ctx, stores, referenced)
	if err != nil {
		report.add("T18 10024 孤儿对象", checkWarn, "列举对象失败："+err.Error())
		return
	}
	report.count("t18_orphan_objects_10024", int64(orphans))
	detail := fmt.Sprintf("10024 前缀下未被 DB 引用的对象 %d 个（WARN，不自动删除）", orphans)
	if orphans > 0 {
		detail += "；人工确认后再清理"
	}
	report.add("T18 10024 孤儿对象", checkWarn, detail)
}

// collectProtectedObjectRefs 收集 10000/10024 行里引用的对象 key 集合。
func collectProtectedObjectRefs(env *Env) (map[string]bool, error) {
	refs := map[string]bool{}
	for _, source := range t18OrphanObjectSources {
		ready, err := tableReady(env, source.table, source.column, "tenant_id")
		if err != nil {
			return nil, err
		}
		if !ready {
			return nil, fmt.Errorf("缺少表/列 %s.%s，无法收集 10024 对象引用；"+
				"preflight 要求 schema 已到预期版本", source.table, source.column)
		}
		values, err := scanProtectedValues(env, source.table, source.column)
		if err != nil {
			return nil, err
		}
		addNormalizedObjectKeys(refs, values)
	}
	if err := collectMessageObjectRefs(env, refs); err != nil {
		return nil, err
	}
	return refs, nil
}

func scanProtectedValues(env *Env, table, column string) ([]string, error) {
	// jsonb 列不能直接 LIKE（PG 报 operator does not exist: jsonb ~~ unknown），
	// SELECT 与 WHERE 都先转成文本。
	query := fmt.Sprintf("SELECT CAST(%s AS TEXT) FROM %s WHERE tenant_id IN ? AND CAST(%s AS TEXT) LIKE ?",
		quoteIdentifier(env, column), quoteIdentifier(env, table), quoteIdentifier(env, column))
	var values []string
	if err := env.DB.Raw(query, ProtectedTenantIDs, "%10024%").
		Scan(&values).Error; err != nil {
		return nil, fmt.Errorf("读取 %s.%s 失败：%w", table, column, err)
	}
	return values, nil
}

func collectMessageObjectRefs(env *Env, refs map[string]bool) error {
	ready, err := tableReady(env, "messages", "session_id", "content")
	if err != nil || !ready {
		return err
	}
	sessionsReady, err := tableReady(env, "sessions", "id", "tenant_id")
	if err != nil || !sessionsReady {
		return err
	}
	var values []string
	query := `SELECT CAST(m.content AS TEXT) FROM messages m
        JOIN sessions s ON s.id = m.session_id
        WHERE s.tenant_id IN ? AND m.content LIKE ?`
	if err := env.DB.Raw(query, ProtectedTenantIDs, "%10024%").Scan(&values).Error; err != nil {
		return fmt.Errorf("读取 messages.content 失败：%w", err)
	}
	addNormalizedObjectKeys(refs, values)
	return nil
}

func addNormalizedObjectKeys(refs map[string]bool, values []string) {
	for _, value := range values {
		for _, token := range ExtractTenantPaths(value, ProtectedTenantIDMain) {
			if key := normalizeObjectKey(token); key != "" {
				refs[key] = true
			}
		}
	}
}

// normalizeObjectKey 把 provider:// 路径归一化成对象 key；无法识别时返回空。
func normalizeObjectKey(token string) string {
	token = strings.TrimSpace(token)
	if _, inner, ok := types.ParseStorageBackendPath(token); ok {
		token = inner
	}
	token = strings.SplitN(token, "?", 2)[0]
	switch {
	case strings.HasPrefix(token, "local://"):
		token = strings.TrimPrefix(token, "local://")
	case strings.HasPrefix(token, "minio://"):
		rest := strings.TrimPrefix(token, "minio://")
		_, key, ok := strings.Cut(rest, "/")
		if !ok {
			return ""
		}
		token = key
	default:
		// 对象列举返回的是裸 key（如 "10024/kb/file.txt"），没有 provider scheme；
		// 其他未知 scheme 仍然忽略。
		if strings.Contains(token, "://") {
			return ""
		}
	}
	return strings.TrimPrefix(filepath.ToSlash(token), "./")
}

// listOrphanObjectKeys 列举 10024 前缀对象并与 DB 引用集合求差。
func listOrphanObjectKeys(
	ctx context.Context, stores []objectStoreConfig, referenced map[string]bool,
) (int, error) {
	orphans := 0
	for _, store := range stores {
		var keys []string
		var err error
		switch store.Provider {
		case "local":
			keys, err = listLocalObjectKeys(filepath.Join(store.LocalBase, "10024"))
		case "minio":
			keys, err = listMinioObjectKeys(ctx, store)
		default:
			continue
		}
		if err != nil {
			return orphans, err
		}
		for _, key := range keys {
			if !hasTenantSegment(key, ProtectedTenantIDMain) {
				continue
			}
			if !referenced[normalizeObjectKey(key)] {
				orphans++
			}
		}
	}
	return orphans, nil
}

func listLocalObjectKeys(root string) ([]string, error) {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	}
	var keys []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(filepath.Dir(root), path)
		if relErr != nil {
			return relErr
		}
		keys = append(keys, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

func listMinioObjectKeys(
	ctx context.Context, store objectStoreConfig,
) ([]string, error) {
	client, err := newPurgeMinioClient(store)
	if err != nil {
		return nil, err
	}
	var keys []string
	objects := client.ListObjects(ctx, store.Bucket, minio.ListObjectsOptions{
		Prefix: "10024/", Recursive: true,
	})
	for object := range objects {
		if object.Err != nil {
			if isMinioNoSuchBucket(object.Err) {
				return nil, nil
			}
			return nil, fmt.Errorf("列举 10024 对象失败：%w", object.Err)
		}
		keys = append(keys, object.Key)
	}
	sort.Strings(keys)
	return keys, nil
}
