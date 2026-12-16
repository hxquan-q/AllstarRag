package singletenant

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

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
// KB 默认值（cos_config 全空 JSON、storage_provider_config 只写 provider 且与
// 空间默认后端一致）不算独立存储，不能误拦（H-2）。
func gateTargetKBStorageOverrides(env *Env, plan *tenantDeletePlan) error {
	issues, err := kbStorageOverrideIssues(env, plan)
	if err != nil {
		return err
	}
	if len(issues) > 0 {
		return fmt.Errorf("待删空间有 %d 个 KB 使用独立存储/向量实例（%s）；"+
			"先用对应存储工具清理并置空后再删空间", len(issues), strings.Join(issues, ", "))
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

// kbStorageConfigRow 是 KB 级存储配置检查行。
type kbStorageConfigRow struct {
	ID        string `gorm:"column:id"`
	TenantID  uint64 `gorm:"column:tenant_id"`
	COS       string `gorm:"column:cos_config"`
	Provider  string `gorm:"column:provider_config"`
	BackendID string `gorm:"column:backend_id"`
}

// kbStorageOverrideIssues 只把「真正指向独立存储」的 KB 算作问题：
//   - storage_backend_id 指向本空间自有且已纳入 Stores 的后端不算独立存储（M1）；
//   - cos_config（旧列）需要 bucket_name/endpoint/secret_id 任一非空；
//   - storage_provider_config 需要 provider 非空且不属于本空间已纳入 Stores 的自有 provider，
//     也不等同于该空间默认后端。
func kbStorageOverrideIssues(env *Env, plan *tenantDeletePlan) ([]string, error) {
	ready, err := tableReady(env, "knowledge_bases", "id", "tenant_id")
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, fmt.Errorf("knowledge_bases 缺少 id/tenant_id，无法检查 KB 级存储配置")
	}
	hasCOS, err := tableHasColumn(env, "knowledge_bases", "cos_config")
	if err != nil {
		return nil, err
	}
	hasProvider, err := tableHasColumn(env, "knowledge_bases", "storage_provider_config")
	if err != nil {
		return nil, err
	}
	hasBackend, err := tableHasColumn(env, "knowledge_bases", "storage_backend_id")
	if err != nil {
		return nil, err
	}
	if !hasCOS && !hasProvider && !hasBackend {
		return nil, nil
	}
	backends, backendErr := loadStorageBackends(env.DB)
	ownProviders := activeBackendProviders(backends, backendErr)
	ownIDs := activeBackendIDs(backends, backendErr)
	defaultProvider := map[uint64]string{}
	storeProviders := map[uint64]map[string]bool{}
	for _, target := range plan.Targets {
		if backendErr == nil && len(backends) > 0 {
			if backend, resolveErr := selectTargetBackend(env.DB, backends, target.ID); resolveErr == nil {
				defaultProvider[target.ID] = strings.ToLower(strings.TrimSpace(backend.Provider))
			}
		}
		storeProviders[target.ID] = map[string]bool{}
		for _, store := range target.Stores {
			provider := strings.ToLower(strings.TrimSpace(store.Provider))
			if provider == "" {
				continue
			}
			storeProviders[target.ID][provider] = true
			if defaultProvider[target.ID] == "" {
				// 没有 DB 级后端（env-only 或测试）时退回计划里的空间自有后端。
				defaultProvider[target.ID] = provider
			}
		}
	}
	allowedProviders := intersectProviderSets(ownProviders, storeProviders)
	rows, err := queryKBStorageConfigRows(env, plan.AllIDs, hasCOS, hasProvider, hasBackend)
	if err != nil {
		return nil, err
	}
	var issues []string
	for _, row := range rows {
		if row.BackendID != "" && !ownIDs[row.TenantID][row.BackendID] {
			issues = append(issues, row.ID+"(storage_backend_id)")
			continue
		}
		tenantProvider := defaultProvider[row.TenantID]
		tenantAllowed := allowedProviders[row.TenantID]
		cosOverride, err := cosConfigIsOverride(row, tenantProvider, tenantAllowed)
		if err != nil {
			return nil, err
		}
		if cosOverride {
			issues = append(issues, row.ID+"(cos_config)")
			continue
		}
		providerOverride, err := providerConfigIsOverride(row, tenantProvider, tenantAllowed)
		if err != nil {
			return nil, err
		}
		if providerOverride {
			issues = append(issues, row.ID+"(storage_provider_config)")
		}
	}
	return issues, nil
}

func activeBackendProviders(
	backends []types.StorageBackend, backendErr error,
) map[uint64]map[string]bool {
	out := map[uint64]map[string]bool{}
	if backendErr != nil {
		return out
	}
	for _, backend := range backends {
		if backend.Status != types.StorageBackendStatusActive {
			continue
		}
		provider := strings.ToLower(strings.TrimSpace(backend.Provider))
		if provider == "" {
			continue
		}
		if out[backend.TenantID] == nil {
			out[backend.TenantID] = map[string]bool{}
		}
		out[backend.TenantID][provider] = true
	}
	return out
}

func activeBackendIDs(backends []types.StorageBackend, backendErr error) map[uint64]map[string]bool {
	out := map[uint64]map[string]bool{}
	if backendErr != nil {
		return out
	}
	for _, backend := range backends {
		if backend.Status != types.StorageBackendStatusActive {
			continue
		}
		if out[backend.TenantID] == nil {
			out[backend.TenantID] = map[string]bool{}
		}
		out[backend.TenantID][backend.ID] = true
	}
	return out
}

func intersectProviderSets(
	owned, stores map[uint64]map[string]bool,
) map[uint64]map[string]bool {
	out := map[uint64]map[string]bool{}
	for tenantID, ownedProviders := range owned {
		storeSet := stores[tenantID]
		for provider := range ownedProviders {
			if !storeSet[provider] {
				continue
			}
			if out[tenantID] == nil {
				out[tenantID] = map[string]bool{}
			}
			out[tenantID][provider] = true
		}
	}
	return out
}

func queryKBStorageConfigRows(
	env *Env, tenantIDs []uint64, hasCOS, hasProvider, hasBackend bool,
) ([]kbStorageConfigRow, error) {
	cosExpr, providerExpr, backendExpr := "''", "''", "''"
	if hasCOS {
		cosExpr = "CAST(cos_config AS TEXT)"
	}
	if hasProvider {
		providerExpr = "CAST(storage_provider_config AS TEXT)"
	}
	if hasBackend {
		backendExpr = "COALESCE(storage_backend_id, '')"
	}
	query := fmt.Sprintf(
		"SELECT id, tenant_id, %s AS cos_config, %s AS provider_config, %s AS backend_id "+
			"FROM knowledge_bases WHERE tenant_id IN ? AND deleted_at IS NULL ORDER BY id",
		cosExpr, providerExpr, backendExpr)
	var rows []kbStorageConfigRow
	if err := env.DB.Raw(query, tenantIDs).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("读取待删空间 KB 存储配置失败：%w", err)
	}
	return rows, nil
}

