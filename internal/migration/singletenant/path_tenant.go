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
	{"chunks", "source_locators"},
	{"custom_agents", "config"},
	{"wiki_pages", "content"},
	{"wiki_pages", "summary"},
	{"wiki_page_revisions", "content"},
	{"tenant_skills", "bundle_ref"},
	{"tenants", "default_settings"},
	{"tenants", "chat_history_config"},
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
	segment := regexp.MustCompile(fmt.Sprintf(`(?:^|[/\\])%d(?:[/\\]|$)|(?i)%%2f%d%%2f`,
		tenantID, tenantID))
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
	return report, nil
}

type pathColumn struct {
	table       string
	column      string
	ownerColumn string
}

// pathReferenceColumns 动态枚举带 tenant_id 的表（tenants 用 id 作为归属列），
// 再补充显式 JSON/正文列。找不到任何列时返回 skipped 供 notes 说明。
func pathReferenceColumns(env *Env) ([]pathColumn, []string, error) {
	tables, err := tenantScopedTables(env)
	if err != nil {
		return nil, nil, err
	}
	tables = append(tables, "tenants")
	var out []pathColumn
	var skipped []string
	for _, table := range tables {
		columns, err := tableColumns(env, table)
		if err != nil {
			return nil, nil, err
		}
		owner := "tenant_id"
		if table == "tenants" {
			owner = "id"
		}
		for _, column := range columns {
			if pathReferenceNamePattern.MatchString(column) {
				out = append(out, pathColumn{table: table, column: column, ownerColumn: owner})
			}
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

func tableColumns(env *Env, table string) ([]string, error) {
	var names []string
	if env.Dialect == DialectPostgres {
		err := env.DB.Raw(`SELECT column_name FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = ?`, table).
			Scan(&names).Error
		if err != nil {
			return nil, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
		}
		return names, nil
	}
	if err := env.DB.Raw("SELECT name FROM pragma_table_info(?)", table).
		Scan(&names).Error; err != nil {
		return nil, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
	}
	return names, nil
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
