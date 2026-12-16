package singletenant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// checkModelMigration 校验 T15 结果：源残留、目标计数、默认唯一、重名策略与悬空引用。
func checkModelMigration(env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "models")
	if err != nil {
		return err
	}
	if !exists {
		report.add("模型迁移", checkWarn, "models 表不存在，跳过模型迁移检查")
		return nil
	}
	metadata, hasMetadata, err := completedStepCounts(env, "migrate-models")
	if err != nil {
		return err
	}
	sourceResidual, err := checkModelSourceResidual(env, report)
	if err != nil {
		return err
	}
	targetActual, err := countEffectiveModels(env.DB, env.TargetTenantID)
	if err != nil {
		return err
	}
	checkModelTargetCount(report, metadata, hasMetadata, sourceResidual, targetActual)
	if err := checkModelDefaults(env, report); err != nil {
		return err
	}
	checkModelNamePolicy(report, metadata, hasMetadata, sourceResidual > 0 || targetActual > 0)
	if err := checkDanglingModelRefs(env, report); err != nil {
		return err
	}
	return checkModelTenantConsistency(env, report)
}

// completedStepCounts 读取已完成迁移步骤的 metadata 计数 JSON。
// 步骤表不存在、步骤未完成或没有元数据时返回 hasMetadata=false。
func completedStepCounts(env *Env, step string) (map[string]int64, bool, error) {
	if env.DB == nil || !env.StepsTableExists() {
		return nil, false, nil
	}
	record, err := env.loadStep(step)
	if err != nil {
		return nil, false, err
	}
	if record == nil || record.Status != StepStatusCompleted {
		return nil, false, nil
	}
	counts := map[string]int64{}
	if strings.TrimSpace(record.Metadata) != "" {
		if err := json.Unmarshal([]byte(record.Metadata), &counts); err != nil {
			return nil, false, fmt.Errorf("解析步骤 %s metadata 失败：%w", step, err)
		}
	}
	return counts, true, nil
}

// sourceModelCounts 按可迁移/跳过原因拆分源空间模型。
type sourceModelCounts struct {
	migratable  int64
	builtin     int64
	managed     int64
	softDeleted int64
}

// checkModelSourceResidual 只把可迁移行算残留：内置、managed_by、软删行
// 单独计数并随 T18 删除空间清理，不判 FAIL。
func checkModelSourceResidual(env *Env, report *preflightReport) (int64, error) {
	var residual, skippedBuiltin, skippedManaged, skippedDeleted int64
	for _, source := range env.sourceTenantIDs() {
		counts, err := countSourceModelCategories(env, source)
		if err != nil {
			return 0, err
		}
		prefix := fmt.Sprintf("source_%d", source)
		report.count(prefix+"_migratable", counts.migratable)
		report.count(prefix+"_skipped_builtin", counts.builtin)
		report.count(prefix+"_skipped_managed", counts.managed)
		report.count(prefix+"_skipped_deleted", counts.softDeleted)
		residual += counts.migratable
		skippedBuiltin += counts.builtin
		skippedManaged += counts.managed
		skippedDeleted += counts.softDeleted
	}
	status, detail := checkPass, "可迁移残留 0"
	if residual > 0 {
		status = checkFail
		detail = fmt.Sprintf("可迁移残留 %d", residual)
	}
	if skipped := skippedBuiltin + skippedManaged + skippedDeleted; skipped > 0 {
		detail += fmt.Sprintf("；跳过 builtin=%d managed=%d 软删=%d（随 T18 删除空间清理）",
			skippedBuiltin, skippedManaged, skippedDeleted)
	}
	report.add("模型源空间残留", status, detail)
	return residual, nil
}

// countSourceModelCategories 按真实 schema 的列拆分计数；缺列时对应类别为 0。
func countSourceModelCategories(env *Env, source uint64) (sourceModelCounts, error) {
	var counts sourceModelCounts
	hasDeleted, err := tableHasColumn(env, "models", "deleted_at")
	if err != nil {
		return counts, err
	}
	hasBuiltin, err := tableHasColumn(env, "models", "is_builtin")
	if err != nil {
		return counts, err
	}
	hasManaged, err := tableHasColumn(env, "models", "managed_by")
	if err != nil {
		return counts, err
	}
	migratable := env.DB.Table("models").Where("tenant_id = ?", source)
	if hasDeleted {
		migratable = migratable.Where("deleted_at IS NULL")
	}
	if hasBuiltin {
		migratable = migratable.Where("is_builtin = ?", false)
	}
	if hasManaged {
		migratable = migratable.Where("managed_by = ?", "")
	}
	if err := migratable.Count(&counts.migratable).Error; err != nil {
		return counts, fmt.Errorf("统计空间 %d 可迁移模型失败：%w", source, err)
	}
	if hasBuiltin && hasDeleted {
		query := env.DB.Table("models").
			Where("tenant_id = ? AND is_builtin = ? AND deleted_at IS NULL", source, true)
		if err := query.Count(&counts.builtin).Error; err != nil {
			return counts, fmt.Errorf("统计空间 %d 内置模型失败：%w", source, err)
		}
	}
	if hasManaged && hasDeleted {
		query := env.DB.Table("models").
			Where("tenant_id = ? AND managed_by <> ? AND deleted_at IS NULL", source, "")
		if hasBuiltin {
			query = query.Where("is_builtin = ?", false)
		}
		if err := query.Count(&counts.managed).Error; err != nil {
			return counts, fmt.Errorf("统计空间 %d 托管模型失败：%w", source, err)
		}
	}
	if hasDeleted {
		query := env.DB.Table("models").
			Where("tenant_id = ? AND deleted_at IS NOT NULL", source)
		if err := query.Count(&counts.softDeleted).Error; err != nil {
			return counts, fmt.Errorf("统计空间 %d 软删模型失败：%w", source, err)
		}
	}
	return counts, nil
}

