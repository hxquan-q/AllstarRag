package singletenant

import (
	"context"
	"fmt"
	"strings"
)

// runTenantDeleteGates 是 apply 前的全部只读门禁；任一失败即停止，不写任何数据。
func runTenantDeleteGates(ctx context.Context, env *Env, plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		if err := AssertNotProtected(target.ID); err != nil {
			return err
		}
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
	if err := gateReferenceConsistency(env, plan); err != nil {
		return err
	}
	return gateActiveMembership(env)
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

// gatePrefixReferences 要求「非待删行」仍引用待删空间路径前缀的数量为 0，
// 直接复用 T16 的 CountTenantPrefixReferences（含无 tenant_id 的正文表）。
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
// 且待删资源不存在「被保护空间共享引用」的跨租户行。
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
	return nil
}

// gateCrossTenantShares 防止删掉被保护空间仍在共享引用的资源。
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
                  AND EXISTS (SELECT 1 FROM knowledge_bases kb
                      WHERE kb.id = s.knowledge_base_id AND kb.tenant_id IN ?)`,
		},
		{
			label:  "agent_shares",
			parent: "custom_agents",
			query: `SELECT COUNT(*) FROM agent_shares s
                WHERE s.source_tenant_id IN ?
                  AND EXISTS (SELECT 1 FROM custom_agents a
                      WHERE a.id = s.agent_id AND a.tenant_id IN ?)`,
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
		if !exists || !parentExists {
			continue
		}
		var n int64
		args := shareArgs(targets)
		if err := env.DB.Raw(check.query, args...).Scan(&n).Error; err != nil {
			return fmt.Errorf("检查 %s 跨租户引用失败：%w", check.label, err)
		}
		if n > 0 {
			return fmt.Errorf("%s 有 %d 行被保护空间引用待删资源；先解除共享再删除", check.label, n)
		}
	}
	return nil
}

// shareArgs 生成「保护空间 in ?」与「待删空间 in ?」两组参数。
func shareArgs(targets []uint64) []any {
	return []any{ProtectedTenantIDs, targets}
}

// gateActiveMembership 确认 10000/10024 的 active 成员按 (user_id) 唯一，
// 避免重复行让后续按用户查询产生歧义。
func gateActiveMembership(env *Env) error {
	for _, tenantID := range ProtectedTenantIDs {
		exists, err := tableExists(env, "tenant_members")
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("tenant_members 表不存在；preflight 要求 schema 已到预期版本")
		}
		var duplicates int64
		err = env.DB.Raw(`SELECT COUNT(*) FROM (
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

// countOrphanUsers 统计被 T17 跳过、home 仍落在待删空间的账号：
// 非软删用户且没有 10000/10024 的 active 成员关系。精简 schema 缺列时按 0 处理。
func countOrphanUsers(env *Env, targets []uint64) (int64, error) {
	if len(targets) == 0 {
		return 0, nil
	}
	usersReady, err := tableReady(env, "users", "id", "tenant_id")
	if err != nil || !usersReady {
		return 0, err
	}
	conditions := []string{"u.tenant_id IN ?"}
	args := []any{targets}
	hasDeleted, err := tableHasColumn(env, "users", "deleted_at")
	if err != nil {
		return 0, err
	}
	if hasDeleted {
		conditions = append(conditions, "u.deleted_at IS NULL")
	}
	membersReady, err := tableReady(env, "tenant_members", "user_id", "tenant_id", "status")
	if err != nil {
		return 0, err
	}
	if membersReady {
		memberConditions := []string{
			"m.user_id = u.id", "m.tenant_id IN ?", "m.status = 'active'",
		}
		hasMemberDeleted, err := tableHasColumn(env, "tenant_members", "deleted_at")
		if err != nil {
			return 0, err
		}
		if hasMemberDeleted {
			memberConditions = append(memberConditions, "m.deleted_at IS NULL")
		}
		conditions = append(conditions, "NOT EXISTS (SELECT 1 FROM tenant_members m WHERE "+
			strings.Join(memberConditions, " AND ")+")")
		args = append(args, ProtectedTenantIDs)
	}
	var n int64
	query := "SELECT COUNT(*) FROM users u WHERE " + strings.Join(conditions, " AND ")
	if err := env.DB.Raw(query, args...).Scan(&n).Error; err != nil {
		return 0, fmt.Errorf("统计孤儿账号失败：%w", err)
	}
	return n, nil
}

// countSoftDeletedDuplicateMembers 统计「active + 软删」重复成员行（软删副本数）。
func countSoftDeletedDuplicateMembers(env *Env, tenantID uint64) (int64, error) {
	ready, err := tableReady(env, "tenant_members",
		"user_id", "tenant_id", "status", "deleted_at")
	if err != nil || !ready {
		return 0, err
	}
	var n int64
	err = env.DB.Raw(`SELECT COUNT(*) FROM tenant_members
        WHERE tenant_id = ? AND deleted_at IS NOT NULL
          AND user_id IN (
              SELECT user_id FROM tenant_members
              WHERE tenant_id = ? AND status = 'active' AND deleted_at IS NULL)`,
		tenantID, tenantID).Scan(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 10024 重复成员行失败：%w", err)
	}
	return n, nil
}

// applyMemberDuplicateCleanup 删除 10024 中与 active 行重复的软删成员行。
func applyMemberDuplicateCleanup(env *Env) (int64, error) {
	res := env.DB.Exec(`DELETE FROM tenant_members
        WHERE tenant_id = ? AND deleted_at IS NOT NULL
          AND user_id IN (
              SELECT user_id FROM tenant_members
              WHERE tenant_id = ? AND status = 'active' AND deleted_at IS NULL)`,
		ProtectedTenantIDMain, ProtectedTenantIDMain)
	if res.Error != nil {
		return 0, fmt.Errorf("清理 10024 重复成员行失败：%w", res.Error)
	}
	return res.RowsAffected, nil
}

// orphanUserList 返回脱敏后的孤儿账号标识，供 dry-run 列出（最多 limit 个）。
func orphanUserList(env *Env, targets []uint64, limit int) ([]string, error) {
	usersReady, err := tableReady(env, "users", "id", "tenant_id")
	if err != nil || !usersReady {
		return nil, err
	}
	conditions := []string{"u.tenant_id IN ?"}
	args := []any{targets}
	hasDeleted, err := tableHasColumn(env, "users", "deleted_at")
	if err != nil {
		return nil, err
	}
	if hasDeleted {
		conditions = append(conditions, "u.deleted_at IS NULL")
	}
	membersReady, err := tableReady(env, "tenant_members", "user_id", "tenant_id", "status")
	if err != nil {
		return nil, err
	}
	if membersReady {
		memberConditions := []string{
			"m.user_id = u.id", "m.tenant_id IN ?", "m.status = 'active'",
		}
		hasMemberDeleted, err := tableHasColumn(env, "tenant_members", "deleted_at")
		if err != nil {
			return nil, err
		}
		if hasMemberDeleted {
			memberConditions = append(memberConditions, "m.deleted_at IS NULL")
		}
		conditions = append(conditions, "NOT EXISTS (SELECT 1 FROM tenant_members m WHERE "+
			strings.Join(memberConditions, " AND ")+")")
		args = append(args, ProtectedTenantIDs)
	}
	args = append(args, limit)
	var ids []string
	query := "SELECT u.id FROM users u WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY u.id LIMIT ?"
	if err := env.DB.Raw(query, args...).Scan(&ids).Error; err != nil {
		return nil, fmt.Errorf("读取孤儿账号失败：%w", err)
	}
	for index := range ids {
		ids[index] = maskUserIdentifier(ids[index])
	}
	return ids, nil
}
