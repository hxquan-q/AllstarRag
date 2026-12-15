package singletenant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// targetStoreUsage 是目标空间数据实际引用了哪些存储后端/ provider 的汇总：
// targetIDs/targetProviders 只看目标空间自身行，globalIDs 覆盖任意空间的引用。
// 判定包含软删 KB / knowledges / resources，不加 deleted_at 过滤。
type targetStoreUsage struct {
	targetIDs       map[string]bool
	targetProviders map[string]bool
	globalIDs       map[string]bool
}

// resolveTargetObjectStores 解析清理一个目标空间要用的存储配置：
// 只保留实际使用的 store（自有 local/minio 始终保留；云后端仅在引用时保留），
// 目标空间没有任何可用后端时才用环境回落。
func resolveTargetObjectStores(
	env *Env, tenantID uint64,
) ([]objectStoreConfig, envDefaultStoreState, []string, error) {
	emptyState := envDefaultStoreState{}
	var backends []types.StorageBackend
	if exists, err := tableExists(env, "storage_backends"); err != nil {
		return nil, emptyState, nil, err
	} else if exists {
		loaded, err := loadStorageBackends(env.DB)
		if err != nil {
			return nil, emptyState, nil, err
		}
		backends = loaded
	}
	usage, err := loadTargetStoreUsage(env, tenantID)
	if err != nil {
		return nil, emptyState, nil, err
	}
	var selected []types.StorageBackend
	for _, backend := range backends {
		if backend.Status != types.StorageBackendStatusActive {
			continue
		}
		if backendUsedByTarget(backend, tenantID, usage) {
			selected = append(selected, backend)
		}
	}
	if len(selected) == 0 {
		if backend := types.StorageBackendFromEnvironment(tenantID); backend != nil {
			selected = append(selected, *backend)
		}
	}
	seen := map[string]bool{}
	var out []objectStoreConfig
	var notes []string
	for _, backend := range selected {
		config := objectStoreConfigFromBackend(backend)
		if config.Provider == "" || seen[config.dedupeKey()] {
			continue
		}
		seen[config.dedupeKey()] = true
		out = append(out, config)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].dedupeKey() < out[j].dedupeKey() })
	out, envStore, err := attachEnvDefaultMinioStore(env, tenantID, out)
	if err != nil {
		return nil, emptyState, nil, err
	}
	for _, config := range out {
		if config.Provider == "local" || config.Provider == "minio" {
			continue
		}
		notes = append(notes, fmt.Sprintf(
			"[warn] 存储 %s 不支持按前缀列举删除；delete-tenants 会拒绝删除该空间", config.Provider))
	}
	return out, envStore, notes, nil
}

// backendUsedByTarget 判定一个 active 后端是否属于目标空间实际使用的 store。
// 自有 local/minio 始终参与清理；其余 provider 必须被引用才算使用。
func backendUsedByTarget(
	backend types.StorageBackend, tenantID uint64, usage targetStoreUsage,
) bool {
	provider := strings.ToLower(strings.TrimSpace(backend.Provider))
	if backend.TenantID != tenantID {
		return usage.targetIDs[backend.ID]
	}
	if provider == "local" || provider == "minio" {
		return true
	}
	return usage.targetIDs[backend.ID] ||
		usage.targetProviders[provider] ||
		usage.globalIDs[backend.ID]
}

func loadTargetStoreUsage(env *Env, tenantID uint64) (targetStoreUsage, error) {
	usage := targetStoreUsage{
		targetIDs:       map[string]bool{},
		targetProviders: map[string]bool{},
		globalIDs:       map[string]bool{},
	}
	if err := collectKnowledgeBaseUsage(env, tenantID, &usage); err != nil {
		return usage, err
	}
	if err := collectKnowledgePathUsage(env, tenantID, &usage); err != nil {
		return usage, err
	}
	if err := collectResourceUsage(env, tenantID, &usage); err != nil {
		return usage, err
	}
	return usage, nil
}

