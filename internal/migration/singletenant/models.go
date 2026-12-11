package singletenant

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
)

// 重名策略：suffix 对与目标空间重名的迁移模型加确定性后缀，keep 保留原名。
const (
	conflictPolicyKeep   = "keep"
	conflictPolicySuffix = "suffix"
)

// migrateModelRequiredColumns 是 migrate-models 依赖的 models 列。
// parameters 等凭据列故意不在列表里：本步骤不读取、不解密、不写回。
var migrateModelRequiredColumns = []string{
	"id", "tenant_id", "name", "type", "is_builtin", "managed_by", "is_default",
	"deleted_at", "updated_at",
}

// modelRow 是迁移步骤需要的最小模型投影，不包含 parameters。
type modelRow struct {
	ID        string `gorm:"column:id"`
	TenantID  uint64 `gorm:"column:tenant_id"`
	Name      string `gorm:"column:name"`
	Type      string `gorm:"column:type"`
	IsBuiltin bool   `gorm:"column:is_builtin"`
	ManagedBy string `gorm:"column:managed_by"`
	IsDefault bool   `gorm:"column:is_default"`
	Deleted   bool   `gorm:"column:deleted"`
}

// skippedModel 记录被跳过的模型与原因，供 dry-run 列出引用风险。
type skippedModel struct {
	row    modelRow
	reason string
}

// modelMove 是一个模型的迁移计划：只改 tenant_id、name、is_default、updated_at
// 四类必要列，模型 ID 保持不变。
type modelMove struct {
	row       modelRow
	newName   string
	isDefault bool
}

// modelPlan 汇总迁移计划与 dry-run 需要列出的明细。
type modelPlan struct {
	moves             []modelMove
	skipped           []skippedModel
	skippedBuiltin    int64
	skippedManaged    int64
	skippedSoftDelete int64
	skippedReferenced int64
	nameConflicts     int64
	renamed           int64
	defaultSet        int64
	defaultKept       int64
	defaultCleared    int64
	notes             []string
}

// RunMigrateModels 把 10001/10022 的自定义模型原地迁到 10024：
// models.id 不变，只更新 tenant_id/name/is_default/updated_at；同事务执行，
// 失败即回滚。is_builtin=true 或 managed_by 非空的模型默认跳过并列出。
func RunMigrateModels(ctx context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("migrate-models 需要数据库连接")
	}
	policy, err := normalizeConflictPolicy(env.OnConflict)
	if err != nil {
		return StepResult{}, err
	}
	sources := env.sourceTenantIDs()
	for _, source := range sources {
		if IsProtectedTenant(source) {
			return StepResult{}, fmt.Errorf("源空间 %d 受硬保护，拒绝迁移模型", source)
		}
		if source == env.TargetTenantID {
			return StepResult{}, fmt.Errorf("源空间与目标空间相同（%d），无需迁移", source)
		}
	}
	if env.TargetTenantID == ProtectedTenantIDPlatform {
		return StepResult{}, fmt.Errorf("目标空间 10000 受硬保护，拒绝写入模型")
	}

	exists, err := tableExists(env, "models")
	if err != nil {
		return StepResult{}, err
	}
	if !exists {
		return StepResult{}, fmt.Errorf("models 表不存在，无法执行 migrate-models")
	}
	missing, err := missingColumns(env, "models", migrateModelRequiredColumns)
	if err != nil {
		return StepResult{}, err
	}
	if len(missing) > 0 {
		detail := fmt.Sprintf("models 表缺少列 %s", strings.Join(missing, ", "))
		if env.DryRun {
			env.Logf("[skip] migrate-models：%s；当前 schema 不支持本步骤，dry-run 只记录", detail)
			return StepResult{
				Counts: map[string]int64{"schema_missing_columns": int64(len(missing))},
				Notes:  []string{"models 表缺少 " + strings.Join(missing, ",") + "，dry-run 跳过"},
			}, nil
		}
		return StepResult{}, fmt.Errorf("%s，无法执行 migrate-models", detail)
	}

	rows, err := loadSourceModels(env.DB, sources)
	if err != nil {
		return StepResult{}, err
	}
	targetBefore, err := countEffectiveModels(env.DB, env.TargetTenantID)
	if err != nil {
		return StepResult{}, err
	}
	plan, err := buildModelPlan(env, rows, policy)
	if err != nil {
		return StepResult{}, err
	}
	if err := annotateSkippedReferences(env, plan); err != nil {
		return StepResult{}, err
	}

	counts := modelPlanCounts(env, rows, plan, targetBefore, policy)
	if env.DryRun {
		counts["planned"] = int64(len(plan.moves))
		counts["target_projected"] = targetBefore + int64(len(plan.moves))
		return StepResult{Counts: counts, Notes: plan.notes}, nil
	}

	if err := applyModelMoves(ctx, env, plan.moves); err != nil {
		return StepResult{}, err
	}
	if err := fillAppliedModelCounts(env, counts); err != nil {
		return StepResult{}, err
	}
	return StepResult{Counts: counts, Notes: plan.notes}, nil
}

