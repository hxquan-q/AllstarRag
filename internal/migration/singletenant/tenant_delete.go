package singletenant

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// delete-tenants 是 P4 唯一的破坏性步骤：删除除 10000/10024 外的全部空间。
// 本文件只负责「目标清单显式化」与 dry-run 打印；门禁、停写、删除、对象清理
// 分别在 tenant_delete_gates.go / tenant_delete_exec.go 等文件实现。
const (
	deleteStepName      = "delete-tenants"
	deleteSubStepPrefix = "delete-tenants:"
	deleteBaselineStep  = deleteSubStepPrefix + "protected-baseline"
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
	ID             uint64
	Name           string
	PreCounts      map[string]int64
	Stores         []objectStoreConfig
	EnvStore       envDefaultStoreState
	ObjectPrefix   string
	VectorKBIDs    []string
	OrphanIDs      []string
	ObjectsStarted bool
	ObjectsDone    bool
}

// tenantDeletePlan 是 dry-run 与 apply 共用的删除清单。
type tenantDeletePlan struct {
	Targets             []tenantDeleteTarget
	AllIDs              []uint64
	Digest              string
	OrphanUsers         int64
	OrphanRows          []orphanUser
	OrphanHomeMissing   []string
	DuplicateMemberRows int64
	BuiltinRows         map[string]int64
	SharedResources     int64
	KBStorageOverrides  int64
	CrossTenant         map[string]int64
	ObjectPaths         tenantObjectPathStats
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
		gateNotes, gateFailures := dryRunApplyGateNotes(ctx, env, plan)
		plan.Notes = append(plan.Notes, gateNotes...)
		counts := tenantDeletePlanCounts(plan)
		counts["dry_run_gate_failures"] = gateFailures
		return StepResult{Counts: counts, Notes: plan.Notes}, nil
	}
	if err := confirmTenantDeleteManifest(env, plan); err != nil {
		return StepResult{}, err
	}
	if err := gateLocalBasesWritable(plan); err != nil {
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

// preflightDeleteTenantsManifest 在 markRunning 之前核对删除清单指纹，
// 输错 --confirm-tenants 不会把 completed 改成 failed（N-M1）。
func preflightDeleteTenantsManifest(env *Env) error {
	plan, err := buildTenantDeletePlan(env)
	if err != nil {
		return err
	}
	if err := confirmTenantDeleteManifest(env, plan); err != nil {
		return err
	}
	return gateLocalBasesWritableAndMinioProbe(env, plan)
}

// buildTenantDeletePlan 读取除 10000/10024 外的空间，合并已存在的子步骤记录，
// 生成删除清单与指纹。合并子步骤是为了失败/重跑时已删空间仍能按原清单继续。
func buildTenantDeletePlan(env *Env) (*tenantDeletePlan, error) {
	rows, err := loadDeleteTenantRows(env)
	if err != nil {
		return nil, err
	}
	byID := make(map[uint64]deleteTenantRow, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	subIDs, err := loadDeleteSubStepIDs(env)
	if err != nil {
		return nil, err
	}
	for _, id := range subIDs {
		if _, ok := byID[id]; !ok {
			byID[id] = deleteTenantRow{ID: id}
		}
	}
	plan := &tenantDeletePlan{CrossTenant: map[string]int64{}}
	for id := range byID {
		plan.AllIDs = append(plan.AllIDs, id)
	}
	sort.Slice(plan.AllIDs, func(i, j int) bool { return plan.AllIDs[i] < plan.AllIDs[j] })
	plan.Digest = deleteTargetsDigest(plan.AllIDs)
	if len(byID) == 0 {
		plan.Notes = append(plan.Notes, "没有待删空间：除 10000/10024 外已无空间")
		return plan, nil
	}
	plan.OrphanUsers, plan.OrphanRows, err = loadOrphanUsers(env)
	if err != nil {
		return nil, err
	}
	orphanByHome := map[uint64][]string{}
	for _, orphan := range plan.OrphanRows {
		if orphan.Home == nil {
			continue
		}
		home := uint64(*orphan.Home)
		if _, ok := byID[home]; ok {
			orphanByHome[home] = append(orphanByHome[home], orphan.ID)
		} else if !IsProtectedTenant(home) {
			plan.OrphanHomeMissing = append(plan.OrphanHomeMissing, orphan.ID)
		}
	}
	for _, id := range plan.AllIDs {
		row := byID[id]
		objectsDone, err := hasObjectsDoneMarker(env, id, plan.Digest)
		if err != nil {
			return nil, err
		}
		objectsStarted := false
		if !objectsDone {
			objectsStarted, err = hasObjectDeleteMarker(env, id, plan.Digest)
			if err != nil {
				return nil, err
			}
		}
		target := tenantDeleteTarget{
			ID:             id,
			Name:           row.Name,
			PreCounts:      map[string]int64{},
			ObjectPrefix:   strconv.FormatUint(id, 10) + "/",
			OrphanIDs:      orphanByHome[id],
			ObjectsStarted: objectsStarted,
			ObjectsDone:    objectsDone,
		}
		for _, table := range deleteTableProbeTables {
			n, err := countTenantOwnedRows(env, table, id)
			if err != nil {
				return nil, err
			}
			target.PreCounts[table] = n
		}
		stores, envStore, notes, err := resolveTargetObjectStores(env, id)
		if err != nil {
			return nil, err
		}
		target.Stores = stores
		target.EnvStore = envStore
		plan.Notes = append(plan.Notes, notes...)
		kbIDs, err := loadTargetKnowledgeBaseIDs(env, id)
		if err != nil {
			return nil, err
		}
		target.VectorKBIDs = kbIDs
		plan.Targets = append(plan.Targets, target)
	}
	if plan.OrphanUsers > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[gate] 孤儿账号 %d 个（home 为空或落在非保护空间）；"+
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
	crossPlan, err := planCrossTenantDeletes(env, plan.AllIDs)
	if err != nil {
		return nil, err
	}
	plan.CrossTenant = crossPlan
	for _, key := range sortedKeys(crossPlan) {
		plan.Notes = append(plan.Notes, fmt.Sprintf("[cross] %s=%d", key, crossPlan[key]))
	}
	plan.BuiltinRows, err = countBuiltinRowsForTargets(env, plan.AllIDs)
	if err != nil {
		return nil, err
	}
	for _, table := range sortedKeys(plan.BuiltinRows) {
		if plan.BuiltinRows[table] > 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[gate] %s 有 %d 行 is_builtin=true 属于待删空间；apply 会 FAIL，需先人工决定",
				table, plan.BuiltinRows[table]))
		}
	}
	plan.SharedResources, err = countSharedResourcesForTargets(env, plan.AllIDs)
	if err != nil {
		return nil, err
	}
	if plan.SharedResources > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[gate] 待删空间仍有 %d 个共享附件资源（knowledge 已迁 10024、resource 未迁）；"+
				"apply 会 FAIL，先重跑 migrate-10022", plan.SharedResources))
	}
	overrides, err := kbStorageOverrideIssues(env, plan)
	if err != nil {
		return nil, err
	}
	plan.KBStorageOverrides = int64(len(overrides))
	if plan.KBStorageOverrides > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[gate] 待删空间有 %d 个 KB 使用独立存储/向量实例；apply 会 FAIL", plan.KBStorageOverrides))
	}
	if err := analyzeTenantObjectPaths(env, plan); err != nil {
		return nil, err
	}
	plan.Notes = append(plan.Notes, plan.ObjectPaths.notes()...)
	plan.Notes = append(plan.Notes, storageHostConsistencyNotes(plan, env.ConfirmStorage)...)
	return plan, nil
}

