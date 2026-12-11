package singletenant

import (
	"encoding/json"
	"fmt"
	"strings"
)

// T16 的两份「迁移前」身份记录：
//   - baseline：首次 apply 之前 10024 已存在的 KB/agent 清单，bootstrap 只绑
//     这份清单 + 本次迁入的人力 KB，避免 --rerun 把之后新建的私有 KB 公开；
//   - plan：本次计划迁移的 KB/agent 身份，供提交后 markCompleted 失败或
//     --rerun 时恢复 metadata，不被空计划覆盖（H3）。
const (
	t16BaselineStep = "migrate-10022:baseline"
	t16PlanStep     = "migrate-10022:plan"
)

func loadStepMetadata(env *Env, step string) (map[string]int64, bool, error) {
	if !env.StepsTableExists() {
		return nil, false, nil
	}
	rec, err := env.loadStep(step)
	if err != nil {
		return nil, false, err
	}
	if rec == nil || strings.TrimSpace(rec.Metadata) == "" {
		return nil, false, nil
	}
	meta := map[string]int64{}
	if err := json.Unmarshal([]byte(rec.Metadata), &meta); err != nil {
		return nil, false, nil
	}
	return meta, true, nil
}

func persistStepMetadata(env *Env, step string, metadata map[string]int64) error {
	if err := env.ensureStepsTable(); err != nil {
		return err
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("序列化 %s metadata 失败：%w", step, err)
	}
	if err := env.markRunning(step); err != nil {
		return err
	}
	return env.markCompleted(step, string(raw))
}