func normalizeConflictPolicy(raw string) (string, error) {
	policy := strings.ToLower(strings.TrimSpace(raw))
	switch policy {
	case "":
		return conflictPolicySuffix, nil
	case conflictPolicyKeep, conflictPolicySuffix:
		return policy, nil
	default:
		return "", fmt.Errorf("--on-conflict 只支持 keep 或 suffix，收到 %q", raw)
	}
}

func loadSourceModels(db *gorm.DB, sources []uint64) ([]modelRow, error) {
	var rows []modelRow
	err := db.Table("models").
		Select("id, tenant_id, name, type, is_builtin, managed_by, is_default, "+
			"(deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id IN ?", sources).
		Order("tenant_id, id").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取源空间模型失败：%w", err)
	}
	return rows, nil
}

// countEffectiveModels 统计某空间未删除的模型数量。
func countEffectiveModels(db *gorm.DB, tenantID uint64) (int64, error) {
	var n int64
	err := db.Table("models").
		Where("tenant_id = ? AND deleted_at IS NULL", tenantID).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计空间 %d 模型失败：%w", tenantID, err)
	}
	return n, nil
}

func buildModelPlan(env *Env, rows []modelRow, policy string) (*modelPlan, error) {
	targetNames, err := loadTargetModelNames(env.DB, env.TargetTenantID)
	if err != nil {
		return nil, err
	}
	targetDefaults, err := targetDefaultTypes(env.DB, env.TargetTenantID)
	if err != nil {
		return nil, err
	}
	plan := &modelPlan{moves: make([]modelMove, 0, len(rows))}
	for _, row := range rows {
		if row.Deleted {
			plan.skippedSoftDelete++
			plan.skipped = append(plan.skipped, skippedModel{row: row, reason: "deleted_at 非空"})
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[skip] %d/%s %q：已软删，跳过", row.TenantID, row.ID, row.Name))
			continue
		}
		if row.IsBuiltin {
			plan.skippedBuiltin++
			plan.skipped = append(plan.skipped, skippedModel{row: row, reason: "is_builtin=true"})
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[skip] %d/%s %q：is_builtin=true，硬保护跳过", row.TenantID, row.ID, row.Name))
			continue
		}
		if strings.TrimSpace(row.ManagedBy) != "" {
			plan.skippedManaged++
			plan.skipped = append(plan.skipped, skippedModel{
				row: row, reason: "managed_by=" + row.ManagedBy,
			})
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[skip] %d/%s %q：managed_by=%s，由声明式加载器管理，跳过",
				row.TenantID, row.ID, row.Name, row.ManagedBy))
			continue
		}
		move := modelMove{row: row, newName: row.Name}
		if targetNames[row.Name] {
			plan.nameConflicts++
			if policy == conflictPolicySuffix {
				move.newName = fmt.Sprintf("%s (%d)", row.Name, row.TenantID)
				plan.renamed++
				plan.notes = append(plan.notes, fmt.Sprintf(
					"[rename] %d/%s %q → %q（与目标/已排入模型重名，策略 suffix）",
					row.TenantID, row.ID, row.Name, move.newName))
			} else {
				plan.notes = append(plan.notes, fmt.Sprintf(
					"[keep] %d/%s %q（与目标/已排入模型重名，策略 keep，保留原名）",
					row.TenantID, row.ID, row.Name))
			}
		}
		targetNames[move.newName] = true
		plan.moves = append(plan.moves, move)
	}
	applyDefaultPlan(plan, targetDefaults)
	return plan, nil
}

