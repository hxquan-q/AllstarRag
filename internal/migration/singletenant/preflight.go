package singletenant

import (
	"context"
	"fmt"
	"os"
	"strings"

	"gorm.io/gorm"
)

const (
	checkPass = "PASS"
	checkWarn = "WARN"
	checkFail = "FAIL"
)

// ownerUniqueIndex 是 000137 建立的部分唯一索引（每空间最多一个未删除 owner）。
const ownerUniqueIndex = "idx_tenant_members_tenant_owner_unique"

type checkItem struct {
	name   string
	status string
	detail string
}

type preflightReport struct {
	items  []checkItem
	counts map[string]int64
}

func (r *preflightReport) add(name, status, detail string) {
	r.items = append(r.items, checkItem{name: name, status: status, detail: detail})
}

func (r *preflightReport) count(name string, value int64) {
	if r.counts == nil {
		r.counts = map[string]int64{}
	}
	r.counts[name] = value
}

func (r *preflightReport) failures() int {
	n := 0
	for _, item := range r.items {
		if item.status == checkFail {
			n++
		}
	}
	return n
}

// RunPreflight 只读校验迁移前置条件：schema 版本、10000/10024、源空间、
// 目标计数、owner 索引与唯一冲突。任何一项 FAIL 都返回错误，阻止后续步骤。
func RunPreflight(_ context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("preflight 需要数据库连接")
	}
	report := &preflightReport{counts: map[string]int64{}}
	checkSchemaVersion(env, report)
	checkRuntimePrerequisites(env, report)
	if err := collectTenantChecks(env, report); err != nil {
		return StepResult{}, err
	}
	collectTargetCounts(env, report)
	if err := collectConflictChecks(env, report); err != nil {
		return StepResult{}, err
	}
	printReport(env, "preflight", report)
	env.Logf("预检结论：%s", preflightVerdict(report))
	if report.failures() > 0 {
		return StepResult{Counts: report.counts},
			fmt.Errorf("preflight 有 %d 项失败，停止后续步骤", report.failures())
	}
	return StepResult{Counts: report.counts, Notes: []string{"preflight 通过"}}, nil
}

// checkSchemaVersion 要求目标库已经处于预期版本；工具不会自动补跑任何迁移。
// 没传预期版本时：PG 默认 139；SQLite 必须显式传入（SQLite 链 head 与 PG 不同），
// 但仍会读出实际版本，便于运维判断。
func checkSchemaVersion(env *Env, report *preflightReport) {
	expected := env.ExpectedSchemaVersion
	mustExplicit := false
	if expected <= 0 {
		if env.Dialect == DialectSQLite {
			mustExplicit = true
		} else {
			expected = 139
		}
	}
	if !env.DB.Migrator().HasTable("schema_migrations") {
		report.add("schema 版本", checkFail,
			"schema_migrations 不存在；先确认库已迁移到预期版本")
		return
	}
	var row struct {
		Version uint64 `gorm:"column:version"`
		Dirty   bool   `gorm:"column:dirty"`
	}
	if err := env.DB.Table("schema_migrations").Take(&row).Error; err != nil {
		report.add("schema 版本", checkFail, fmt.Sprintf("读取 schema_migrations 失败：%v", err))
		return
	}
	report.count("schema_version", int64(row.Version))
	if mustExplicit {
		report.add("schema 版本", checkFail, fmt.Sprintf(
			"SQLite 必须显式传 --expected-schema-version（当前库版本 %d）；"+
				"工具不自动补跑迁移", row.Version))
		return
	}
	if row.Dirty {
		report.add("schema 版本", checkFail,
			"dirty=true；先用应用迁移/人工修复，工具不会自动补跑")
		return
	}
	if int64(row.Version) != expected {
		report.add("schema 版本", checkFail,
			fmt.Sprintf("当前 %d，要求 %d；工具不会自动补跑迁移", row.Version, expected))
		return
	}
	report.add("schema 版本", checkPass, fmt.Sprintf("%d（符合预期）", row.Version))
}

func checkRuntimePrerequisites(env *Env, report *preflightReport) {
	drivers := strings.TrimSpace(os.Getenv("RETRIEVE_DRIVER"))
	if drivers == "" {
		report.add("向量驱动", checkFail, "RETRIEVE_DRIVER 为空；verify 无法确定向量存储")
	} else {
		report.add("向量驱动", checkPass, drivers)
	}
	checkSystemIdentifier(env, report)
	if ok, detail := ownerIndexIntact(env); ok {
		report.add("owner 唯一索引", checkPass, detail)
	} else {
		report.add("owner 唯一索引", checkFail, detail)
	}
}

