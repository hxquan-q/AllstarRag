package singletenant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// delete-tenants 是 P4 唯一的破坏性步骤：删除除 10000/10024 外的全部空间。
// 本文件只负责「目标清单显式化」与 dry-run 打印；门禁、停写、删除、对象清理
// 分别在 tenant_delete_gates.go / tenant_delete_exec.go 等文件实现。
const (
	deleteStepName      = "delete-tenants"
	deleteSubStepPrefix = "delete-tenants:"
	targetMetaPrefix    = "target_"
	orphanFoundKey      = "orphan_users_found"
	orphanAcceptedKey   = "orphan_users_accepted"
)

// deleteTableProbeTables 是 dry-run 展示的主要表行数口径。
var deleteTableProbeTables = []string{
	"knowledge_bases", "knowledges", "chunks", "embeddings", "resources",
	"resource_bindings", "custom_agents", "sessions", "messages",
	"tenant_members", "tenant_api_keys", "im_channels", "data_sources",
	"models", "storage_backends", "vector_stores",
}

// tenantDeleteTarget 是一个待删空间及其计划期快照。
type tenantDeleteTarget struct {
	ID           uint64
	Name         string
	PreCounts    map[string]int64
	Stores       []objectStoreConfig
	ObjectPrefix string
	VectorKBIDs  []string
}

// tenantDeletePlan 是 dry-run 与 apply 共用的删除清单。
type tenantDeletePlan struct {
	Targets             []tenantDeleteTarget
	AllIDs              []uint64
	Digest              string
	OrphanUsers         int64
	DuplicateMemberRows int64
	Notes               []string
}

// RunDeleteTenants 删除除 10000/10024 外的全部空间。dry-run 只打印清单；
// apply 先确认删除清单指纹、逐项门禁、停写，再逐空间删除并清理对象前缀。
func RunDeleteTenants(ctx context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("delete-tenants 需要数据库连接")
	}
	if !env.DryRun && env.SnapshotPath == "" {
		return StepResult{}, fmt.Errorf(
			"delete-tenants --apply 会删除数据，必须先提供 --snapshot 并通过 snapshot-check")
	}
	plan, err := buildTenantDeletePlan(env)
	if err != nil {
		return StepResult{}, err
	}
	printTenantDeletePlan(env, plan)
	if env.DryRun {
		return StepResult{Counts: tenantDeletePlanCounts(plan), Notes: plan.Notes}, nil
	}
	if err := confirmTenantDeleteManifest(env, plan); err != nil {
		return StepResult{}, err
	}
	if err := runTenantDeleteGates(ctx, env, plan); err != nil {
		return StepResult{}, err
	}
	maxDeleted, err := applyTenantDeletions(ctx, env, plan)
	if err != nil {
		return StepResult{}, err
	}
	counts := tenantDeletePlanCounts(plan)
	for key, value := range maxDeleted {
		counts[key] = value
	}
	counts[orphanAcceptedKey] = env.AcceptOrphanUsers
	return StepResult{Counts: counts, Notes: append(plan.Notes,
		"delete-tenants 完成；该步骤不可逆，回滚只能靠快照恢复")}, nil
}

// buildTenantDeletePlan 读取除 10000/10024 外的空间，生成删除清单与指纹。
func buildTenantDeletePlan(env *Env) (*tenantDeletePlan, error) {
	rows, err := loadDeleteTenantRows(env)
	if err != nil {
		return nil, err
	}
	plan := &tenantDeletePlan{}
	plan.AllIDs = make([]uint64, 0, len(rows))
	for _, row := range rows {
		plan.AllIDs = append(plan.AllIDs, row.ID)
	}
	sort.Slice(plan.AllIDs, func(i, j int) bool { return plan.AllIDs[i] < plan.AllIDs[j] })
	plan.Digest = deleteTargetsDigest(plan.AllIDs)
	if len(rows) == 0 {
		plan.Notes = append(plan.Notes, "没有待删空间：除 10000/10024 外已无空间")
		return plan, nil
	}
	orphan, err := countOrphanUsers(env, plan.AllIDs)
	if err != nil {
		return nil, err
	}
	plan.OrphanUsers = orphan
	for _, row := range rows {
		target := tenantDeleteTarget{
			ID:           row.ID,
			Name:         row.Name,
			PreCounts:    map[string]int64{},
			ObjectPrefix: strconv.FormatUint(row.ID, 10) + "/",
		}
		for _, table := range deleteTableProbeTables {
			n, err := countTenantOwnedRows(env, table, row.ID)
			if err != nil {
				return nil, err
			}
			target.PreCounts[table] = n
		}
		stores, notes, err := resolveTargetObjectStores(env, row.ID)
		if err != nil {
			return nil, err
		}
		target.Stores = stores
		plan.Notes = append(plan.Notes, notes...)
		kbIDs, err := loadTargetKnowledgeBaseIDs(env, row.ID)
		if err != nil {
			return nil, err
		}
		target.VectorKBIDs = kbIDs
		plan.Targets = append(plan.Targets, target)
	}
	if plan.OrphanUsers > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[gate] 孤儿账号 %d 个（被 T17 跳过、home 仍落在待删空间）；"+
				"apply 必须传 --accept-orphan-users=%d 才能继续",
			plan.OrphanUsers, plan.OrphanUsers))
	}
	dupes, err := countSoftDeletedDuplicateMembers(env, ProtectedTenantIDMain)
	if err != nil {
		return nil, err
	}
	plan.DuplicateMemberRows = dupes
	if dupes > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[cleanup] 10024 有 %d 条「active + 软删」重复成员行，apply 会删除软删副本（保留 active 行）", dupes))
	}
	stopPlan, err := planStopWrites(env, plan.AllIDs)
	if err != nil {
		return nil, err
	}
	for _, key := range sortedKeys(stopPlan) {
		plan.Notes = append(plan.Notes, fmt.Sprintf("[stop] %s=%d", key, stopPlan[key]))
	}
	return plan, nil
}