// applyDefaultPlan 以目标空间现有默认模型为准：
//   - 目标已有该 type 默认 → 迁移模型一律 false；
//   - 目标没有该 type 默认 → 按 (tenant_id, id) 稳定顺序保留一个迁移模型为默认；
//   - 其余迁移模型 false。
func applyDefaultPlan(plan *modelPlan, targetDefaults map[string]bool) {
	chosen := map[string]string{}
	for index := range plan.moves {
		move := &plan.moves[index]
		shouldDefault := false
		if !targetDefaults[move.row.Type] && chosen[move.row.Type] == "" {
			chosen[move.row.Type] = move.row.ID
			shouldDefault = true
		}
		move.isDefault = shouldDefault
		switch {
		case shouldDefault && move.row.IsDefault:
			plan.defaultKept++
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[default] %d/%s %q type=%s：保持默认",
				move.row.TenantID, move.row.ID, move.row.Name, move.row.Type))
		case shouldDefault:
			plan.defaultSet++
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[default] %d/%s %q type=%s：目标无该类型默认，按 ID 顺序设为默认",
				move.row.TenantID, move.row.ID, move.row.Name, move.row.Type))
		case move.row.IsDefault && targetDefaults[move.row.Type]:
			plan.defaultCleared++
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[default] %d/%s %q type=%s：目标已有该类型默认，置 is_default=false",
				move.row.TenantID, move.row.ID, move.row.Name, move.row.Type))
		case move.row.IsDefault:
			plan.defaultCleared++
			plan.notes = append(plan.notes, fmt.Sprintf(
				"[default] %d/%s %q type=%s：同类型已有稳定顺序更靠前的迁移模型，置 is_default=false",
				move.row.TenantID, move.row.ID, move.row.Name, move.row.Type))
		}
	}
}

func loadTargetModelNames(db *gorm.DB, target uint64) (map[string]bool, error) {
	var names []string
	err := db.Table("models").
		Where("tenant_id = ? AND deleted_at IS NULL", target).
		Select("name").
		Order("name").
		Pluck("name", &names).Error
	if err != nil {
		return nil, fmt.Errorf("读取目标空间模型名失败：%w", err)
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set, nil
}

func targetDefaultTypes(db *gorm.DB, target uint64) (map[string]bool, error) {
	var types []string
	err := db.Table("models").
		Where("tenant_id = ? AND is_default = ? AND deleted_at IS NULL", target, true).
		Select("type").
		Group("type").
		Order("type").
		Pluck("type", &types).Error
	if err != nil {
		return nil, fmt.Errorf("读取目标空间默认模型失败：%w", err)
	}
	set := make(map[string]bool, len(types))
	for _, modelType := range types {
		set[modelType] = true
	}
	return set, nil
}

func modelPlanCounts(
	env *Env, rows []modelRow, plan *modelPlan, targetBefore int64, policy string,
) map[string]int64 {
	counts := map[string]int64{
		"source_10001_models": countActiveRowsByTenant(rows, env.SourceModelTenantID),
		"source_10022_models": countActiveRowsByTenant(rows, env.SourceSpaceTenantID),
		"eligible":            int64(len(plan.moves)),
		"skipped_builtin":     plan.skippedBuiltin,
		"skipped_managed":     plan.skippedManaged,
		"skipped_deleted":     plan.skippedSoftDelete,
		"skipped_referenced":  plan.skippedReferenced,
		"name_conflicts":      plan.nameConflicts,
		"renamed":             plan.renamed,
		"default_set":         plan.defaultSet,
		"default_kept":        plan.defaultKept,
		"default_cleared":     plan.defaultCleared,
		"target_before":       targetBefore,
	}
	if policy == conflictPolicyKeep {
		counts["policy_keep"] = 1
	} else {
		counts["policy_suffix"] = 1
	}
	return counts
}

func countActiveRowsByTenant(rows []modelRow, tenantID uint64) int64 {
	var n int64
	for _, row := range rows {
		if row.TenantID == tenantID && !row.Deleted {
			n++
		}
	}
	return n
}

// applyModelMoves 在单个事务里原地更新模型；任一模型影响行数不是 1 就整体回滚。
// 只写 tenant_id/name/is_default/updated_at，parameters 凭据列原样保留。
func applyModelMoves(ctx context.Context, env *Env, moves []modelMove) error {
	return env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := utcNow()
		for _, move := range moves {
			result := tx.Table("models").
				Where("id = ? AND tenant_id = ? AND deleted_at IS NULL",
					move.row.ID, move.row.TenantID).
				UpdateColumns(map[string]any{
					"tenant_id":  env.TargetTenantID,
					"name":       move.newName,
					"is_default": move.isDefault,
					"updated_at": now,
				})
			if result.Error != nil {
				return fmt.Errorf("迁移模型 %s 失败：%w", move.row.ID, result.Error)
			}
			if result.RowsAffected != 1 {
				return fmt.Errorf(
					"迁移模型 %s 影响 %d 行（预期 1），已回滚", move.row.ID, result.RowsAffected)
			}
		}
		return nil
	})
}

