package singletenant

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// checkT18Deletion 校验 delete-tenants 的结果：空间只剩 10000/10024、
// 无 tenant_id 子表残留、孤儿账号等于显式接受数量、对象前缀残留为 0、
// 10000/10024 行数不变。从未开始时只 WARN；已开始但未完成必须 FAIL（N-M1）。
func checkT18Deletion(ctx context.Context, env *Env, report *preflightReport) error {
	exists, completed, err := deleteTenantsState(env)
	if err != nil {
		return err
	}
	if !exists {
		report.add("T18 空间删除", checkWarn, "delete-tenants 尚未开始，跳过删除结果校验（残留预期 WARN）")
		return nil
	}
	if !completed {
		report.add("T18 空间删除", checkFail,
			"delete-tenants 已开始但未完成（failed/running）；先重跑到 completed 再 verify")
		return nil
	}
	meta, done, err := completedStepCounts(env, deleteStepName)
	if err != nil {
		return err
	}
	if !done {
		report.add("T18 空间删除", checkFail, "delete-tenants 状态异常：非 completed")
		return nil
	}
	targets := targetIDsFromMeta(meta)
	report.count("t18_targets", int64(len(targets)))
	if err := checkT18Tenants(env, report); err != nil {
		return err
	}
	if err := checkT18ChildResiduals(env, report); err != nil {
		return err
	}
	if err := checkT18Orphans(env, report, meta); err != nil {
		return err
	}
	if err := checkT18Objects(env, report, meta, targets); err != nil {
		return err
	}
	checkT18OrphanObjects(ctx, env, report)
	return checkT18ProtectedCounts(env, report, meta)
}