func collectKnowledgeBaseUsage(
	env *Env, tenantID uint64, usage *targetStoreUsage,
) error {
	ready, err := tableReady(env, "knowledge_bases", "tenant_id")
	if err != nil || !ready {
		return err
	}
	hasBackend, err := tableHasColumn(env, "knowledge_bases", "storage_backend_id")
	if err != nil {
		return err
	}
	hasConfig, err := tableHasColumn(env, "knowledge_bases", "storage_provider_config")
	if err != nil {
		return err
	}
	if !hasBackend && !hasConfig {
		return nil
	}
	backendExpr, configExpr := "''", "''"
	if hasBackend {
		backendExpr = "COALESCE(storage_backend_id, '')"
	}
	if hasConfig {
		configExpr = "COALESCE(CAST(storage_provider_config AS TEXT), '')"
	}
	query := fmt.Sprintf(
		"SELECT tenant_id, %s, %s FROM knowledge_bases", backendExpr, configExpr)
	rows, err := env.DB.Raw(query).Rows()
	if err != nil {
		return fmt.Errorf("读取 KB 存储引用失败：%w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rowTenant uint64
		var backendID, configText string
		if scanErr := rows.Scan(&rowTenant, &backendID, &configText); scanErr != nil {
			return fmt.Errorf("读取 KB 存储引用失败：%w", scanErr)
		}
		recordBackendReference(usage, rowTenant, tenantID, backendID)
		if rowTenant == tenantID {
			if provider := providerFromConfig(configText); provider != "" {
				usage.targetProviders[provider] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取 KB 存储引用失败：%w", err)
	}
	return nil
}

func collectKnowledgePathUsage(
	env *Env, tenantID uint64, usage *targetStoreUsage,
) error {
	ready, err := tableReady(env, "knowledges", "tenant_id", "file_path")
	if err != nil || !ready {
		return err
	}
	rows, err := env.DB.Raw(
		"SELECT tenant_id, COALESCE(CAST(file_path AS TEXT), '') FROM knowledges").Rows()
	if err != nil {
		return fmt.Errorf("读取知识路径 scheme 失败：%w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rowTenant uint64
		var filePath string
		if scanErr := rows.Scan(&rowTenant, &filePath); scanErr != nil {
			return fmt.Errorf("读取知识路径 scheme 失败：%w", scanErr)
		}
		referenceID, scheme := objectPathUsage(filePath)
		recordBackendReference(usage, rowTenant, tenantID, referenceID)
		if rowTenant != tenantID {
			continue
		}
		if scheme != "" {
			usage.targetProviders[scheme] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取知识路径 scheme 失败：%w", err)
	}
	return nil
}

func collectResourceUsage(env *Env, tenantID uint64, usage *targetStoreUsage) error {
	ready, err := tableReady(env, "resources", "tenant_id", "provider", "physical_path")
	if err != nil || !ready {
		return err
	}
	hasBackend, err := tableHasColumn(env, "resources", "storage_backend_id")
	if err != nil {
		return err
	}
	backendExpr := "''"
	if hasBackend {
		backendExpr = "COALESCE(storage_backend_id, '')"
	}
	query := fmt.Sprintf(
		"SELECT tenant_id, %s, COALESCE(provider, ''), COALESCE(CAST(physical_path AS TEXT), '') "+
			"FROM resources", backendExpr)
	rows, err := env.DB.Raw(query).Rows()
	if err != nil {
		return fmt.Errorf("读取资源存储引用失败：%w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rowTenant uint64
		var backendID, provider, physicalPath string
		if scanErr := rows.Scan(&rowTenant, &backendID, &provider, &physicalPath); scanErr != nil {
			return fmt.Errorf("读取资源存储引用失败：%w", scanErr)
		}
		recordBackendReference(usage, rowTenant, tenantID, backendID)
		referenceID, pathScheme := objectPathUsage(physicalPath)
		recordBackendReference(usage, rowTenant, tenantID, referenceID)
		if rowTenant != tenantID {
			continue
		}
		if normalized := strings.ToLower(strings.TrimSpace(provider)); normalized != "" {
			usage.targetProviders[normalized] = true
		}
		if pathScheme != "" {
			usage.targetProviders[pathScheme] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取资源存储引用失败：%w", err)
	}
	return nil
}

func recordBackendReference(
	usage *targetStoreUsage, rowTenant, tenantID uint64, backendID string,
) {
	backendID = strings.TrimSpace(backendID)
	if backendID == "" {
		return
	}
	usage.globalIDs[backendID] = true
	if rowTenant == tenantID {
		usage.targetIDs[backendID] = true
	}
}

func providerFromConfig(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var payload struct {
		Provider string `json:"provider"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(payload.Provider))
}
