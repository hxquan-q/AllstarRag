package singletenant

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Tencent/WeKnora/internal/types"
)

// applyTenantDeletions 执行删除：先记录孤儿审计、清理重复成员与跨租户共享，
// 再逐空间「停写 → 向量 → 对象 → DB 子表 → 审计 → 最后删 tenants 行」。
// 每个空间完成写一条子步骤标记；任一步失败即停，重跑跳过已完成空间。
func applyTenantDeletions(
	ctx context.Context, env *Env, plan *tenantDeletePlan,
) (deleted map[string]int64, err error) {
	deleted = map[string]int64{}
	if len(plan.Targets) == 0 {
		if err := env.ensureNoIncompleteDeleteSubSteps(); err != nil {
			return nil, err
		}
		return deleted, nil
	}
	if err := writeOrphanAudits(env, plan.OrphanRows); err != nil {
		return nil, err
	}
	cleaned, err := applyMemberDuplicateCleanup(env)
	if err != nil {
		return nil, err
	}
	deleted["member_duplicates_removed"] = cleaned
	baseline, err := ensureProtectedBaseline(env)
	if err != nil {
		return nil, err
	}
	mergeCounts(deleted, baseline)
	cross, err := deleteCrossTenantRefs(env, plan.AllIDs)
	if err != nil {
		return nil, err
	}
	for key, value := range cross {
		deleted[key] = value
	}
	for _, target := range plan.Targets {
		subStep := deleteSubStepPrefix + strconv.FormatUint(target.ID, 10)
		rec, err := env.loadStep(subStep)
		if err != nil {
			return nil, err
		}
		if rec != nil && rec.Status == StepStatusCompleted {
			env.Logf("[skip] %s：已完成，跳过空间 %d", subStep, target.ID)
			// 重跑时把已完成空间的计数并回整体 metadata，避免 verify 丢掉
			// object_residual / 保护空间计数而变成空洞 PASS（M2）。
			for key, value := range parseStepMetadataJSON(rec.Metadata) {
				deleted[key] += value
			}
			continue
		}
		if err := env.markRunning(subStep); err != nil {
			return nil, err
		}
		spaceCounts, err := deleteOneTenant(ctx, env, target, plan.Digest)
		if err != nil {
			_ = env.markFailed(subStep, err)
			return nil, fmt.Errorf("空间 %d 删除失败，已停止：%w", target.ID, err)
		}
		for _, kbID := range target.VectorKBIDs {
			spaceCounts["kb_id_"+kbID] = 1
		}
		spaceCounts["object_prefix_"+strconv.FormatUint(target.ID, 10)] = 1
		raw, marshalErr := json.Marshal(spaceCounts)
		if marshalErr != nil {
			_ = env.markFailed(subStep, marshalErr)
			return nil, fmt.Errorf("空间 %d 步骤计数序列化失败：%w", target.ID, marshalErr)
		}
		if err := env.markCompleted(subStep, string(raw)); err != nil {
			return nil, err
		}
		for key, value := range spaceCounts {
			deleted[key] += value
		}
	}
	if err := clearMissingHomeOrphans(env, plan.OrphanHomeMissing, deleted); err != nil {
		return nil, err
	}
	return deleted, nil
}

// ensureNoIncompleteDeleteSubSteps 在 0 目标时拒绝把 running/failed 子步骤当作完成。
func (env *Env) ensureNoIncompleteDeleteSubSteps() error {
	if !env.StepsTableExists() {
		return nil
	}
	var steps []string
	if err := env.DB.Table(StepsTable).
		Where("step LIKE ? AND status IN ?", deleteSubStepPrefix+"%",
			[]string{StepStatusRunning, StepStatusFailed}).
		Pluck("step", &steps).Error; err != nil {
		return fmt.Errorf("读取未完成删除子步骤失败：%w", err)
	}
	if len(steps) > 0 {
		return fmt.Errorf("仍有未完成的删除子步骤 %v；确认无其他进程后加 --resume 重试",
			steps)
	}
	return nil
}

