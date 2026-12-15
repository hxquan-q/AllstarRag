package singletenant

import (
	"context"
	"fmt"
	"strings"
)

// orphanUser 是一个被显式接受的孤儿账号。Home 为 nil 表示 home 为空。
type orphanUser struct {
	ID     string
	Home   *int64
	Status string
}

// runTenantDeleteGates 是 apply 前的全部只读门禁；任一失败即停止，不写任何数据。
func runTenantDeleteGates(ctx context.Context, env *Env, plan *tenantDeletePlan) error {
	if err := gatePrerequisiteSteps(env); err != nil {
		return err
	}
	if err := requireDeleteSchema(env); err != nil {
		return err
	}
	if err := gateResidualYunzhijiaEmployees(env, plan); err != nil {
		return err
	}
	for _, target := range plan.Targets {
		if err := AssertNotProtected(target.ID); err != nil {
			return err
		}
	}
	if err := gateSupportedProviders(plan); err != nil {
		return err
	}
	if err := gateTargetObjectPaths(plan); err != nil {
		return err
	}
	if err := gateMarkerBaseIdentity(env, plan); err != nil {
		return err
	}
	if err := gateMarkerLocalFileCount(env, plan); err != nil {
		return err
	}
	if err := gateLocalBasePopulated(env, plan); err != nil {
		return err
	}
	if err := gateActiveMissingAllowed(env, plan); err != nil {
		return err
	}
	if err := gateConfirmStorage(env, plan); err != nil {
		return err
	}
	if err := gatePrefixReferences(ctx, env, plan); err != nil {
		return err
	}
	if err := gateOrphanUsers(env, plan); err != nil {
		return err
	}
	if err := gateOrphanHomeTargets(env, plan); err != nil {
		return err
	}
	if err := gateBuiltinPlatformRows(env, plan); err != nil {
		return err
	}
	if err := gateTargetKBStorageOverrides(env, plan); err != nil {
		return err
	}
	if err := gateSharedAttachmentResources(env, plan); err != nil {
		return err
	}
	if err := gateReferenceConsistency(env, plan); err != nil {
		return err
	}
	return gateActiveMembership(env)
}

// gatePrerequisiteSteps 要求前置迁移步骤全部完成，避免漏跑后直接删掉
// 人力 KB / 41 个模型 / 账号。
func gatePrerequisiteSteps(env *Env) error {
	steps := []string{
		"migrate-models", "migrate-10022", "bootstrap-groups", "merge-users", "transfer-owner",
	}
	for _, name := range steps {
		rec, err := env.loadStep(name)
		if err != nil {
			return err
		}
		if rec == nil || rec.Status != StepStatusCompleted {
			return fmt.Errorf("前置步骤 %s 未完成；delete-tenants 拒绝执行（先跑完迁移链）", name)
		}
	}
	return nil
}

// requireDeleteSchema 要求真实 schema 具备删除依赖的表/列；缺任何一项直接 FAIL。
func requireDeleteSchema(env *Env) error {
	required := [][2]string{
		{"tenants", "id"},
		{"users", "id"},
		{"users", "tenant_id"},
		{"users", "deleted_at"},
		{"tenant_members", "user_id"},
		{"tenant_members", "tenant_id"},
		{"tenant_members", "status"},
		{"tenant_members", "deleted_at"},
		{"knowledge_bases", "tenant_id"},
		{"knowledges", "tenant_id"},
		{"sessions", "tenant_id"},
		{"audit_logs", "tenant_id"},
	}
	for _, item := range required {
		ready, err := tableReady(env, item[0], item[1])
		if err != nil {
			return err
		}
		if !ready {
			return fmt.Errorf("delete-tenants 缺少表/列 %s.%s；preflight 要求 schema 已到预期版本",
				item[0], item[1])
		}
	}
	return nil
}

// gateResidualYunzhijiaEmployees 拒绝在待删空间仍有云之家员工行时删除：
// 这些行的 user_id 关联一旦随空间删掉，下一轮同步会重复建号、人力登录断链。
// 必须先跑 T16（migrate-10022）把员工重归属到 10024。
func gateResidualYunzhijiaEmployees(env *Env, plan *tenantDeletePlan) error {
	exists, err := tableExists(env, "yunzhijia_employees")
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("yunzhijia_employees 表不存在，无法确认员工归属")
	}
	var n int64
	if err := env.DB.Table("yunzhijia_employees").
		Where("tenant_id IN ?", plan.AllIDs).Count(&n).Error; err != nil {
		return fmt.Errorf("统计待删空间云之家员工失败：%w", err)
	}
	if n > 0 {
		return fmt.Errorf("待删空间的 yunzhijia_employees 仍有 %d 行；"+
			"先跑 migrate-10022（T16）把员工重归属到 10024；"+
			"其他空间的员工行需人工处理，再执行 delete-tenants", n)
	}
	return nil
}

// gateSupportedProviders 在门禁阶段拒绝非 local/minio 的存储，避免 DB 删完才报错。
func gateSupportedProviders(plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			continue
		}
		for _, store := range target.Stores {
			if store.Provider != "local" && store.Provider != "minio" {
				return fmt.Errorf("空间 %d 的存储 provider %s 不支持按前缀删除；"+
					"请先用该 provider 工具清理 %s 后重跑", target.ID, store.Provider, target.ObjectPrefix)
			}
		}
	}
	return nil
}

