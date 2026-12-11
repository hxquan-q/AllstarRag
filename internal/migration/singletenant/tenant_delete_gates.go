package singletenant

import (
	"context"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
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
	for _, target := range plan.Targets {
		if err := AssertNotProtected(target.ID); err != nil {
			return err
		}
	}
	if err := gateSupportedProviders(plan); err != nil {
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

// gateOrphanHomeTargets 把「空间下仍有清单外 home 账号 / 待置空数量与清单不符」
// 这两项纯读检查放到删除之前；失败时数据库尚未改动（M5）。
func gateOrphanHomeTargets(env *Env, plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		unexpected, err := countUnexpectedHome(env, target.ID, target.OrphanIDs)
		if err != nil {
			return err
		}
		if unexpected > 0 {
			return fmt.Errorf("空间 %d 下仍有 %d 个未软删账号不在 accept 孤儿清单内；"+
				"先复核 T17 账号并入，不能把清单外账号一起置空", target.ID, unexpected)
		}
		if len(target.OrphanIDs) == 0 {
			continue
		}
		var pending int64
		if err := env.DB.Table("users").
			Where("id IN ? AND tenant_id = ?", target.OrphanIDs, target.ID).
			Count(&pending).Error; err != nil {
			return fmt.Errorf("统计空间 %d 待置空孤儿失败：%w", target.ID, err)
		}
		if pending != 0 && pending != int64(len(target.OrphanIDs)) {
			return fmt.Errorf("空间 %d 的 accept 孤儿清单有 %d 个账号当前 home 不是该空间；"+
				"拒绝部分置空", target.ID, int64(len(target.OrphanIDs))-pending)
		}
	}
	return nil
}

// gateBuiltinPlatformRows 保护 is_builtin 的 mcp_services/models 行：应用按
// tenant_id=? OR is_builtin 全平台可见，直接按 tenant_id 删会破坏内置能力（M11）。
func gateBuiltinPlatformRows(env *Env, plan *tenantDeletePlan) error {
	for _, table := range []string{"mcp_services", "models"} {
		exists, err := tableExists(env, table)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("delete-tenants 缺少表 %s；preflight 要求 schema 已到预期版本", table)
		}
		hasBuiltin, err := tableHasColumn(env, table, "is_builtin")
		if err != nil {
			return err
		}
		if !hasBuiltin {
			return fmt.Errorf("%s 缺少 is_builtin 列，无法保护内置行", table)
		}
		var n int64
		if err := env.DB.Table(table).
			Where("tenant_id IN ? AND is_builtin = ?", plan.AllIDs, true).
			Count(&n).Error; err != nil {
			return fmt.Errorf("统计 %s 内置行失败：%w", table, err)
		}
		if n > 0 {
			return fmt.Errorf("%s 有 %d 行 is_builtin=true 属于待删空间；"+
				"先人工决定迁移/停用，再重跑 delete-tenants", table, n)
		}
	}
	return nil
}