// checkSystemIdentifier 在 preflight 提前验证 PG 执行账号能读 system_identifier，
// 不等到 apply 才由 ConnectionInfo 报错。SQLite 不需要。
func checkSystemIdentifier(env *Env, report *preflightReport) {
	if env.Dialect != DialectPostgres {
		return
	}
	var systemIdentifier string
	err := env.DB.Raw("SELECT system_identifier FROM pg_control_system()").
		Scan(&systemIdentifier).Error
	if err != nil {
		report.add("system_identifier", checkFail,
			"读取 pg_control_system().system_identifier 失败；"+
				"执行账号需要超级用户或 pg_monitor："+err.Error())
		return
	}
	if strings.TrimSpace(systemIdentifier) == "" {
		report.add("system_identifier", checkFail,
			"system_identifier 为空；执行账号需要超级用户或 pg_monitor")
		return
	}
	report.add("system_identifier", checkPass, systemIdentifier)
}

func ownerIndexIntact(env *Env) (bool, string) {
	if !env.DB.Migrator().HasIndex("tenant_members", ownerUniqueIndex) {
		return false, "缺少 " + ownerUniqueIndex + "（000137 部分唯一索引）"
	}
	var definition string
	if env.Dialect == DialectPostgres {
		err := env.DB.Raw("SELECT indexdef FROM pg_indexes " +
			"WHERE tablename = 'tenant_members' AND indexname = '" + ownerUniqueIndex + "'").
			Scan(&definition).Error
		if err != nil {
			return false, fmt.Sprintf("读取 pg_indexes 失败：%v", err)
		}
	} else {
		err := env.DB.Table("sqlite_master").Select("sql").
			Where("type = ? AND name = ?", "index", ownerUniqueIndex).
			Scan(&definition).Error
		if err != nil {
			return false, fmt.Sprintf("读取 sqlite_master 失败：%v", err)
		}
	}
	// PG 17 会把部分索引条件规范化为 "((role)::text='owner'::text)"，
	// SQLite 原样保留 "role='owner'"；两者都要求 role、owner 与 deleted_at。
	normalized := strings.ToLower(strings.ReplaceAll(definition, " ", ""))
	if !strings.Contains(normalized, "unique") ||
		!strings.Contains(normalized, "role") ||
		!strings.Contains(normalized, "'owner'") ||
		!strings.Contains(normalized, "deleted_atisnull") {
		return false, ownerUniqueIndex + " 存在但缺少 role='owner' 部分条件（或非 UNIQUE 部分索引）"
	}
	return true, ownerUniqueIndex + " 存在且为 role='owner' 部分索引"
}

func collectTenantChecks(env *Env, report *preflightReport) error {
	ids, err := listTenantIDs(env.DB)
	if err != nil {
		return err
	}
	present := map[uint64]bool{}
	for _, id := range ids {
		present[id] = true
	}
	for _, id := range ProtectedTenantIDs {
		status := checkPass
		detail := "存在"
		if !present[id] {
			status, detail = checkFail, "缺失（硬保护空间必须存在）"
		}
		report.add(fmt.Sprintf("受保护空间 %d", id), status, detail)
	}
	deleteStarted, deleteErr := deleteStepsStarted(env)
	if deleteErr != nil {
		return deleteErr
	}
	for _, id := range env.sourceTenantIDs() {
		status := checkPass
		detail := "存在"
		if !present[id] {
			switch {
			case env.PreflightForDelete:
				status = checkWarn
				detail = "已删除（delete-tenants apply 重跑允许）"
			case deleteStarted:
				status = checkWarn
				detail = "已删除（delete-tenants 已部分完成，重跑允许）"
			default:
				status, detail = checkFail, "缺失（迁移源空间）"
			}
		}
		report.add(fmt.Sprintf("源空间 %d", id), status, detail)
	}
	report.count("tenants_total", int64(len(ids)))
	if env.StepsTableExists() {
		report.add("步骤标记表", checkPass, StepsTable+" 已存在")
	} else {
		status := checkWarn
		detail := StepsTable + " 不存在；apply 时在运行时创建"
		if !env.DryRun {
			status = checkFail
		}
		report.add("步骤标记表", status, detail)
	}
	return nil
}