func fillAppliedModelCounts(env *Env, counts map[string]int64) error {
	source10001, err := countEffectiveModels(env.DB, env.SourceModelTenantID)
	if err != nil {
		return err
	}
	source10022, err := countEffectiveModels(env.DB, env.SourceSpaceTenantID)
	if err != nil {
		return err
	}
	targetAfter, err := countEffectiveModels(env.DB, env.TargetTenantID)
	if err != nil {
		return err
	}
	counts["source_10001_after"] = source10001
	counts["source_10022_after"] = source10022
	counts["target_after"] = targetAfter
	counts["migrated"] = counts["eligible"]
	return nil
}

// tableExists 判断表是否存在；查询系统目录以拿到真实错误，不只返回布尔值。
func tableExists(env *Env, table string) (bool, error) {
	var n int64
	var err error
	if env.Dialect == DialectPostgres {
		err = env.DB.Raw(`SELECT COUNT(*) FROM information_schema.tables
			WHERE table_schema = current_schema() AND table_name = ?`, table).Scan(&n).Error
	} else {
		err = env.DB.Raw(`SELECT COUNT(*) FROM sqlite_master
			WHERE type IN ('table', 'view') AND name = ?`, table).Scan(&n).Error
	}
	if err != nil {
		return false, fmt.Errorf("判断表 %s 是否存在失败：%w", table, err)
	}
	return n > 0, nil
}

// tableExistsOn 与 tableExists 相同，但使用传入的连接（事务内必须用它，
// 否则 PG 单连接池会等待事务持有的唯一连接而永久阻塞）。
func tableExistsOn(db *gorm.DB, table string) bool {
	return db.Migrator().HasTable(table)
}

// tableHasColumn 按方言精确判断列：PG 查 information_schema，SQLite 查 pragma_table_info。
// GORM 的 SQLite HasColumn 是子串匹配，会把 source_tenant_id 误判成 tenant_id（PITFALLS D-12）。
func tableHasColumn(env *Env, table, column string) (bool, error) {
	return tableHasColumnOn(env.DB, env, table, column)
}

// tableHasColumnOn 与 tableHasColumn 相同，但使用传入的连接（事务内必须用它）。
func tableHasColumnOn(db *gorm.DB, env *Env, table, column string) (bool, error) {
	if env.Dialect == DialectPostgres {
		var n int64
		err := db.Raw(`SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`,
			table, column).Scan(&n).Error
		if err != nil {
			return false, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
		}
		return n > 0, nil
	}
	var names []string
	if err := db.Raw("SELECT name FROM pragma_table_info(?)", table).
		Scan(&names).Error; err != nil {
		return false, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
	}
	for _, name := range names {
		if name == column {
			return true, nil
		}
	}
	return false, nil
}

func missingColumns(env *Env, table string, required []string) ([]string, error) {
	var missing []string
	for _, column := range required {
		ok, err := tableHasColumn(env, table, column)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, column)
		}
	}
	sort.Strings(missing)
	return missing, nil
}