// dryRunApplyGateNotes 在 dry-run 用只读方式预跑 apply 时的数据门禁，
// 把「apply 将 FAIL」提前暴露（M-4）。确认类门禁（--confirm-tenants/
// --confirm-storage）与前置步骤顺序不在 dry-run 判失败。
func dryRunApplyGateNotes(
	ctx context.Context, env *Env, plan *tenantDeletePlan,
) ([]string, int64) {
	checks := []struct {
		name string
		run  func() error
	}{
		{"存储 provider", func() error { return gateSupportedProviders(plan) }},
		{"本地对象路径", func() error { return gateTargetObjectPaths(plan) }},
		{"重跑 base 身份", func() error { return gateMarkerBaseIdentity(env, plan) }},
		{"重跑 local 文件数", func() error { return gateMarkerLocalFileCount(env, plan) }},
		{"本地存储根目录", func() error { return gateLocalBasePopulated(env, plan) }},
		{"active 记录缺失", func() error { return gateActiveMissingAllowed(env, plan) }},
		{"路径前缀", func() error { return gatePrefixReferences(ctx, env, plan) }},
		{"孤儿 home", func() error { return gateOrphanHomeTargets(env, plan) }},
		{"内置 mcp/models", func() error { return gateBuiltinPlatformRows(env, plan) }},
		{"KB 独立存储", func() error { return gateTargetKBStorageOverrides(env, plan) }},
		{"共享附件资源", func() error { return gateSharedAttachmentResources(env, plan) }},
		{"引用租户一致", func() error { return gateReferenceConsistency(env, plan) }},
		{"active 成员唯一", func() error { return gateActiveMembership(env) }},
		{"MinIO 只读认证/桶", func() error { return probePlanMinioStores(ctx, env, plan) }},
	}
	if env.ConfirmStorage != "" {
		checks = append(checks, struct {
			name string
			run  func() error
		}{"存储确认", func() error { return gateConfirmStorage(env, plan) }})
	}
	notes := []string{
		"[dry-run gate] 仅按当前数据形态预判；迁移前的误报以 T17 完成后的单步 dry-run 为准",
	}
	var failures int64
	for _, check := range checks {
		if err := check.run(); err != nil {
			failures++
			notes = append(notes, "[dry-run gate] "+check.name+"：apply 将 FAIL - "+err.Error())
		}
	}
	if failures == 0 {
		notes = append(notes, "[dry-run gate] apply 数据门禁只读预跑通过")
	}
	return notes, failures
}