// writeOrphanAudits 在删除前把接受的孤儿清单（ID/状态/原 home）写入审计。
func writeOrphanAudits(env *Env, orphans []orphanUser) error {
	for _, orphan := range orphans {
		tenantID := uint64(0)
		home := "NULL"
		if orphan.Home != nil {
			home = strconv.FormatInt(*orphan.Home, 10)
			if *orphan.Home > 0 {
				tenantID = uint64(*orphan.Home)
			}
		}
		details := map[string]string{"status": orphan.Status, "home": home}
		if err := writeAuditEntry(env, tenantID, "tenant.orphan_accepted", orphan.ID, details); err != nil {
			return err
		}
	}
	return nil
}

// deleteOneTenant 对一个空间执行停写、向量/对象清理、DB 删除、审计，
// 最后由调用方删除 tenants 行。对象删除开始前先落「空间 + 指纹」标记。
func deleteOneTenant(
	ctx context.Context, env *Env, target tenantDeleteTarget, digest string,
) (map[string]int64, error) {
	counts := map[string]int64{}
	if err := stopWritesForTenant(env, target.ID, counts); err != nil {
		return nil, err
	}
	vectorCounts, err := purgeTargetVectors(ctx, target.VectorKBIDs)
	if err != nil {
		return nil, err
	}
	for key, value := range vectorCounts {
		counts[key] += value
	}
	if !target.ObjectsDone {
		if err := writeObjectDeleteMarker(env, target, digest); err != nil {
			return nil, err
		}
		objectCounts, err := purgeTargetObjects(ctx, target)
		if err != nil {
			return nil, err
		}
		for key, value := range objectCounts {
			counts[key] += value
		}
		if err := writeObjectsDoneMarker(env, target.ID, digest); err != nil {
			return nil, err
		}
	}
	dbCounts, err := deleteOneTenantDB(env, target.ID)
	if err != nil {
		return nil, err
	}
	for key, value := range dbCounts {
		counts[key] += value
	}
	if err := clearTargetOrphanHomes(env, target, counts); err != nil {
		return nil, err
	}
	if err := writeTenantDeleteAudit(env, target.ID, counts); err != nil {
		return nil, err
	}
	if err := deleteTenantRowByID(env, target.ID, counts); err != nil {
		return nil, err
	}
	return counts, nil
}

