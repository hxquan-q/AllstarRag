package singletenant

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// PathReferenceColumn 是一列里仍带源空间路径前缀的数据统计。
type PathReferenceColumn struct {
	Table    string
	Column   string
	Total    int64
	Retained int64
}

// PathReferenceReport 是「仍引用某空间 tenant 前缀的路径数」扫描结果。
//
// Total 统计所有行；Retained 只统计不属于待删源空间的行（=不会被 T18 一起删除
// 的数据）。T16 verify 要求 Total 为 0；T18 删除 10022 前要求 Retained 为 0。
type PathReferenceReport struct {
	TenantID uint64
	Total    int64
	Retained int64
	Columns  []PathReferenceColumn
	Scanned  []string
	Skipped  []string
}

// pathReferenceExplicitColumns 补充列名不含 path/url 等关键字、但结构上可能
// 内嵌路径的 JSON/正文列。表或列不存在时跳过。
var pathReferenceExplicitColumns = [][2]string{
	{"knowledge_bases", "wiki_config"},
	{"knowledge_bases", "generated_profile"},
	{"knowledge_bases", "extract_config"},
	{"knowledge_bases", "storage_provider_config"},
	{"knowledge_bases", "cos_config"},
	{"knowledge_bases", "vlm_config"},
	{"knowledge_bases", "image_processing_config"},
	{"knowledge_bases", "indexing_strategy"},
	{"knowledges", "metadata"},
	{"knowledges", "custom_metadata"},
	{"knowledges", "last_faq_import_result"},
	{"chunks", "image_info"},
	{"chunks", "content"},
	{"chunks", "source_locators"},
	{"chunk_revisions", "content"},
	{"custom_agents", "config"},
	{"wiki_pages", "content"},
	{"wiki_pages", "summary"},
	{"wiki_page_revisions", "content"},
	{"tenant_skills", "bundle_ref"},
	{"tenants", "default_settings"},
	{"tenants", "chat_history_config"},
	{"automations", "instruction"},
	{"automations", "trigger_config"},
	{"automations", "limits"},
	{"automation_runs", "answer"},
	{"automation_runs", "usage"},
	{"notifications", "body"},
	{"memory_items", "content"},
	{"sessions", "agent_config"},
	{"sessions", "context_config"},
}

// pathReferenceParentScopedColumns 覆盖没有 tenant_id、靠父表判定归属的正文表。
// T18 删除前置必须覆盖这些表，否则会话正文/附件/图片里的旧路径会漏检。
var pathReferenceParentScopedColumns = []struct {
	child    string
	column   string
	parent   string
	childKey string
	parentID string
}{
	{"messages", "content", "sessions", "session_id", "id"},
	{"messages", "rendered_content", "sessions", "session_id", "id"},
	{"messages", "knowledge_references", "sessions", "session_id", "id"},
	{"messages", "agent_steps", "sessions", "session_id", "id"},
	{"messages", "mentioned_items", "sessions", "session_id", "id"},
	{"messages", "images", "sessions", "session_id", "id"},
	{"messages", "artifacts", "sessions", "session_id", "id"},
	{"messages", "execution_context", "sessions", "session_id", "id"},
}

// pathReferenceNamePattern 是动态发现路径/URL 列的列名启发式。
var pathReferenceNamePattern = regexp.MustCompile(
	`(?i)(path|url|uri|avatar|file|location|bundle_ref|image|attachment|link|icon|source)`)

// CountTenantPrefixReferences 扫描实际 schema 中所有可能带路径/URL 的列，
// 统计仍包含 tenantID 路径段的值。
//
// 该函数是 T16 verify 与 T18 删除前置的共用检查：T18 调用时传
// sourceTenants={10022,...} 并只要求 Retained==0。
func CountTenantPrefixReferences(
	ctx context.Context, env *Env, tenantID uint64, sourceTenants []uint64,
) (PathReferenceReport, error) {
	report := PathReferenceReport{TenantID: tenantID}
	if env.DB == nil {
		return report, fmt.Errorf("路径前缀扫描需要数据库连接")
	}
	candidates, skipped, err := pathReferenceColumns(env)
	if err != nil {
		return report, err
	}
	report.Skipped = skipped
	segment := tenantPathRegex(tenantID)
	seen := map[string]bool{}
	for _, candidate := range candidates {
		key := candidate.table + "." + candidate.column
		if seen[key] {
			continue
		}
		seen[key] = true
		columnReport, err := scanPathColumn(ctx, env, candidate, tenantID, segment, sourceTenants)
		if err != nil {
			return report, err
		}
		report.Scanned = append(report.Scanned, key)
		if columnReport.Total == 0 {
			continue
		}
		report.Columns = append(report.Columns, columnReport)
		report.Total += columnReport.Total
		report.Retained += columnReport.Retained
	}
	if err := scanParentScopedReferences(ctx, env, tenantID, segment, sourceTenants, &report); err != nil {
		return report, err
	}
	return report, nil
}