// countMigratableModelResidual 是 verify 通用残留表检查对 models 的特例：
// 只有可迁移行（非内置、非托管、未软删）才算残留；跳过行随 T18 清理。
func countMigratableModelResidual(env *Env) (int64, error) {
	query := env.DB.Table("models").Where("tenant_id NOT IN ?", ProtectedTenantIDs)
	hasDeleted, err := tableHasColumn(env, "models", "deleted_at")
	if err != nil {
		return 0, err
	}
	if hasDeleted {
		query = query.Where("deleted_at IS NULL")
	}
	hasBuiltin, err := tableHasColumn(env, "models", "is_builtin")
	if err != nil {
		return 0, err
	}
	if hasBuiltin {
		query = query.Where("is_builtin = ?", false)
	}
	hasManaged, err := tableHasColumn(env, "models", "managed_by")
	if err != nil {
		return 0, err
	}
	if hasManaged {
		query = query.Where("managed_by = ?", "")
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计可迁移模型残留失败：%w", err)
	}
	return n, nil
}

func checkModelTargetCount(
	report *preflightReport, metadata map[string]int64, hasMetadata bool,
	sourceResidual, actual int64,
) {
	report.count("target_models", actual)
	if !hasMetadata {
		if sourceResidual == 0 && actual == 0 {
			report.add("目标模型计数", checkWarn,
				"源/目标迁移计数均为 0；未找到 migrate-models 步骤记录，跳过对账")
			return
		}
		report.add("目标模型计数", checkFail, fmt.Sprintf(
			"目标空间 %d 个模型；缺少已完成的 migrate-models metadata，无法对账", actual))
		return
	}
	expected := metadata["target_before"] + metadata["migrated"]
	status := checkPass
	detail := fmt.Sprintf("实际 %d，预期 %d（原 %d + 迁移 %d）",
		actual, expected, metadata["target_before"], metadata["migrated"])
	if actual != expected {
		status = checkFail
	} else if after, ok := metadata["target_after"]; ok && after != actual {
		status = checkFail
		detail += fmt.Sprintf("；步骤记录 target_after=%d", after)
	}
	report.add("目标模型计数", status, detail)
}

func checkModelDefaults(env *Env, report *preflightReport) error {
	hasType, err := tableHasColumn(env, "models", "type")
	if err != nil {
		return err
	}
	hasDefault, err := tableHasColumn(env, "models", "is_default")
	if err != nil {
		return err
	}
	if !hasType || !hasDefault {
		report.add("模型默认唯一", checkWarn, "models 缺少 type/is_default 列，跳过")
		return nil
	}
	query := env.DB.Table("models").
		Where("tenant_id = ? AND is_default = ?", env.TargetTenantID, true)
	hasDeletedAt, err := tableHasColumn(env, "models", "deleted_at")
	if err != nil {
		return err
	}
	if hasDeletedAt {
		query = query.Where("deleted_at IS NULL")
	}
	var defaultTotal int64
	if err := query.Count(&defaultTotal).Error; err != nil {
		return fmt.Errorf("统计目标默认模型失败：%w", err)
	}
	report.count("target_default_models", defaultTotal)

	type typeCount struct {
		Type  string `gorm:"column:type"`
		Count int64  `gorm:"column:cnt"`
	}
	var duplicates []typeCount
	dupQuery := env.DB.Table("models").
		Select("type, COUNT(*) AS cnt").
		Where("tenant_id = ? AND is_default = ?", env.TargetTenantID, true)
	if hasDeletedAt {
		dupQuery = dupQuery.Where("deleted_at IS NULL")
	}
	if err := dupQuery.Group("type").Having("COUNT(*) > 1").Scan(&duplicates).Error; err != nil {
		return fmt.Errorf("检查默认模型唯一性失败：%w", err)
	}
	status, detail := checkPass, "每个 type 至多 1 个默认"
	if len(duplicates) > 0 {
		status = checkFail
		names := make([]string, 0, len(duplicates))
		for _, item := range duplicates {
			names = append(names, fmt.Sprintf("%s=%d", item.Type, item.Count))
		}
		sort.Strings(names)
		detail = "多个 type 存在重复默认：" + strings.Join(names, ", ")
	}
	report.add("模型默认唯一", status, detail)
	return nil
}

func checkModelNamePolicy(
	report *preflightReport, metadata map[string]int64, hasMetadata bool, strict bool,
) {
	if !hasMetadata {
		if strict {
			report.add("重名策略执行", checkFail,
				"缺少已完成的 migrate-models metadata，无法核对重名策略")
			return
		}
		report.add("重名策略执行", checkWarn,
			"源/目标迁移计数均为 0；无 migrate-models 步骤记录，跳过")
		return
	}
	switch {
	case metadata["policy_suffix"] == 1:
		status := checkPass
		detail := fmt.Sprintf("suffix：重名 %d，改名 %d",
			metadata["name_conflicts"], metadata["renamed"])
		if metadata["renamed"] != metadata["name_conflicts"] {
			status = checkFail
		}
		report.add("重名策略执行", status, detail)
	case metadata["policy_keep"] == 1:
		status := checkPass
		detail := fmt.Sprintf("keep：重名 %d，改名 %d",
			metadata["name_conflicts"], metadata["renamed"])
		if metadata["renamed"] != 0 {
			status = checkFail
		}
		report.add("重名策略执行", status, detail)
	default:
		report.add("重名策略执行", checkWarn, "步骤记录缺少重名策略")
	}
}