type deleteTenantRow struct {
	ID   uint64 `gorm:"column:id"`
	Name string `gorm:"column:name"`
}

func loadDeleteTenantRows(env *Env) ([]deleteTenantRow, error) {
	var rows []deleteTenantRow
	err := env.DB.Table("tenants").Select("id, name").
		Where("id NOT IN ?", ProtectedTenantIDs).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取待删空间失败：%w", err)
	}
	return rows, nil
}

// countTenantOwnedRows 统计一张表在目标空间的行数：有 tenant_id 按列统计，
// embeddings/messages 没有 tenant_id，按父表归属统计。
func countTenantOwnedRows(env *Env, table string, tenantID uint64) (int64, error) {
	exists, err := tableExists(env, table)
	if err != nil || !exists {
		return 0, err
	}
	hasTenant, err := tableHasColumn(env, table, "tenant_id")
	if err != nil {
		return 0, err
	}
	if hasTenant {
		return countTableForTenantMust(env, table, tenantID)
	}
	switch table {
	case "embeddings":
		return countRowsByParent(env, "embeddings", "knowledge_id", "knowledges", tenantID)
	case "messages":
		return countRowsByParent(env, "messages", "session_id", "sessions", tenantID)
	default:
		return 0, nil
	}
}

func countTableForTenantMust(env *Env, table string, tenantID uint64) (int64, error) {
	n, ok, err := countTableForTenant(env, table, tenantID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, nil
	}
	return n, nil
}

func countRowsByParent(env *Env, child, column, parent string, tenantID uint64) (int64, error) {
	parentExists, err := tableExists(env, parent)
	if err != nil || !parentExists {
		return 0, err
	}
	var n int64
	err = env.DB.Table(child).
		Where(column+" IN (?)", env.DB.Table(parent).Select("id").Where("tenant_id = ?", tenantID)).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 %s 失败：%w", child, err)
	}
	return n, nil
}

// deleteTargetsDigest 生成删除清单指纹：<数量>:<sha256(排序 ID 列表) 前 12 位>。
func deleteTargetsDigest(ids []uint64) string {
	parts := make([]string, len(ids))
	for index, id := range ids {
		parts[index] = strconv.FormatUint(id, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return fmt.Sprintf("%d:%s", len(ids), hex.EncodeToString(sum[:])[:12])
}

func confirmTenantDeleteManifest(env *Env, plan *tenantDeletePlan) error {
	expected := strings.TrimSpace(env.ConfirmTenants)
	if expected == "" {
		return fmt.Errorf("delete-tenants --apply 必须带 --confirm-tenants=<dry-run 打印的 %s>",
			plan.Digest)
	}
	if expected != plan.Digest {
		return fmt.Errorf("删除清单与 dry-run 不一致（可能有空间新增/删除）；"+
			"请重新 dry-run 核对清单指纹 %s", plan.Digest)
	}
	return nil
}

func tenantDeletePlanCounts(plan *tenantDeletePlan) map[string]int64 {
	counts := map[string]int64{
		"targets":         int64(len(plan.AllIDs)),
		orphanFoundKey:    plan.OrphanUsers,
		"target_snapshot": 1,
	}
	for _, id := range plan.AllIDs {
		counts[targetMetaPrefix+strconv.FormatUint(id, 10)] = 1
	}
	return counts
}

func printTenantDeletePlan(env *Env, plan *tenantDeletePlan) {
	env.Logf("[plan] 待删空间 %d 个；删除清单指纹：%s", len(plan.AllIDs), plan.Digest)
	for _, target := range plan.Targets {
		env.Logf("[target] %d %q 对象前缀=%s", target.ID, target.Name, target.ObjectPrefix)
		for _, table := range deleteTableProbeTables {
			if target.PreCounts[table] == 0 {
				continue
			}
			env.Logf("  [count] %s=%d", table, target.PreCounts[table])
		}
		for _, store := range target.Stores {
			env.Logf("  [storage] %s", store.describe())
		}
	}
	for _, note := range plan.Notes {
		env.Logf("%s", note)
	}
	if plan.OrphanUsers > 0 {
		ids, err := orphanUserList(env, plan.AllIDs, 50)
		if err == nil {
			for _, id := range ids {
				env.Logf("[orphan] %s", id)
			}
		}
	}
}