func targetIDsFromMeta(meta map[string]int64) []uint64 {
	var ids []uint64
	for key := range meta {
		if !strings.HasPrefix(key, targetMetaPrefix) {
			continue
		}
		id, err := strconv.ParseUint(strings.TrimPrefix(key, targetMetaPrefix), 10, 64)
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func checkT18Tenants(env *Env, report *preflightReport) error {
	var residual int64
	if err := env.DB.Table("tenants").Where("id NOT IN ?", ProtectedTenantIDs).
		Count(&residual).Error; err != nil {
		return fmt.Errorf("统计 tenants 残留失败：%w", err)
	}
	status := checkPass
	if residual > 0 {
		status = checkFail
	}
	report.count("tenants.residual", residual)
	report.add("T18 tenants 残留", status, fmt.Sprintf("%d（应只剩 10000/10024）", residual))
	return nil
}

// t18ChildResidualChecks 覆盖没有 tenant_id、只能按父表判断残留的子表。
var t18ChildResidualChecks = []struct {
	name  string
	table string
	query string
	args  func() []any
}{
	{
		name: "message_artifacts", table: "message_artifacts",
		query: `SELECT COUNT(*) FROM message_artifacts
            WHERE NOT EXISTS (SELECT 1 FROM sessions s
                WHERE s.id = message_artifacts.session_id AND s.tenant_id IN ?)`,
	},
	{
		name: "knowledge_processing_spans", table: "knowledge_processing_spans",
		query: `SELECT COUNT(*) FROM knowledge_processing_spans
            WHERE NOT EXISTS (SELECT 1 FROM knowledges k
                WHERE k.id = knowledge_processing_spans.knowledge_id AND k.tenant_id IN ?)`,
	},
	{
		name: "knowledge_tag_relations", table: "knowledge_tag_relations",
		query: `SELECT COUNT(*) FROM knowledge_tag_relations r
            WHERE NOT EXISTS (SELECT 1 FROM knowledges k
                    WHERE k.id = r.knowledge_id AND k.tenant_id IN ?)
               OR NOT EXISTS (SELECT 1 FROM knowledge_tags t
                    WHERE t.id = r.tag_id AND t.tenant_id IN ?)`,
		args: func() []any { return []any{ProtectedTenantIDs, ProtectedTenantIDs} },
	},
	{
		name: "resource_access_grants", table: "resource_access_grants",
		query: `SELECT COUNT(*) FROM resource_access_grants
            WHERE NOT EXISTS (SELECT 1 FROM resources r
                WHERE r.id = resource_access_grants.resource_id AND r.tenant_id IN ?)`,
	},
	{
		name: "session_sandbox_assignments", table: "session_sandbox_assignments",
		query: `SELECT COUNT(*) FROM session_sandbox_assignments
            WHERE NOT EXISTS (SELECT 1 FROM sessions s
                WHERE s.id = session_sandbox_assignments.session_id AND s.tenant_id IN ?)`,
	},
	{
		name: "browser_task_interruptions", table: "browser_task_interruptions",
		query: `SELECT COUNT(*) FROM browser_task_interruptions
            WHERE NOT EXISTS (SELECT 1 FROM sessions s
                WHERE s.id = browser_task_interruptions.session AND s.tenant_id IN ?)`,
	},
	{
		name: "browser_devices", table: "browser_devices",
		query: `SELECT COUNT(*) FROM browser_devices WHERE tenant NOT IN ?`,
	},
	{
		name: "browser_pairings", table: "browser_pairings",
		query: `SELECT COUNT(*) FROM browser_pairings WHERE tenant NOT IN ?`,
	},
	{
		name: "sandbox_user_machines", table: "sandbox_user_machines",
		query: `SELECT COUNT(*) FROM sandbox_user_machines WHERE owner_tenant_id NOT IN ?`,
	},
	{
		name: "kb_shares.source", table: "kb_shares",
		query: `SELECT COUNT(*) FROM kb_shares WHERE source_tenant_id NOT IN ?`,
	},
	{
		name: "agent_shares.source", table: "agent_shares",
		query: `SELECT COUNT(*) FROM agent_shares WHERE source_tenant_id NOT IN ?`,
	},
	{
		name: "tenant_disabled_shared_agents.source", table: "tenant_disabled_shared_agents",
		query: `SELECT COUNT(*) FROM tenant_disabled_shared_agents WHERE source_tenant_id NOT IN ?`,
	},
}

func checkT18ChildResiduals(env *Env, report *preflightReport) error {
	for _, check := range t18ChildResidualChecks {
		exists, err := tableExists(env, check.table)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("T18 残留检查缺少表 %s；preflight 要求 schema 已到预期版本",
				check.table)
		}
		var n int64
		args := []any{ProtectedTenantIDs}
		if check.args != nil {
			args = check.args()
		}
		if err := env.DB.Raw(check.query, args...).Scan(&n).Error; err != nil {
			return fmt.Errorf("统计 %s 残留失败：%w", check.name, err)
		}
		status := checkPass
		if n > 0 {
			status = checkFail
		}
		report.count("t18_residual_"+check.name, n)
		report.add("T18 残留 "+check.name, status, fmt.Sprintf("%d", n))
	}
	return checkT18Organizations(env, report)
}

func checkT18Organizations(env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "organizations")
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("T18 残留检查缺少表 organizations；preflight 要求 schema 已到预期版本")
	}
	hasOwner, err := tableHasColumn(env, "organizations", "owner_tenant_id")
	if err != nil {
		return err
	}
	if !hasOwner {
		return fmt.Errorf("organizations 缺少 owner_tenant_id，无法检查残留")
	}
	var n int64
	if err := env.DB.Raw(`SELECT COUNT(*) FROM organizations
        WHERE owner_tenant_id NOT IN ? AND owner_tenant_id <> 0`,
		ProtectedTenantIDs).Scan(&n).Error; err != nil {
		return fmt.Errorf("统计 organizations 残留失败：%w", err)
	}
	status := checkPass
	if n > 0 {
		status = checkFail
	}
	report.count("t18_residual_organizations", n)
	report.add("T18 残留 organizations", status, fmt.Sprintf("%d", n))
	return nil
}