func collectTargetCounts(env *Env, report *preflightReport) {
	target := env.TargetTenantID
	sourceSpace := env.SourceSpaceTenantID
	sourceModels := env.SourceModelTenantID
	addCount := func(name, table, query string, args ...any) {
		n, err := countWhere(env.DB, table, query, args...)
		if err != nil {
			report.add("计数 "+name, checkFail, err.Error())
			return
		}
		report.count(name, n)
	}
	addCount("target_members_active", "tenant_members", "tenant_id = ? AND status = ? AND deleted_at IS NULL",
		target, "active")
	addCount("target_owners", "tenant_members", "tenant_id = ? AND role = ? AND deleted_at IS NULL",
		target, "owner")
	addCount("target_models", "models", "tenant_id = ? AND deleted_at IS NULL", target)
	addCount("target_knowledge_bases", "knowledge_bases", "tenant_id = ? AND deleted_at IS NULL", target)
	addCount("target_knowledges", "knowledges", "tenant_id = ? AND deleted_at IS NULL", target)
	addCount("target_agents", "custom_agents", "tenant_id = ? AND deleted_at IS NULL", target)
	addCount("target_permission_groups", "permission_groups", "tenant_id = ?", target)

	addCount("source_10001_models", "models", "tenant_id = ? AND deleted_at IS NULL", sourceModels)
	addCount("source_10022_models", "models", "tenant_id = ? AND deleted_at IS NULL", sourceSpace)
	addCount("source_10022_members_active", "tenant_members",
		"tenant_id = ? AND status = ? AND deleted_at IS NULL", sourceSpace, "active")
	addCount("source_10022_knowledge_bases", "knowledge_bases",
		"tenant_id = ? AND deleted_at IS NULL", sourceSpace)
	addCount("source_10022_knowledges", "knowledges", "tenant_id = ? AND deleted_at IS NULL", sourceSpace)
	addCount("source_10022_chunks", "chunks", "tenant_id = ? AND deleted_at IS NULL", sourceSpace)
	addCount("source_10022_resources", "resources", "tenant_id = ? AND deleted_at IS NULL", sourceSpace)
	addCount("source_10022_agents", "custom_agents", "tenant_id = ? AND deleted_at IS NULL", sourceSpace)
}

func collectConflictChecks(env *Env, report *preflightReport) error {
	multiOwner, err := groupOverOne(env.DB,
		"tenant_members",
		"tenant_id, COUNT(*) AS count",
		"role = ? AND deleted_at IS NULL", "owner")
	if err != nil {
		return err
	}
	if multiOwner > 0 {
		report.add("每空间唯一 owner", checkFail, fmt.Sprintf("%d 个空间存在多个 owner", multiOwner))
	} else {
		report.add("每空间唯一 owner", checkPass, "无冲突")
	}

	targetOwners := report.counts["target_owners"]
	ownerStatus, ownerDetail := checkPass, fmt.Sprintf("目标 owner %d 个", targetOwners)
	if targetOwners == 0 {
		ownerStatus = checkWarn
		ownerDetail = "目标空间当前没有 owner；transfer-owner 需先落 lhg"
	} else if targetOwners > 1 {
		ownerStatus = checkFail
		ownerDetail = fmt.Sprintf("目标空间有 %d 个 owner，违反每空间唯一 owner", targetOwners)
	}
	report.add("目标 owner", ownerStatus, ownerDetail)

	multiSpace, err := multiSpaceUsers(env.DB)
	if err != nil {
		return err
	}
	status, detail := checkPass, "无冲突"
	if multiSpace > 0 {
		status = checkWarn
		detail = fmt.Sprintf("%d 个非超管账号仍有多条 active/invited 成员关系", multiSpace)
	}
	report.add("一人一空间预检", status, detail)

	overlap, err := sourceTargetOverlap(env.DB, env.SourceSpaceTenantID, env.TargetTenantID)
	if err != nil {
		return err
	}
	status, detail = checkPass, "无重叠账号"
	if overlap > 0 {
		status = checkWarn
		detail = fmt.Sprintf("%d 个源空间账号已在目标空间，merge-users 需按一人一空间处理",
			overlap)
	}
	report.add("源/目标账号重叠", status, detail)

	modelConflicts, err := modelNameConflicts(env.DB,
		[]uint64{env.SourceModelTenantID, env.SourceSpaceTenantID}, env.TargetTenantID)
	if err != nil {
		return err
	}
	status, detail = checkPass, "无重名模型"
	if modelConflicts > 0 {
		status = checkWarn
		detail = fmt.Sprintf("%d 个模型与目标空间重名，migrate-models 需加后缀", modelConflicts)
	}
	report.add("模型重名预检", status, detail)
	return nil
}