// prepareT16Metadata 读取或采集 baseline / plan 计划计数：
//   - baseline 必须在首次 apply、任何归属改写之前采集并落库；重跑只读已存值。
//   - plan 子步骤在首次 apply、事务之前写入**完整计划计数 + 身份**
//     （source_*/target_before_*/embeddings_* /kb_id_*/agent_id_*）。重跑整组复用，
//     不再逐键「0 保留旧值」——否则 source 与 target_before 会重复计数（N-H1）。
//   - 迁移已开始却没有 baseline 时拒绝静默重建（此时 10024 已含迁入 KB）。
//   - dry-run 只在内存里传阅 baseline，不写步骤表。
func prepareT16Metadata(
	env *Env, plan *tenant10022Plan,
) (baseline, planMeta map[string]int64, notes []string, err error) {
	if env.DryRun && len(env.T16Baseline) > 0 {
		baseline = env.T16Baseline
	} else {
		baseline, err = ensureT16Baseline(env)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	planMeta = tenant10022PlanCounts(env, plan)
	mergeCounts(planMeta, t16PlanIdentity(plan))
	previous, hasPrevious, err := loadStepMetadata(env, t16PlanStep)
	if err != nil {
		return nil, nil, nil, err
	}
	current := planMeta
	pending := len(plan.IDs) > 0 || len(plan.MigratedAgents) > 0
	switch {
	case pending:
		// 源空间仍有待迁行 = 事务尚未提交：本次计划才是实际要迁的数据，
		// 覆盖 plan 子步骤（首次 confirm/复制失败后源数据可能已变化）。
		planMeta = current
		if hasPrevious {
			notes = append(notes, "[plan] 源仍有待迁行，按本次计划更新 plan 计数")
		}
	case hasPrevious:
		// 源已空 = 事务已提交：整组沿用首次计划，避免重复计数/丢失计数。
		planMeta = previous
		notes = append(notes, "[plan] 源已空，复用首次 apply 前的计划计数（不重取）")
	case legacyIdentityAvailable(env):
		// 兼容旧版本只有 migrate-10022 完成 metadata、没有 plan 子步骤的环境。
		if legacy, ok, _ := completedStepCounts(env, "migrate-10022"); ok {
			merged := map[string]int64{}
			mergeCounts(merged, legacy)
			mergeIdentityCounts(merged, current)
			mergeCounts(merged, current)
			planMeta = merged
		}
	}
	if !env.DryRun {
		if err := persistStepMetadata(env, t16PlanStep, planMeta); err != nil {
			return nil, nil, nil, err
		}
	}
	notes = append(notes, fmt.Sprintf("[baseline] 10024 迁移前 KB %d、agent %d（只绑这些 + 本次迁入 KB）",
		countPrefix(baseline, "baseline_kb_"), countPrefix(baseline, "baseline_agent_")))
	notes = append(notes, fmt.Sprintf("[plan] 计划迁移 KB %d、agent %d；source_resources=%d",
		countPrefix(planMeta, "kb_id_"), countPrefix(planMeta, "agent_id_"), planMeta["source_resources"]))
	return baseline, planMeta, notes, nil
}

func legacyIdentityAvailable(env *Env) bool {
	rec, err := env.loadStep("migrate-10022")
	if err != nil || rec == nil || strings.TrimSpace(rec.Metadata) == "" {
		return false
	}
	meta := map[string]int64{}
	if json.Unmarshal([]byte(rec.Metadata), &meta) != nil {
		return false
	}
	return countPrefix(meta, "kb_id_") > 0 || countPrefix(meta, "agent_id_") > 0
}

func ensureT16Baseline(env *Env) (map[string]int64, error) {
	if baseline, ok, err := loadStepMetadata(env, t16BaselineStep); err != nil {
		return nil, err
	} else if ok {
		return baseline, nil
	}
	if !env.DryRun {
		if _, started, _ := loadStepMetadata(env, t16PlanStep); started {
			return nil, fmt.Errorf(
				"%s 缺失：migrate-10022 已开始，无法在迁移后重建 10024 迁移前 KB/agent 基线；"+
					"请人工核对基线后再执行 bootstrap-groups", t16BaselineStep)
		}
	}
	baseline, err := computeTargetBaseline(env)
	if err != nil {
		return nil, err
	}
	if !env.DryRun {
		if err := persistStepMetadata(env, t16BaselineStep, baseline); err != nil {
			return nil, err
		}
	}
	return baseline, nil
}

func computeTargetBaseline(env *Env) (map[string]int64, error) {
	baseline := map[string]int64{}
	var kbIDs []string
	if err := env.DB.Table("knowledge_bases").
		Where("tenant_id = ? AND deleted_at IS NULL", env.TargetTenantID).
		Order("id").Pluck("id", &kbIDs).Error; err != nil {
		return nil, fmt.Errorf("采集 10024 迁移前 KB 基线失败：%w", err)
	}
	for _, id := range kbIDs {
		baseline["baseline_kb_"+id] = 1
	}
	agents, err := listCustomAgentIDs(env)
	if err != nil {
		return nil, err
	}
	for _, id := range agents {
		baseline["baseline_agent_"+id] = 1
	}
	return baseline, nil
}

func t16PlanIdentity(plan *tenant10022Plan) map[string]int64 {
	identity := map[string]int64{"kb_migrated": int64(len(plan.IDs))}
	for _, id := range plan.IDs {
		identity["kb_id_"+id] = 1
	}
	for _, agent := range plan.MigratedAgents {
		identity["agent_id_"+agent.ID] = 1
	}
	return identity
}

func mergeCounts(dst, src map[string]int64) {
	for key, value := range src {
		dst[key] = value
	}
}

// mergePlanCounts 只把 verify 对账所需的计划计数覆盖到本次结果：
// source_*/target_before_*/embeddings_*/kb_id_*/agent_id_。运行期计数
// （kb_migrated/objects_copied/etc）保持本次值，幂等重跑仍显示 0 迁移。
func mergePlanCounts(dst, src map[string]int64) {
	for key, value := range src {
		switch {
		case strings.HasPrefix(key, "source_"),
			strings.HasPrefix(key, "target_before_"),
			strings.HasPrefix(key, "embeddings_"),
			strings.HasPrefix(key, "kb_id_"),
			strings.HasPrefix(key, "agent_id_"):
			dst[key] = value
		}
	}
}

// mergeIdentityCounts 只补身份字段（kb_id_/agent_id_），不覆盖计数。
func mergeIdentityCounts(dst, src map[string]int64) {
	for key, value := range src {
		if strings.HasPrefix(key, "kb_id_") || strings.HasPrefix(key, "agent_id_") {
			dst[key] = value
		}
	}
}

func countPrefix(meta map[string]int64, prefix string) int64 {
	var n int64
	for key := range meta {
		if strings.HasPrefix(key, prefix) {
			n++
		}
	}
	return n
}

// baselineIDs 从 metadata 中提取指定前缀的 ID 列表。
func baselineIDs(meta map[string]int64, prefix string) []string {
	var ids []string
	for key, value := range meta {
		if value != 0 && strings.HasPrefix(key, prefix) {
			ids = append(ids, strings.TrimPrefix(key, prefix))
		}
	}
	return ids
}