// gateTargetKBStorageOverrides 拒绝「KB 级独立存储/向量实例」未清理就删空间：
// 这些对象不在目标空间默认后端里，按前缀删除覆盖不到（M10）。
func gateTargetKBStorageOverrides(env *Env, plan *tenantDeletePlan) error {
	ready, err := tableReady(env, "knowledge_bases", "id", "tenant_id")
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("knowledge_bases 缺少 id/tenant_id，无法检查 KB 级存储配置")
	}
	for _, column := range []string{"cos_config", "storage_provider_config"} {
		hasColumn, err := tableHasColumn(env, "knowledge_bases", column)
		if err != nil {
			return err
		}
		if !hasColumn {
			continue
		}
		var n int64
		query := fmt.Sprintf(`SELECT COUNT(*) FROM knowledge_bases
            WHERE tenant_id IN ? AND deleted_at IS NULL
              AND %s IS NOT NULL AND CAST(%s AS TEXT) NOT IN ('', '{}', 'null', '[]')`,
			quoteIdentifier(env, column), quoteIdentifier(env, column))
		if err := env.DB.Raw(query, plan.AllIDs).Scan(&n).Error; err != nil {
			return fmt.Errorf("检查 KB.%s 失败：%w", column, err)
		}
		if n > 0 {
			return fmt.Errorf("待删空间有 %d 个 KB 配置了 KB 级 %s；"+
				"先用对应存储工具清理并置空后再删空间", n, column)
		}
	}
	if !tableReadyNoErr(env, "vector_stores", "id", "tenant_id") {
		return fmt.Errorf("缺少 vector_stores 表/列，无法核对 KB 独立 vector_store_id")
	}
	var n int64
	err = env.DB.Raw(`SELECT COUNT(*) FROM knowledge_bases kb
        WHERE kb.tenant_id IN ? AND kb.deleted_at IS NULL
          AND kb.vector_store_id IS NOT NULL AND kb.vector_store_id <> ''
          AND NOT EXISTS (SELECT 1 FROM vector_stores vs
              WHERE vs.id = kb.vector_store_id AND vs.tenant_id IN ?)`,
		plan.AllIDs, plan.AllIDs).Scan(&n).Error
	if err != nil {
		return fmt.Errorf("检查 KB 独立 vector_store_id 失败：%w", err)
	}
	if n > 0 {
		return fmt.Errorf("待删空间有 %d 个 KB 绑定外部/受保护 vector_store；"+
			"先迁移到待删空间自有实例或人工删点后再删空间", n)
	}
	return nil
}

func tableReadyNoErr(env *Env, table string, columns ...string) bool {
	ready, err := tableReady(env, table, columns...)
	return err == nil && ready
}

// gateSharedAttachmentResources 确认 T16 已迁走「同时挂 message 与 knowledge
// binding」的资源；仍在待删空间的说明 migrate-10022 口径不对，T18 删除后会断链（H5）。
func gateSharedAttachmentResources(env *Env, plan *tenantDeletePlan) error {
	if !tableReadyNoErr(env, "resources", "id", "tenant_id") ||
		!tableReadyNoErr(env, "resource_bindings", "resource_id", "owner_type") {
		return fmt.Errorf("缺少 resources/resource_bindings 表/列，无法核对共享附件资源")
	}
	var n int64
	err := env.DB.Raw(`SELECT COUNT(*) FROM resources r
        WHERE r.tenant_id IN ? AND r.deleted_at IS NULL
          AND EXISTS (SELECT 1 FROM resource_bindings b
              WHERE b.resource_id = r.id AND b.owner_type IN ?)
          AND EXISTS (SELECT 1 FROM resource_bindings k
              WHERE k.resource_id = r.id AND k.owner_type = ?)`,
		plan.AllIDs, []string{
			types.ResourceOwnerMessage, types.ResourceOwnerTemporaryDocument,
		}, types.ResourceOwnerKnowledge).Scan(&n).Error
	if err != nil {
		return fmt.Errorf("检查共享附件资源失败：%w", err)
	}
	if n > 0 {
		return fmt.Errorf("待删空间仍有 %d 个资源同时挂 message 与 knowledge binding；"+
			"先重跑 migrate-10022 把这些资源随 KB 迁移，再删空间", n)
	}
	return nil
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

// gateSupportedProviders 在门禁阶段拒绝非 local/minio 的存储，避免 DB 删完才报错。
func gateSupportedProviders(plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		for _, store := range target.Stores {
			if store.Provider != "local" && store.Provider != "minio" {
				return fmt.Errorf("空间 %d 的存储 provider %s 不支持按前缀删除；"+
					"请先用该 provider 工具清理 %s 后重跑", target.ID, store.Provider, target.ObjectPrefix)
			}
		}
	}
	return nil
}