type pathColumn struct {
	table       string
	column      string
	ownerColumn string
}

// pathReferenceColumns 动态枚举带 tenant_id 的表（tenants 用 id 作为归属列），
// 再补充显式 JSON/正文列。数值/ID/时间列即便列名含 file/source 也不扫：
// file_size=10022 这类值会被误判成路径前缀（M4）。找不到任何列时返回 skipped。
func pathReferenceColumns(env *Env) ([]pathColumn, []string, error) {
	tables, err := tenantScopedTables(env)
	if err != nil {
		return nil, nil, err
	}
	tables = append(tables, "tenants")
	var out []pathColumn
	var skipped []string
	for _, table := range tables {
		columns, err := tableColumnInfo(env, table)
		if err != nil {
			return nil, nil, err
		}
		owner := "tenant_id"
		if table == "tenants" {
			owner = "id"
		}
		for _, column := range columns {
			if !pathReferenceNamePattern.MatchString(column.Name) || nonPathColumn(column) {
				continue
			}
			out = append(out, pathColumn{table: table, column: column.Name, ownerColumn: owner})
		}
	}
	for _, extra := range pathReferenceExplicitColumns {
		ok, err := tableHasColumn(env, extra[0], extra[1])
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			skipped = append(skipped, extra[0]+"."+extra[1]+"（列不存在）")
			continue
		}
		owner := "tenant_id"
		if extra[0] == "tenants" {
			owner = "id"
		}
		out = append(out, pathColumn{table: extra[0], column: extra[1], ownerColumn: owner})
	}
	return out, skipped, nil
}

type columnInfo struct {
	Name string `gorm:"column:name"`
	Typ  string `gorm:"column:typ"`
}

// nonPathColumn 排除数值/时间/ID 列：路径列不会是这些类型。
func nonPathColumn(column columnInfo) bool {
	lowerName := strings.ToLower(column.Name)
	for _, suffix := range []string{
		"_size", "_count", "_num", "_id", "_at", "_time", "_ms", "_bytes",
	} {
		if strings.HasSuffix(lowerName, suffix) {
			return true
		}
	}
	switch lowerName {
	case "size", "count", "id", "created_at", "updated_at", "deleted_at", "version":
		return true
	}
	lowerType := strings.ToLower(column.Typ)
	for _, numeric := range []string{
		"int", "serial", "numeric", "decimal", "real", "float", "double", "bool",
		"timestamp", "date", "time",
	} {
		if strings.Contains(lowerType, numeric) {
			return true
		}
	}
	return false
}

func tableColumnInfo(env *Env, table string) ([]columnInfo, error) {
	var columns []columnInfo
	if env.Dialect == DialectPostgres {
		err := env.DB.Raw(`SELECT column_name AS name, data_type AS typ
			FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = ?
			ORDER BY ordinal_position`, table).Scan(&columns).Error
		if err != nil {
			return nil, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
		}
		return columns, nil
	}
	if err := env.DB.Raw("SELECT name AS name, type AS typ FROM pragma_table_info(?)", table).
		Scan(&columns).Error; err != nil {
		return nil, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
	}
	return columns, nil
}