// stopWritesForTenant 在删除前停写：吊销 API Key、禁用 IM 渠道、
// 暂停数据源并取消运行中的同步。动作幂等，并写入步骤计数。
func stopWritesForTenant(env *Env, tenantID uint64, counts map[string]int64) error {
	type action struct {
		table string
		query string
	}
	actions := []action{
		{
			table: "tenant_api_keys",
			query: `UPDATE tenant_api_keys SET revoked_at = ?, updated_at = ?
                WHERE tenant_id = ? AND revoked_at IS NULL`,
		},
		{
			table: "im_channels",
			query: `UPDATE im_channels SET enabled = ?, updated_at = ?
                WHERE tenant_id = ? AND enabled = ?`,
		},
		{
			table: "data_sources",
			query: `UPDATE data_sources SET status = ?, updated_at = ?
                WHERE tenant_id = ? AND status = ?`,
		},
		{
			table: "sync_logs",
			query: `UPDATE sync_logs SET status = ?, finished_at = ?, updated_at = ?
                WHERE tenant_id = ? AND status = ?`,
		},
	}
	for _, item := range actions {
		exists, err := tableExists(env, item.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		now := utcTimestamp()
		res := env.DB.Exec(item.query, stopWriteArgs(item.table, now, tenantID)...)
		if res.Error != nil {
			return fmt.Errorf("停写 %s 失败：%w", item.table, res.Error)
		}
		counts["stop_"+item.table] += res.RowsAffected
	}
	return nil
}

// stopWriteArgs 按表返回停写 UPDATE 的参数；文案与状态值集中在这里，
// 避免上层拼接 SQL。
func stopWriteArgs(table, now string, tenantID uint64) []any {
	switch table {
	case "tenant_api_keys":
		return []any{now, now, tenantID}
	case "im_channels":
		return []any{false, now, tenantID, true}
	case "data_sources":
		return []any{types.DataSourceStatusPaused, now, tenantID, types.DataSourceStatusActive}
	case "sync_logs":
		return []any{types.SyncLogStatusCanceled, now, now, tenantID, types.SyncLogStatusRunning}
	default:
		return nil
	}
}

// planStopWrites 是 dry-run 的只读停写计数。
func planStopWrites(env *Env, targets []uint64) (map[string]int64, error) {
	counts := map[string]int64{}
	queries := map[string]string{
		"stop_tenant_api_keys": `SELECT COUNT(*) FROM tenant_api_keys
            WHERE tenant_id IN ? AND revoked_at IS NULL`,
		"stop_im_channels": `SELECT COUNT(*) FROM im_channels
            WHERE tenant_id IN ? AND enabled = ?`,
		"stop_data_sources": `SELECT COUNT(*) FROM data_sources
            WHERE tenant_id IN ? AND status = ?`,
		"stop_sync_logs": `SELECT COUNT(*) FROM sync_logs
            WHERE tenant_id IN ? AND status = ?`,
	}
	args := map[string][]any{
		"stop_tenant_api_keys": {targets},
		"stop_im_channels":     {targets, true},
		"stop_data_sources":    {targets, types.DataSourceStatusActive},
		"stop_sync_logs":       {targets, types.SyncLogStatusRunning},
	}
	for key, query := range queries {
		table := key[len("stop_"):]
		exists, err := tableExists(env, table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		var n int64
		if err := env.DB.Raw(query, args[key]...).Scan(&n).Error; err != nil {
			return nil, fmt.Errorf("统计停写 %s 失败：%w", table, err)
		}
		counts[key] = n
	}
	return counts, nil
}

// deleteCrossTenantRefs 删除待删空间作为来源的跨租户共享，以及 owner 归属
// 待删空间的组织（连同其成员、申请与收到的共享）。
func deleteCrossTenantRefs(env *Env, targets []uint64) (map[string]int64, error) {
	counts := map[string]int64{}
	shareTables := []struct {
		key   string
		table string
	}{
		{"cross_kb_shares", "kb_shares"},
		{"cross_agent_shares", "agent_shares"},
		{"cross_disabled_shares", "tenant_disabled_shared_agents"},
	}
	for _, item := range shareTables {
		exists, err := tableExists(env, item.table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		res := env.DB.Exec("DELETE FROM "+item.table+" WHERE source_tenant_id IN ?", targets)
		if res.Error != nil {
			return nil, fmt.Errorf("删除 %s 跨租户共享失败：%w", item.table, res.Error)
		}
		counts[item.key] = res.RowsAffected
	}
	orgs, err := deleteOwnedOrganizations(env, targets)
	if err != nil {
		return nil, err
	}
	counts["owned_organizations"] = orgs
	if err := deleteTargetKBFavorites(env, targets, counts); err != nil {
		return nil, err
	}
	return counts, nil
}

// deleteTargetKBFavorites 清理其他租户对待删 KB 的收藏/置顶（保护空间引用已在门禁拒绝）。
func deleteTargetKBFavorites(env *Env, targets []uint64, counts map[string]int64) error {
	targetKBs, err := countTargetKBIDs(env, targets)
	if err != nil || len(targetKBs) == 0 {
		return err
	}
	if ready, err := tableReady(env, "user_resource_favorites", "resource_id"); err != nil {
		return err
	} else if ready {
		res := env.DB.Exec("DELETE FROM user_resource_favorites "+
			"WHERE resource_type IN ('kb', 'knowledge_base') AND resource_id IN ?", targetKBs)
		if res.Error != nil {
			return fmt.Errorf("删除 KB 收藏失败：%w", res.Error)
		}
		counts["kb_favorites"] = res.RowsAffected
	}
	if ready, err := tableReady(env, "user_kb_pins", "kb_id"); err != nil {
		return err
	} else if ready {
		res := env.DB.Exec("DELETE FROM user_kb_pins WHERE kb_id IN ?", targetKBs)
		if res.Error != nil {
			return fmt.Errorf("删除 KB 置顶失败：%w", res.Error)
		}
		counts["kb_pins"] = res.RowsAffected
	}
	return nil
}

// deleteOwnedOrganizations 逐个删除 owner_tenant_id 落在待删空间的组织。
func deleteOwnedOrganizations(env *Env, targets []uint64) (int64, error) {
	exists, err := tableExists(env, "organizations")
	if err != nil || !exists {
		return 0, err
	}
	hasOwner, err := tableHasColumn(env, "organizations", "owner_tenant_id")
	if err != nil || !hasOwner {
		return 0, err
	}
	var ids []string
	if err := env.DB.Table("organizations").Where("owner_tenant_id IN ?", targets).
		Pluck("id", &ids).Error; err != nil {
		return 0, fmt.Errorf("读取待删组织失败：%w", err)
	}
	var deleted int64
	for _, orgID := range ids {
		if err := deleteOrganizationTree(env, orgID); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

func deleteOrganizationTree(env *Env, orgID string) error {
	for _, table := range []string{
		"kb_shares", "agent_shares", "organization_join_requests",
		"organization_tenant_members", "organization_members",
	} {
		exists, err := tableExists(env, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := env.DB.Exec("DELETE FROM "+table+" WHERE organization_id = ?", orgID).Error; err != nil {
			return fmt.Errorf("删除组织 %s 的 %s 失败：%w", orgID, table, err)
		}
	}
	if err := env.DB.Exec("DELETE FROM organizations WHERE id = ?", orgID).Error; err != nil {
		return fmt.Errorf("删除组织 %s 失败：%w", orgID, err)
	}
	return nil
}

// ensureProtectedBaseline 只采集一次 10000/10024 删除前计数：首次 apply 写入
// 独立子步骤，重跑直接复用，避免用删除后的计数覆盖基线（M6）。
func ensureProtectedBaseline(env *Env) (map[string]int64, error) {
	if baseline, ok, err := loadStepMetadata(env, deleteBaselineStep); err != nil {
		return nil, err
	} else if ok && len(baseline) > 0 {
		return baseline, nil
	}
	baseline := map[string]int64{}
	if err := captureProtectedCounts(env, baseline); err != nil {
		return nil, err
	}
	if err := persistStepMetadata(env, deleteBaselineStep, baseline); err != nil {
		return nil, err
	}
	return baseline, nil
}

func parseStepMetadataJSON(raw string) map[string]int64 {
	if raw == "" {
		return nil
	}
	meta := map[string]int64{}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return nil
	}
	return meta
}

// captureProtectedCounts 记录 10000/10024 在删除前的逐表行数，供 verify 对账。
// 调用时机在重复成员清理与跨租户共享清理之后、逐空间删除之前。
func captureProtectedCounts(env *Env, counts map[string]int64) error {
	tables, err := tenantScopedTables(env)
	if err != nil {
		return err
	}
	tables = append(tables, "tenants")
	for _, tenantID := range ProtectedTenantIDs {
		for _, table := range tables {
			var n int64
			var countErr error
			if table == "tenants" {
				countErr = env.DB.Table("tenants").Where("id = ?", tenantID).Count(&n).Error
			} else {
				countErr = env.DB.Table(table).Where("tenant_id = ?", tenantID).Count(&n).Error
			}
			if countErr != nil {
				return fmt.Errorf("记录空间 %d 表 %s 计数失败：%w", tenantID, table, countErr)
			}
			counts["protected_"+strconv.FormatUint(tenantID, 10)+"_"+table] = n
		}
	}
	return nil
}

// writeTenantDeleteAudit 写一条空间删除审计（tenant_id 保留原空间语义）。
func writeTenantDeleteAudit(env *Env, tenantID uint64, counts map[string]int64) error {
	return writeAuditEntry(env, tenantID, "tenant.purged", "", counts)
}

// writeAuditEntry 是 T18 审计的统一入口；details 只写计数/状态，不写凭据。
func writeAuditEntry(
	env *Env, tenantID uint64, action, targetUserID string, details any,
) error {
	payload, err := json.Marshal(details)
	if err != nil {
		return err
	}
	entry := &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  "system",
		ActorRole:    "system_admin",
		Action:       types.AuditAction(action),
		TargetType:   "tenant",
		TargetID:     strconv.FormatUint(tenantID, 10),
		TargetUserID: targetUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      types.JSON(payload),
		CreatedAt:    utcNow(),
	}
	if err := env.DB.Table("audit_logs").Create(entry).Error; err != nil {
		return fmt.Errorf("写审计 %s 失败：%w", action, err)
	}
	return nil
}