// gateConfirmStorage 要求所有待删空间的存储主机与 --confirm-storage 一致，
// 且与 10024/环境后端一致，避免从/删错误的 MinIO/S3。
func gateConfirmStorage(env *Env, plan *tenantDeletePlan) error {
	expected := strings.TrimSpace(env.ConfirmStorage)
	if expected == "" {
		return fmt.Errorf("delete-tenants --apply 必须带 --confirm-storage=<目标存储 endpoint 主机>；" +
			"请先用 dry-run 核对源/目标存储")
	}
	host := ""
	for _, target := range plan.Targets {
		if len(target.Stores) == 0 {
			return fmt.Errorf("空间 %d 没有可解析的存储后端，拒绝删除对象前缀", target.ID)
		}
		for _, store := range target.Stores {
			current := store.host()
			if current == "" {
				return fmt.Errorf("空间 %d 的存储后端缺少 endpoint，拒绝删除对象前缀", target.ID)
			}
			if host == "" {
				host = current
				continue
			}
			if current != host {
				return fmt.Errorf("待删空间存储主机不一致，请先用 dry-run 核对源/目标存储")
			}
		}
	}
	if host == "" {
		return fmt.Errorf("没有待删空间，无需删除；请确认清单")
	}
	if host != expected {
		return fmt.Errorf("存储确认不一致，请先用 dry-run 核对源/目标存储")
	}
	return nil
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

// gateReferenceConsistency 要求 10024 资源只引用 10024/10000 的模型与 10024 KB，
// 且不存在「待删空间共享资源被保护空间消费」的跨租户行。
func gateReferenceConsistency(env *Env, plan *tenantDeletePlan) error {
	report := &preflightReport{counts: map[string]int64{}}
	if err := checkModelTenantConsistency(env, report); err != nil {
		return err
	}
	if err := checkAgentDangling(env, report); err != nil {
		return err
	}
	if report.failures() > 0 {
		return fmt.Errorf("删除前引用租户一致性检查未通过（%d 项）；"+
			"先修 10024 对非 10024/10000 模型/知识库的引用", report.failures())
	}
	if err := gateCrossTenantShares(env, plan.AllIDs); err != nil {
		return err
	}
	return gateProtectedKBBreakage(env, plan.AllIDs)
}

// gateCrossTenantShares 检查待删空间共享出去、且 10024/10000 是组织成员的共享。
func gateCrossTenantShares(env *Env, targets []uint64) error {
	checks := []struct {
		label  string
		parent string
		query  string
	}{
		{
			label:  "kb_shares",
			parent: "knowledge_bases",
			query: `SELECT COUNT(*) FROM kb_shares s
                WHERE s.source_tenant_id IN ?
                  AND EXISTS (SELECT 1 FROM organization_tenant_members m
                      WHERE m.organization_id = s.organization_id AND m.tenant_id IN ?)`,
		},
		{
			label:  "agent_shares",
			parent: "custom_agents",
			query: `SELECT COUNT(*) FROM agent_shares s
                WHERE s.source_tenant_id IN ?
                  AND EXISTS (SELECT 1 FROM organization_tenant_members m
                      WHERE m.organization_id = s.organization_id AND m.tenant_id IN ?)`,
		},
	}
	for _, check := range checks {
		exists, err := tableExists(env, check.label)
		if err != nil {
			return err
		}
		parentExists, err := tableExists(env, check.parent)
		if err != nil {
			return err
		}
		orgReady, err := tableReady(env, "organization_tenant_members", "organization_id", "tenant_id")
		if err != nil {
			return err
		}
		if !exists || !parentExists || !orgReady {
			return fmt.Errorf("跨租户共享检查缺少表 %s/%s/organization_tenant_members；"+
				"preflight 要求 schema 已到预期版本", check.label, check.parent)
		}
		var n int64
		if err := env.DB.Raw(check.query, targets, ProtectedTenantIDs).Scan(&n).Error; err != nil {
			return fmt.Errorf("检查 %s 跨租户消费失败：%w", check.label, err)
		}
		if n > 0 {
			return fmt.Errorf("%s 有 %d 行：待删空间共享的资源仍被 10000/10024 组织消费；"+
				"先解除共享或迁移资源再删除", check.label, n)
		}
	}
	return nil
}

// gateProtectedKBBreakage 要求 10024 的会话/IM/数据源/收藏/置顶不引用待删 KB。
func gateProtectedKBBreakage(env *Env, targets []uint64) error {
	targetKBs, err := countTargetKBIDs(env, targets)
	if err != nil {
		return err
	}
	if len(targetKBs) == 0 {
		return nil
	}
	checks := []struct {
		label  string
		table  string
		column string
		scope  string
	}{
		{"会话引用待删 KB", "sessions", "knowledge_base_id", "tenant_id"},
		{"IM 渠道引用待删 KB", "im_channels", "knowledge_base_id", "tenant_id"},
		{"数据源引用待删 KB", "data_sources", "knowledge_base_id", "tenant_id"},
		{"置顶引用待删 KB", "user_kb_pins", "kb_id", "tenant_id"},
	}
	for _, check := range checks {
		ready, err := tableReady(env, check.table, check.column, check.scope)
		if err != nil {
			return err
		}
		if !ready {
			return fmt.Errorf("检查 %s 缺少表/列 %s.%s；preflight 要求 schema 已到预期版本",
				check.label, check.table, check.column)
		}
		query := "SELECT COUNT(*) FROM " + quoteIdentifier(env, check.table) +
			" WHERE " + quoteIdentifier(env, check.scope) + " IN ? AND " +
			quoteIdentifier(env, check.column) + " IN ?"
		var n int64
		if err := env.DB.Raw(query, ProtectedTenantIDs, targetKBs).Scan(&n).Error; err != nil {
			return fmt.Errorf("检查 %s 失败：%w", check.label, err)
		}
		if n > 0 {
			return fmt.Errorf("10000/10024 有 %d 处%s；先迁移或清理引用再删除", n, check.label)
		}
	}
	return nil
}

func countTargetKBIDs(env *Env, targets []uint64) ([]string, error) {
	ready, err := tableReady(env, "knowledge_bases", "id", "tenant_id")
	if err != nil || !ready {
		return nil, err
	}
	var ids []string
	if err := env.DB.Table("knowledge_bases").Where("tenant_id IN ?", targets).
		Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("读取待删 KB ID 失败：%w", err)
	}
	return ids, nil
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

// orphanUsersFilter 是孤儿账号的统一口径：home 为空或不在 10000/10024、
// 未软删、且没有 10000/10024 的 active 成员关系。
const orphanUsersFilter = ` FROM users u
    WHERE (u.tenant_id IS NULL OR u.tenant_id NOT IN ?)
      AND u.deleted_at IS NULL
      AND NOT EXISTS (
          SELECT 1 FROM tenant_members m
          WHERE m.user_id = u.id AND m.tenant_id IN ?
            AND m.status = 'active' AND m.deleted_at IS NULL)`

// loadOrphanUsers 返回孤儿账号数量与明细（供 dry-run/审计）。
func loadOrphanUsers(env *Env) (int64, []orphanUser, error) {
	ready, err := tableReady(env, "users", "id", "tenant_id", "deleted_at")
	if err != nil {
		return 0, nil, err
	}
	membersReady, err := tableReady(env, "tenant_members",
		"user_id", "tenant_id", "status", "deleted_at")
	if err != nil {
		return 0, nil, err
	}
	if !ready || !membersReady {
		return 0, nil, fmt.Errorf("users/tenant_members 缺少孤儿账号检查所需表/列；" +
			"preflight 要求 schema 已到预期版本")
	}
	var count int64
	if err := env.DB.Raw("SELECT COUNT(*)"+orphanUsersFilter,
		ProtectedTenantIDs, ProtectedTenantIDs).Scan(&count).Error; err != nil {
		return 0, nil, fmt.Errorf("统计孤儿账号失败：%w", err)
	}
	hasActive, err := tableHasColumn(env, "users", "is_active")
	if err != nil {
		return 0, nil, err
	}
	selectActive := "1"
	if hasActive {
		selectActive = "CASE WHEN u.is_active THEN 1 ELSE 0 END"
	}
	var rows []struct {
		ID       string
		TenantID *int64
		Active   int
	}
	query := "SELECT u.id, u.tenant_id, " + selectActive +
		" AS active" + orphanUsersFilter + " ORDER BY u.id"
	if err := env.DB.Raw(query, ProtectedTenantIDs, ProtectedTenantIDs).Scan(&rows).Error; err != nil {
		return 0, nil, fmt.Errorf("读取孤儿账号失败：%w", err)
	}
	orphans := make([]orphanUser, 0, len(rows))
	for _, row := range rows {
		status := "inactive"
		if row.Active == 1 {
			status = "active"
		}
		orphans = append(orphans, orphanUser{ID: row.ID, Home: row.TenantID, Status: status})
	}
	return count, orphans, nil
}

// countSoftDeletedDuplicateMembers 统计「active + 软删」重复成员行（软删副本数）。
func countSoftDeletedDuplicateMembers(env *Env, tenantID uint64) (int64, error) {
	ready, err := tableReady(env, "tenant_members",
		"user_id", "tenant_id", "status", "deleted_at")
	if err != nil {
		return 0, err
	}
	if !ready {
		return 0, fmt.Errorf("tenant_members 缺少重复成员检查所需列；" +
			"preflight 要求 schema 已到预期版本")
	}
	var n int64
	err = env.DB.Raw("SELECT COUNT(*) FROM tenant_members WHERE "+duplicateMemberPredicate,
		tenantID, tenantID).Scan(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 10024 重复成员行失败：%w", err)
	}
	return n, nil
}

// duplicateMemberPredicate 是重复成员统计与清理共用的唯一条件。
const duplicateMemberPredicate = `tenant_id = ? AND deleted_at IS NOT NULL
    AND user_id IN (
        SELECT user_id FROM tenant_members
        WHERE tenant_id = ? AND status = 'active' AND deleted_at IS NULL)`

// applyMemberDuplicateCleanup 删除 10024 中与 active 行重复的软删成员行。
func applyMemberDuplicateCleanup(env *Env) (int64, error) {
	res := env.DB.Exec("DELETE FROM tenant_members WHERE "+duplicateMemberPredicate,
		ProtectedTenantIDMain, ProtectedTenantIDMain)
	if res.Error != nil {
		return 0, fmt.Errorf("清理 10024 重复成员行失败：%w", res.Error)
	}
	return res.RowsAffected, nil
}

// planCrossTenantDeletes 是 dry-run 的跨租户清理计数。
func planCrossTenantDeletes(env *Env, targets []uint64) (map[string]int64, error) {
	counts := map[string]int64{}
	shares := []struct{ key, table string }{
		{"kb_shares", "kb_shares"},
		{"agent_shares", "agent_shares"},
		{"disabled_shares", "tenant_disabled_shared_agents"},
	}
	for _, item := range shares {
		exists, err := tableExists(env, item.table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		var n int64
		if err := env.DB.Table(item.table).Where("source_tenant_id IN ?", targets).
			Count(&n).Error; err != nil {
			return nil, fmt.Errorf("统计 %s 失败：%w", item.table, err)
		}
		counts[item.key] = n
	}
	if orgs, err := countOwnedOrganizations(env, targets); err == nil {
		counts["organizations"] = orgs
	} else {
		return nil, err
	}
	if targetKBs, err := countTargetKBIDs(env, targets); err == nil && len(targetKBs) > 0 {
		if n, err := countTableIn(env, "user_resource_favorites", "resource_id", targetKBs); err == nil {
			counts["kb_favorites"] = n
		} else {
			return nil, err
		}
		if n, err := countTableIn(env, "user_kb_pins", "kb_id", targetKBs); err == nil {
			counts["kb_pins"] = n
		} else {
			return nil, err
		}
	}
	return counts, nil
}

func countOwnedOrganizations(env *Env, targets []uint64) (int64, error) {
	ready, err := tableReady(env, "organizations", "owner_tenant_id")
	if err != nil {
		return 0, err
	}
	if !ready {
		return 0, fmt.Errorf("organizations 缺少 owner_tenant_id，无法统计待删组织")
	}
	var n int64
	if err := env.DB.Table("organizations").Where("owner_tenant_id IN ?", targets).
		Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计待删组织失败：%w", err)
	}
	return n, nil
}

func countTableIn(env *Env, table, column string, values []string) (int64, error) {
	ready, err := tableReady(env, table, column)
	if err != nil {
		return 0, err
	}
	if !ready {
		return 0, fmt.Errorf("缺少表/列 %s.%s，无法核对引用；preflight 要求 schema 已到预期版本",
			table, column)
	}
	var n int64
	if err := env.DB.Table(table).Where(column+" IN ?", values).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 %s 失败：%w", table, err)
	}
	return n, nil
}
