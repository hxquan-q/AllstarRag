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

// prepareT16Metadata 读取或采集 baseline / plan 身份：
//   - baseline 必须在首次 apply、任何归属改写之前采集并落库；重跑只读已存值。
//   - 迁移已开始却没有 baseline 时拒绝静默重建（此时 10024 已含迁入 KB）。
//   - dry-run 只在内存里传阅 baseline，不写步骤表。
func prepareT16Metadata(
	env *Env, plan *tenant10022Plan,
) (baseline, identity map[string]int64, notes []string, err error) {
	if env.DryRun && len(env.T16Baseline) > 0 {
		baseline = env.T16Baseline
	} else {
		baseline, err = ensureT16Baseline(env)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	identity = t16PlanIdentity(plan)
	previous, hasPrevious, err := loadStepMetadata(env, t16PlanStep)
	if err != nil {
		return nil, nil, nil, err
	}
	if hasPrevious {
		mergeCounts(previous, identity)
		identity = previous
	} else if rec, recErr := env.loadStep("migrate-10022"); recErr == nil && rec != nil {
		// 兼容旧版本已写入的完成 metadata（没有 plan 子步骤时）。
		legacy := map[string]int64{}
		if json.Unmarshal([]byte(rec.Metadata), &legacy) == nil {
			mergeIdentityCounts(legacy, identity)
			mergeCounts(legacy, identity)
			identity = legacy
		}
	}
	if !env.DryRun {
		if err := persistStepMetadata(env, t16PlanStep, identity); err != nil {
			return nil, nil, nil, err
		}
	}
	notes = append(notes, fmt.Sprintf("[baseline] 10024 迁移前 KB %d、agent %d（只绑这些 + 本次迁入 KB）",
		countPrefix(baseline, "baseline_kb_"), countPrefix(baseline, "baseline_agent_")))
	notes = append(notes, fmt.Sprintf("[plan] 本次迁移 KB %d、agent %d",
		countPrefix(identity, "kb_id_"), countPrefix(identity, "agent_id_")))
	return baseline, identity, notes, nil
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