// gateConfirmStorage 要求实际使用的远端存储主机与 --confirm-storage 一致，
// 且所有使用的远端 store 主机一致；local 可与同一远端主机共存，纯 local 要求 local。
// 对象阶段已完成（objects-done 标记）的空间跳过对象门禁（M3）。
func gateConfirmStorage(env *Env, plan *tenantDeletePlan) error {
	activeTargets := make([]tenantDeleteTarget, 0, len(plan.Targets))
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			continue
		}
		activeTargets = append(activeTargets, target)
	}
	if len(activeTargets) == 0 {
		// 已全部删除后的重跑 / 对象阶段已完成：没有空间要检查对象存储（H-1/M3）。
		return nil
	}
	expected := strings.TrimSpace(env.ConfirmStorage)
	if expected == "" {
		return fmt.Errorf("delete-tenants --apply 必须带 --confirm-storage=<目标存储 endpoint 的 host:port>" +
			"（例 minio:9000；local 填 local）；请先用 dry-run 核对源/目标存储")
	}
	remoteHost := ""
	sawLocal := false
	sawStore := false
	for _, target := range activeTargets {
		if len(target.Stores) == 0 {
			return fmt.Errorf("空间 %d 没有可解析的存储后端，拒绝删除对象前缀", target.ID)
		}
		for _, store := range target.Stores {
			current := store.host()
			if current == "" {
				return fmt.Errorf("空间 %d 的存储后端缺少 endpoint，拒绝删除对象前缀", target.ID)
			}
			sawStore = true
			if store.Provider == "local" {
				sawLocal = true
				continue
			}
			if remoteHost == "" {
				remoteHost = current
				continue
			}
			if current != remoteHost {
				return fmt.Errorf("待删空间存储主机不一致，请先用 dry-run 核对源/目标存储")
			}
		}
		if planSpaceMinioRecords(plan, target.ID) > 0 &&
			!targetHasMinioHost(target, expected) {
			return fmt.Errorf("空间 %d 含 minio:// 记录但其存储 host 与确认值 %s 不一致，拒绝删除",
				target.ID, expected)
		}
	}
	if !sawStore {
		return fmt.Errorf("没有待删空间，无需删除；请确认清单")
	}
	if remoteHost != "" {
		if remoteHost != expected {
			return fmt.Errorf("存储确认不一致（--confirm-storage 需填 host:port，以 dry-run 打印的 host= 为准），" +
				"请先用 dry-run 核对源/目标存储")
		}
		return nil
	}
	if !sawLocal || expected != "local" {
		return fmt.Errorf("存储确认不一致（--confirm-storage 需填 host:port，以 dry-run 打印的 host= 为准），" +
			"请先用 dry-run 核对源/目标存储")
	}
	return nil
}

func targetHasMinioHost(target tenantDeleteTarget, host string) bool {
	for _, store := range target.Stores {
		if store.Provider == "minio" && store.host() == host {
			return true
		}
	}
	return false
}

// gatePrefixReferences 要求「非待删行」仍引用待删空间路径前缀的数量为 0。
func gatePrefixReferences(ctx context.Context, env *Env, plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		report, err := CountTenantPrefixReferences(ctx, env, target.ID, plan.AllIDs)
		if err != nil {
			return err
		}
		if report.Retained > 0 {
			return fmt.Errorf("空间 %d 仍被非待删数据引用路径前缀 %d 处（%s），"+
				"先修引用或迁移后再删除", target.ID, report.Retained,
				pathColumnSummary(report.Columns))
		}
	}
	return nil
}

// gateOrphanUsers 要求显式接受的数量与实际孤儿账号数完全一致。
func gateOrphanUsers(env *Env, plan *tenantDeletePlan) error {
	if plan.OrphanUsers == env.AcceptOrphanUsers {
		return nil
	}
	return fmt.Errorf("孤儿账号 %d 个，--accept-orphan-users=%d 不一致；"+
		"请先处理这些账号（加回 10024）或用 --accept-orphan-users=%d 显式接受",
		plan.OrphanUsers, env.AcceptOrphanUsers, plan.OrphanUsers)
}

// gateActiveMembership 确认 10000/10024 的 active 成员按 (user_id) 唯一。
func gateActiveMembership(env *Env) error {
	for _, tenantID := range ProtectedTenantIDs {
		var duplicates int64
		err := env.DB.Raw(`SELECT COUNT(*) FROM (
            SELECT user_id FROM tenant_members
            WHERE tenant_id = ? AND status = 'active' AND deleted_at IS NULL
            GROUP BY user_id HAVING COUNT(*) > 1) d`, tenantID).Scan(&duplicates).Error
		if err != nil {
			return fmt.Errorf("检查空间 %d active 成员唯一性失败：%w", tenantID, err)
		}
		if duplicates > 0 {
			return fmt.Errorf("空间 %d 有 %d 个用户存在多条 active 成员行；先人工收敛再删除",
				tenantID, duplicates)
		}
	}
	return nil
}
