package singletenant

import "fmt"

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
		if env.DryRun {
			return 0, nil, nil
		}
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
		if env.DryRun {
			return 0, nil
		}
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
		if env.DryRun {
			return 0, nil
		}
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
		if env.DryRun {
			return 0, nil
		}
		return 0, fmt.Errorf("缺少表/列 %s.%s，无法核对引用；preflight 要求 schema 已到预期版本",
			table, column)
	}
	var n int64
	if err := env.DB.Table(table).Where(column+" IN ?", values).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 %s 失败：%w", table, err)
	}
	return n, nil
}