func multiSpaceUsers(db *gorm.DB) (int64, error) {
	type row struct {
		UserID string `gorm:"column:user_id"`
	}
	var rows []row
	err := db.Table("tenant_members AS tm").
		Select("tm.user_id AS user_id").
		Joins("JOIN users AS u ON u.id = tm.user_id").
		Where("tm.status IN ? AND tm.deleted_at IS NULL", []string{"active", "invited"}).
		Where("u.is_system_admin = ? AND u.can_access_all_tenants = ?", false, false).
		Group("tm.user_id").
		Having("COUNT(*) > 1").
		Scan(&rows).Error
	if err != nil {
		return 0, fmt.Errorf("一人一空间预检查询失败：%w", err)
	}
	return int64(len(rows)), nil
}

func sourceTargetOverlap(db *gorm.DB, source, target uint64) (int64, error) {
	var n int64
	err := db.Table("tenant_members AS src").
		Select("COUNT(DISTINCT src.user_id)").
		Joins("JOIN tenant_members AS dst ON dst.user_id = src.user_id "+
			"AND dst.tenant_id = ? AND dst.deleted_at IS NULL", target).
		Where("src.tenant_id = ? AND src.deleted_at IS NULL", source).
		Scan(&n).Error
	if err != nil {
		return 0, fmt.Errorf("源/目标账号重叠预检查询失败：%w", err)
	}
	return n, nil
}

func modelNameConflicts(db *gorm.DB, sources []uint64, target uint64) (int64, error) {
	var n int64
	err := db.Table("models AS src").
		Select("COUNT(*)").
		Joins("JOIN models AS dst ON dst.name = src.name AND dst.tenant_id = ? "+
			"AND dst.deleted_at IS NULL", target).
		Where("src.tenant_id IN ? AND src.deleted_at IS NULL", sources).
		Scan(&n).Error
	if err != nil {
		return 0, fmt.Errorf("模型重名预检查询失败：%w", err)
	}
	return n, nil
}

func printReport(env *Env, title string, report *preflightReport) {
	env.Logf("== %s ==", title)
	for _, item := range report.items {
		env.Logf("[%s] %s：%s", item.status, item.name, item.detail)
	}
	for _, key := range sortedKeys(report.counts) {
		env.Logf("  [count] %s=%d", key, report.counts[key])
	}
}

func preflightVerdict(report *preflightReport) string {
	if report.failures() > 0 {
		return fmt.Sprintf("FAIL（%d 项失败）", report.failures())
	}
	return "PASS"
}

func (e *Env) sourceTenantIDs() []uint64 {
	return []uint64{e.SourceModelTenantID, e.SourceSpaceTenantID}
}

// deleteStepsStarted 判断 delete-tenants 是否已开始/部分完成：源空间 10001/
// 10022 在这种重跑里已被删除，preflight 不应再判 FAIL（H-1）。
func deleteStepsStarted(env *Env) (bool, error) {
	if !env.StepsTableExists() {
		return false, nil
	}
	var n int64
	err := env.DB.Table(StepsTable).
		Where("step LIKE ? AND status = ?", deleteSubStepPrefix+"%", StepStatusCompleted).
		Count(&n).Error
	if err != nil {
		return false, fmt.Errorf("读取删除子步骤失败：%w", err)
	}
	return n > 0, nil
}

func listTenantIDs(db *gorm.DB) ([]uint64, error) {
	var ids []uint64
	if err := db.Table("tenants").Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("读取 tenants 失败：%w", err)
	}
	return ids, nil
}

func countWhere(db *gorm.DB, table, query string, args ...any) (int64, error) {
	var n int64
	if err := db.Table(table).Where(query, args...).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 %s 失败：%w", table, err)
	}
	return n, nil
}

func countTable(db *gorm.DB, table string) (int64, error) {
	var n int64
	if err := db.Table(table).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 %s 失败：%w", table, err)
	}
	return n, nil
}

func groupOverOne(db *gorm.DB, table, selectExpr, where string, args ...any) (int64, error) {
	type row struct {
		Count int64 `gorm:"column:count"`
	}
	var rows []row
	err := db.Table(table).Select(selectExpr).Where(where, args...).
		Group("tenant_id").Having("COUNT(*) > 1").Scan(&rows).Error
	if err != nil {
		return 0, fmt.Errorf("分组唯一性检查 %s 失败：%w", table, err)
	}
	return int64(len(rows)), nil
}