func scanPathColumn(
	ctx context.Context, env *Env, candidate pathColumn, tenantID uint64,
	segment *regexp.Regexp, sourceTenants []uint64,
) (PathReferenceColumn, error) {
	out := PathReferenceColumn{Table: candidate.table, Column: candidate.column}
	table := quoteIdentifier(env, candidate.table)
	column := quoteIdentifier(env, candidate.column)
	owner := quoteIdentifier(env, candidate.ownerColumn)
	query := fmt.Sprintf(
		"SELECT CAST(%s AS TEXT), CAST(%s AS TEXT) FROM %s WHERE %s IS NOT NULL AND CAST(%s AS TEXT) LIKE ?",
		owner, column, table, column, column)
	if hasDeleted, err := tableHasColumn(env, candidate.table, "deleted_at"); err != nil {
		return out, err
	} else if hasDeleted {
		query += " AND deleted_at IS NULL"
	}
	rows, err := env.DB.WithContext(ctx).Raw(query, "%"+strconv.FormatUint(tenantID, 10)+"%").
		Rows()
	if err != nil {
		return out, fmt.Errorf("扫描 %s.%s 失败：%w", candidate.table, candidate.column, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ownerText, value string
		if err := rows.Scan(&ownerText, &value); err != nil {
			return out, fmt.Errorf("读取 %s.%s 失败：%w", candidate.table, candidate.column, err)
		}
		if !segment.MatchString(value) {
			continue
		}
		out.Total++
		if !containsTenant(sourceTenants, ownerText) {
			out.Retained++
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("扫描 %s.%s 失败：%w", candidate.table, candidate.column, err)
	}
	return out, nil
}

func scanParentScopedReferences(
	ctx context.Context, env *Env, tenantID uint64, segment *regexp.Regexp,
	sourceTenants []uint64, report *PathReferenceReport,
) error {
	for _, spec := range pathReferenceParentScopedColumns {
		ready, err := tableReady(env, spec.child, spec.column)
		if err != nil {
			return err
		}
		if !ready {
			report.Skipped = append(report.Skipped, spec.child+"."+spec.column+"（表/列不存在）")
			continue
		}
		parentReady, err := tableReady(env, spec.parent, spec.parentID, "tenant_id")
		if err != nil {
			return err
		}
		if !parentReady {
			report.Skipped = append(report.Skipped, spec.parent+".tenant_id（不存在）")
			continue
		}
		child := quoteIdentifier(env, spec.child)
		parent := quoteIdentifier(env, spec.parent)
		column := quoteIdentifier(env, spec.column)
		childKey := quoteIdentifier(env, spec.childKey)
		parentID := quoteIdentifier(env, spec.parentID)
		query := fmt.Sprintf(
			"SELECT CAST(p.tenant_id AS TEXT), CAST(c.%s AS TEXT) FROM %s c "+
				"JOIN %s p ON p.%s = c.%s WHERE c.%s IS NOT NULL AND CAST(c.%s AS TEXT) LIKE ?",
			column, child, parent, parentID, childKey, column, column)
		if hasDeleted, err := tableHasColumn(env, spec.child, "deleted_at"); err != nil {
			return err
		} else if hasDeleted {
			query += " AND c.deleted_at IS NULL"
		}
		rows, err := env.DB.WithContext(ctx).Raw(
			query, "%"+strconv.FormatUint(tenantID, 10)+"%").Rows()
		if err != nil {
			return fmt.Errorf("扫描 %s.%s 失败：%w", spec.child, spec.column, err)
		}
		columnReport := PathReferenceColumn{Table: spec.child, Column: spec.column}
		for rows.Next() {
			var ownerText, value string
			if err := rows.Scan(&ownerText, &value); err != nil {
				_ = rows.Close()
				return fmt.Errorf("读取 %s.%s 失败：%w", spec.child, spec.column, err)
			}
			if !segment.MatchString(value) {
				continue
			}
			columnReport.Total++
			if !containsTenant(sourceTenants, ownerText) {
				columnReport.Retained++
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("扫描 %s.%s 失败：%w", spec.child, spec.column, err)
		}
		_ = rows.Close()
		report.Scanned = append(report.Scanned, spec.child+"."+spec.column+"/"+spec.parent)
		if columnReport.Total == 0 {
			continue
		}
		report.Columns = append(report.Columns, columnReport)
		report.Total += columnReport.Total
		report.Retained += columnReport.Retained
	}
	return nil
}

func quoteIdentifier(_ *Env, name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func containsTenant(tenants []uint64, raw string) bool {
	for _, tenant := range tenants {
		if raw == strconv.FormatUint(tenant, 10) {
			return true
		}
	}
	return false
}

// tenantPathRegex 返回用于从文本里发现「带 tenant 路径段」token 的正则。
func tenantPathRegex(tenantID uint64) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`(?i)(?:^|[/\\])%d(?:[/\\]|$)|%%2f%d%%2f`, tenantID, tenantID))
}

var pathTokenRegex = regexp.MustCompile("[^\\s\"'<>()\\[\\]{}`,;]+")

// ExtractTenantPaths 从文本（markdown、JSON、普通路径）里提取仍带 tenantID
// 路径段的 token，去重后返回。只用于迁移前定位需要复制的物理对象。
func ExtractTenantPaths(text string, tenantID uint64) []string {
	if !strings.Contains(text, strconv.FormatUint(tenantID, 10)) {
		return nil
	}
	segment := tenantPathRegex(tenantID)
	seen := map[string]bool{}
	var out []string
	for _, token := range pathTokenRegex.FindAllString(text, -1) {
		if !segment.MatchString(token) {
			continue
		}
		if !strings.ContainsAny(token, `/\`) && !strings.Contains(token, "://") {
			continue
		}
		if seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}