func checkT18Orphans(env *Env, report *preflightReport, meta map[string]int64) error {
	found := meta[orphanFoundKey]
	accepted := meta[orphanAcceptedKey]
	actual, _, err := loadOrphanUsers(env)
	if err != nil {
		return err
	}
	status := checkPass
	detail := fmt.Sprintf("删除前 %d，接受 %d，删除后 %d", found, accepted, actual)
	if found != accepted || actual != accepted {
		status = checkFail
		detail += "；数量不一致"
	}
	report.count(orphanFoundKey, found)
	report.count(orphanAcceptedKey, accepted)
	report.count("t18_orphans_after", actual)
	report.add("T18 孤儿账号", status, detail)
	return nil
}

func checkT18Objects(
	env *Env, report *preflightReport, meta map[string]int64, targets []uint64,
) error {
	residual, ok := meta["object_residual"]
	status := checkPass
	detail := fmt.Sprintf("对象残留 %d", residual)
	if !ok {
		status = checkWarn
		detail = "步骤 metadata 缺少 object_residual，跳过对象残留核对"
	} else if residual > 0 {
		status = checkFail
	}
	report.count("t18_object_residual", residual)
	report.add("T18 对象前缀残留", status, detail)
	if len(targets) == 0 {
		return nil
	}
	stores, notes, err := resolveVerifyObjectStores(env)
	if err != nil {
		report.add("T18 对象在线复检", checkWarn, err.Error())
		return nil
	}
	for _, note := range notes {
		report.add("T18 对象在线复检", checkWarn, note)
	}
	var onlineResidual int64
	for _, targetID := range targets {
		n, err := countTenantObjectsOnStores(stores, targetID)
		if err != nil {
			report.add("T18 对象在线复检", checkWarn,
				fmt.Sprintf("空间 %d 在线复检失败：%v", targetID, err))
			continue
		}
		onlineResidual += n
	}
	report.count("t18_object_online_residual", onlineResidual)
	status = checkPass
	if onlineResidual > 0 {
		status = checkFail
	}
	report.add("T18 对象在线复检", status, fmt.Sprintf("%d（10024/环境后端前缀）", onlineResidual))
	return nil
}

// crossTenantChangedTables 是 T18 会合法改动的保护空间表（清理跨租户共享/组织/
// 收藏置顶），不参与「10000/10024 行数不变」对账。
var crossTenantChangedTables = map[string]bool{
	"kb_shares":                     true,
	"agent_shares":                  true,
	"tenant_disabled_shared_agents": true,
	"organizations":                 true,
	"organization_tenant_members":   true,
	"organization_members":          true,
	"organization_join_requests":    true,
	"user_resource_favorites":       true,
	"user_kb_pins":                  true,
}

func checkT18ProtectedCounts(env *Env, report *preflightReport, meta map[string]int64) error {
	mismatches := int64(0)
	checked := int64(0)
	for key, expected := range meta {
		tenantID, table, ok := parseProtectedCountKey(key)
		if !ok || crossTenantChangedTables[table] {
			continue
		}
		var actual int64
		var err error
		if table == "tenants" {
			err = env.DB.Table("tenants").Where("id = ?", tenantID).Count(&actual).Error
		} else {
			err = env.DB.Table(table).Where("tenant_id = ?", tenantID).Count(&actual).Error
		}
		if err != nil {
			return fmt.Errorf("核对保护空间 %d 表 %s 计数失败：%w", tenantID, table, err)
		}
		checked++
		if actual != expected {
			mismatches++
		}
	}
	status := checkPass
	detail := fmt.Sprintf("核对 %d 项，全部一致", checked)
	if mismatches > 0 {
		status = checkFail
		detail = fmt.Sprintf("核对 %d 项，%d 项与删除前不一致", checked, mismatches)
	}
	if checked == 0 {
		status = checkWarn
		detail = "步骤 metadata 缺少保护空间计数"
	}
	report.add("T18 保护空间计数", status, detail)
	return nil
}

func parseProtectedCountKey(key string) (uint64, string, bool) {
	const prefix = "protected_"
	if !strings.HasPrefix(key, prefix) {
		return 0, "", false
	}
	parts := strings.SplitN(strings.TrimPrefix(key, prefix), "_", 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	tenantID, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, "", false
	}
	return tenantID, parts[1], true
}