// cosConfigIsOverride 只在 cos_config 真正带凭据/桶/endpoint 或未知非空字段时
// 判为独立存储；GORM 写的全空 JSON 默认值放行（H-2）。
func cosConfigIsOverride(
	row kbStorageConfigRow, spaceProvider string, allowed map[string]bool,
) (bool, error) {
	values, err := jsonObjectValues(row.COS)
	if err != nil {
		return false, fmt.Errorf("解析 KB %s cos_config 失败：%w", row.ID, err)
	}
	for key, value := range values {
		if !jsonValueNonZero(value) {
			continue
		}
		switch key {
		case "bucket_name", "endpoint", "secret_id":
			return true, nil
		case "provider":
			selected := strings.ToLower(strings.TrimSpace(fmt.Sprint(value)))
			if allowed[selected] {
				continue
			}
			if spaceProvider == "" && selected == "local" {
				continue
			}
			if selected != spaceProvider {
				return true, nil
			}
		default:
			return true, nil
		}
	}
	return false, nil
}

// providerConfigIsOverride 只放行空对象、或「只写 provider 且属于空间自有已纳入
// Stores 的 provider / 与空间默认后端一致」的默认值；带 mode 等额外字段视为
// KB 级独立存储（H-2）。
func providerConfigIsOverride(
	row kbStorageConfigRow, spaceProvider string, allowed map[string]bool,
) (bool, error) {
	values, err := jsonObjectValues(row.Provider)
	if err != nil {
		return false, fmt.Errorf("解析 KB %s storage_provider_config 失败：%w", row.ID, err)
	}
	for key, value := range values {
		if key != "provider" && jsonValueNonZero(value) {
			return true, nil
		}
	}
	selected := strings.ToLower(strings.TrimSpace(fmt.Sprint(values["provider"])))
	if selected == "" || selected == "<nil>" {
		return false, nil
	}
	if allowed[selected] {
		return false, nil
	}
	if spaceProvider == "" {
		return selected != "local", nil
	}
	return selected != spaceProvider, nil
}

func jsonObjectValues(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}, nil
	}
	values := map[string]any{}
	if err := json.Unmarshal([]byte(trimmed), &values); err != nil {
		return nil, err
	}
	return values, nil
}

func jsonValueNonZero(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	case bool:
		return typed
	case float64:
		return typed != 0
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	default:
		return true
	}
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
	// 只拦「knowledge binding 已指向 10024 的 knowledge、但 resource 仍留在
	// 待删空间」的资源（不论是否还挂 message binding）：10001/个人空间自己的
	// 对话资源是合法删除对象（H-3/M-4）。
	err := env.DB.Raw(`SELECT COUNT(*) FROM resources r
        WHERE r.tenant_id IN ? AND r.deleted_at IS NULL
          AND EXISTS (SELECT 1 FROM resource_bindings k
              JOIN knowledges kn ON kn.id = k.owner_id
              WHERE k.resource_id = r.id AND k.owner_type = ?
                AND kn.tenant_id = ? AND kn.deleted_at IS NULL)`,
		plan.AllIDs, types.ResourceOwnerKnowledge, ProtectedTenantIDMain).Scan(&n).Error
	if err != nil {
		return fmt.Errorf("检查共享附件资源失败：%w", err)
	}
	if n > 0 {
		return fmt.Errorf("待删空间仍有 %d 个资源被已迁入 10024 的 knowledge 引用；"+
			"先重跑 migrate-10022 把这些资源随 KB 迁移，再删空间", n)
	}
	return nil
}