func countBuiltinRowsForTargets(env *Env, targets []uint64) (map[string]int64, error) {
	counts := map[string]int64{}
	for _, table := range []string{"mcp_services", "models"} {
		exists, err := tableExists(env, table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		hasBuiltin, err := tableHasColumn(env, table, "is_builtin")
		if err != nil {
			return nil, err
		}
		if !hasBuiltin {
			continue
		}
		var n int64
		if err := env.DB.Table(table).
			Where("tenant_id IN ? AND is_builtin = ?", targets, true).
			Count(&n).Error; err != nil {
			return nil, fmt.Errorf("统计 %s 内置行失败：%w", table, err)
		}
		counts[table] = n
	}
	return counts, nil
}

func countSharedResourcesForTargets(env *Env, targets []uint64) (int64, error) {
	if !tableReadyNoErr(env, "resources", "id", "tenant_id") ||
		!tableReadyNoErr(env, "resource_bindings", "resource_id", "owner_type") {
		return 0, nil
	}
	var n int64
	err := env.DB.Raw(`SELECT COUNT(*) FROM resources r
        WHERE r.tenant_id IN ? AND r.deleted_at IS NULL
          AND EXISTS (SELECT 1 FROM resource_bindings k
              JOIN knowledges kn ON kn.id = k.owner_id
              WHERE k.resource_id = r.id AND k.owner_type = ?
                AND kn.tenant_id = ? AND kn.deleted_at IS NULL)`,
		targets, types.ResourceOwnerKnowledge, ProtectedTenantIDMain).Scan(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计共享附件资源失败：%w", err)
	}
	return n, nil
}

// loadDeleteSubStepIDs 读取已存在的 delete-tenants:<id> 子步骤，供失败重跑并回。
func loadDeleteSubStepIDs(env *Env) ([]uint64, error) {
	if !env.StepsTableExists() {
		return nil, nil
	}
	var steps []string
	if err := env.DB.Table(StepsTable).Where("step LIKE ?", deleteSubStepPrefix+"%").
		Pluck("step", &steps).Error; err != nil {
		return nil, fmt.Errorf("读取删除子步骤失败：%w", err)
	}
	var ids []uint64
	for _, step := range steps {
		id, err := strconv.ParseUint(strings.TrimPrefix(step, deleteSubStepPrefix), 10, 64)
		if err == nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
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
		n, ok, err := countTableForTenant(env, table, tenantID)
		if err != nil || !ok {
			return 0, err
		}
		return n, nil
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

func tenantDeletePlanCounts(plan *tenantDeletePlan) map[string]int64 {
	counts := map[string]int64{
		"targets":           int64(len(plan.AllIDs)),
		orphanFoundKey:      plan.OrphanUsers,
		"snapshot_recorded": 1,
	}
	for _, id := range plan.AllIDs {
		counts[targetMetaPrefix+strconv.FormatUint(id, 10)] = 1
	}
	for key, value := range plan.CrossTenant {
		counts["cross_"+key] = value
	}
	for table, value := range plan.BuiltinRows {
		counts["builtin_"+table] = value
	}
	counts["shared_attachment_resources"] = plan.SharedResources
	counts["kb_storage_overrides"] = plan.KBStorageOverrides
	addObjectPathCounts(counts, plan.ObjectPaths)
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
		for _, row := range plan.OrphanRows {
			home := "NULL"
			if row.Home != nil {
				home = strconv.FormatInt(*row.Home, 10)
			}
			env.Logf("[orphan] %s home=%s %s", maskUserIdentifier(row.ID), home, row.Status)
		}
	}
}
