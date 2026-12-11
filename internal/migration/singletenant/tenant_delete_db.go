package singletenant

import "fmt"

// deleteOrderedTenantTables 是带 tenant_id 的已知业务表，按「子表 → 父表」
// 顺序物理删除。未列出的 tenant_id 表由 deleteOneTenantDB 动态补删。
var deleteOrderedTenantTables = []string{
	"chunk_images", "chunk_revisions", "chunks", "knowledge_tags", "knowledges",
	"wiki_page_revisions", "wiki_page_issues", "wiki_pages", "wiki_folders",
	"message_suggestion_events", "message_suggestion_sets", "sessions",
	"temporary_documents",
	"permission_group_knowledge_bases", "permission_group_agents",
	"permission_group_members", "permission_user_grants", "permission_groups",
	"resource_bindings", "resources",
	"agent_prompts", "agent_run_suspensions", "agent_collaborations", "agent_grants",
	"mcp_metadata", "mcp_oauth_tokens", "mcp_oauth_clients", "mcp_tool_approvals",
	"mcp_endpoints", "mcp_services", "custom_agents",
	"im_channel_sessions", "im_channels", "sync_logs", "data_sources",
	"automation_runs", "automations", "notifications",
	"memory_item_embeddings", "memory_doc_affinity", "memory_items",
	"memory_subjects", "memory_tombstones",
	"tenant_sandbox_configs", "tenant_skill_catalog", "tenant_skill_snapshots",
	"tenant_skills", "tenant_user_env_vars",
	"task_pending_ops", "task_dead_letters",
	"yunzhijia_employees", "yunzhijia_sync_runs",
	"knowledge_bases",
	"models", "vector_stores", "storage_backends", "embed_channels", "web_search_providers",
	"tenant_members", "tenant_invitations", "tenant_api_keys",
}

// deleteChildByParent 是没有 tenant_id、只能按父表归属删除的子表。
// 必须在父表被删之前执行。
var deleteChildByParent = []struct {
	child  string
	column string
	parent string
}{
	{"embeddings", "knowledge_id", "knowledges"},
	{"knowledge_processing_spans", "knowledge_id", "knowledges"},
	{"messages", "session_id", "sessions"},
	{"message_artifacts", "session_id", "sessions"},
	{"resource_access_grants", "resource_id", "resources"},
	{"session_sandbox_assignments", "session_id", "sessions"},
	{"browser_task_interruptions", "session", "sessions"},
}

// deleteTenantColumnTables 用非 tenant_id 的列判定归属的表。
var deleteTenantColumnTables = []struct {
	table  string
	column string
}{
	{"browser_devices", "tenant"},
	{"browser_pairings", "tenant"},
}

// sandboxUserMachineColumns 是 sandbox_user_machines 的归属列。
var sandboxUserMachineColumns = []string{"owner_tenant_id", "config_tenant_id"}

// deleteOneTenantDB 删除一个空间的 DB 行：先无 tenant_id 子表，再按外键
// 顺序删 tenant_id 表，最后删 tenants 行。audit_logs 始终保留。
func deleteOneTenantDB(env *Env, tenantID uint64) (map[string]int64, error) {
	counts := map[string]int64{}
	if err := deleteChildByParentRows(env, tenantID, counts); err != nil {
		return nil, err
	}
	if err := deleteSpecialTenantRows(env, tenantID, counts); err != nil {
		return nil, err
	}
	handled := map[string]bool{}
	for _, table := range deleteOrderedTenantTables {
		handled[table] = true
		if err := deleteTenantRows(env, table, tenantID, counts); err != nil {
			return nil, err
		}
	}
	remaining, err := tenantScopedTables(env)
	if err != nil {
		return nil, err
	}
	for _, table := range remaining {
		if handled[table] {
			continue
		}
		if err := deleteTenantRows(env, table, tenantID, counts); err != nil {
			return nil, err
		}
	}
	return counts, nil
}

// deleteTenantRowByID 最后删除 tenants 行；行不存在（重跑）也算成功。
func deleteTenantRowByID(env *Env, tenantID uint64, counts map[string]int64) error {
	res := env.DB.Exec("DELETE FROM tenants WHERE id = ?", tenantID)
	if res.Error != nil {
		return fmt.Errorf("删除空间 %d 的 tenants 行失败：%w", tenantID, res.Error)
	}
	counts["tenants"] += res.RowsAffected
	return nil
}

// deleteChildBatchSize 是子表按父键分批删除的每批父键数，避免单条 DELETE
// 长时间持锁或触发 statement_timeout。
const deleteChildBatchSize = 500

// deleteChildByParentRows 按父表归属分批删除无 tenant_id 的子表。
func deleteChildByParentRows(env *Env, tenantID uint64, counts map[string]int64) error {
	for _, spec := range deleteChildByParent {
		ready, err := tableReady(env, spec.child, spec.column)
		if err != nil {
			return err
		}
		if !ready {
			continue
		}
		parentReady, err := tableReady(env, spec.parent, "id", "tenant_id")
		if err != nil {
			return err
		}
		if !parentReady {
			continue
		}
		if err := deleteChildBatches(env, spec.child, spec.column, spec.parent, tenantID, counts); err != nil {
			return err
		}
	}
	return deleteKnowledgeTagRelations(env, tenantID, counts)
}

// deleteChildBatches 按 parent.id 键集分页，分批删除 child.column IN 父键。
func deleteChildBatches(
	env *Env, child, column, parent string, tenantID uint64, counts map[string]int64,
) error {
	after := ""
	for {
		var ids []string
		query := env.DB.Table(parent).Select("id").Where("tenant_id = ?", tenantID)
		if after != "" {
			query = query.Where("id > ?", after)
		}
		if err := query.Order("id").Limit(deleteChildBatchSize).Pluck("id", &ids).Error; err != nil {
			return fmt.Errorf("读取 %s 父键失败：%w", parent, err)
		}
		if len(ids) == 0 {
			return nil
		}
		res := env.DB.Exec("DELETE FROM "+quoteIdentifier(env, child)+
			" WHERE "+quoteIdentifier(env, column)+" IN ?", ids)
		if res.Error != nil {
			return fmt.Errorf("删除 %s（父表 %s）失败：%w", child, parent, res.Error)
		}
		counts[child] += res.RowsAffected
		after = ids[len(ids)-1]
	}
}

// deleteKnowledgeTagRelations 的知识标签关系表有两个父表，分别按知识和标签归属清。
func deleteKnowledgeTagRelations(env *Env, tenantID uint64, counts map[string]int64) error {
	ready, err := tableReady(env, "knowledge_tag_relations", "knowledge_id", "tag_id")
	if err != nil || !ready {
		return err
	}
	if err := deleteChildBatches(env, "knowledge_tag_relations", "knowledge_id",
		"knowledges", tenantID, counts); err != nil {
		return err
	}
	return deleteChildBatches(env, "knowledge_tag_relations", "tag_id",
		"knowledge_tags", tenantID, counts)
}

// deleteSpecialTenantRows 处理归属列不是 tenant_id 的表。
func deleteSpecialTenantRows(env *Env, tenantID uint64, counts map[string]int64) error {
	for _, spec := range deleteTenantColumnTables {
		ready, err := tableReady(env, spec.table, spec.column)
		if err != nil {
			return err
		}
		if !ready {
			continue
		}
		res := env.DB.Exec("DELETE FROM "+quoteIdentifier(env, spec.table)+
			" WHERE "+quoteIdentifier(env, spec.column)+" = ?", tenantID)
		if res.Error != nil {
			return fmt.Errorf("删除 %s 失败：%w", spec.table, res.Error)
		}
		counts[spec.table] += res.RowsAffected
	}
	ready, err := tableReady(env, "sandbox_user_machines", sandboxUserMachineColumns...)
	if err != nil {
		return err
	}
	if !ready {
		return nil
	}
	res := env.DB.Exec(`DELETE FROM sandbox_user_machines
        WHERE owner_tenant_id = ? OR config_tenant_id = ?`, tenantID, tenantID)
	if res.Error != nil {
		return fmt.Errorf("删除 sandbox_user_machines 失败：%w", res.Error)
	}
	counts["sandbox_user_machines"] += res.RowsAffected
	return deleteSessionSandboxByConfig(env, tenantID, counts)
}

// deleteSessionSandboxByConfig 清理 config_tenant_id 指向本空间的沙箱分配行，
// 但不删 10000/10024 会话行（它们只是借用了待删空间的 sandbox 配置）。
func deleteSessionSandboxByConfig(env *Env, tenantID uint64, counts map[string]int64) error {
	ready, err := tableReady(env, "session_sandbox_assignments", "config_tenant_id")
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("缺少 session_sandbox_assignments.config_tenant_id，无法清理沙箱分配")
	}
	res := env.DB.Exec(`DELETE FROM session_sandbox_assignments
        WHERE config_tenant_id = ?
          AND NOT EXISTS (SELECT 1 FROM sessions s
              WHERE s.id = session_sandbox_assignments.session_id AND s.tenant_id IN ?)`,
		tenantID, ProtectedTenantIDs)
	if res.Error != nil {
		return fmt.Errorf("删除 session_sandbox_assignments 失败：%w", res.Error)
	}
	counts["session_sandbox_assignments"] += res.RowsAffected
	return nil
}

// deleteTenantRows 按 tenant_id 删除一张表；表或列不存在时跳过。
func deleteTenantRows(env *Env, table string, tenantID uint64, counts map[string]int64) error {
	ready, err := tableReady(env, table, "tenant_id")
	if err != nil {
		return err
	}
	if !ready {
		return nil
	}
	res := env.DB.Exec("DELETE FROM "+quoteIdentifier(env, table)+" WHERE tenant_id = ?", tenantID)
	if res.Error != nil {
		return fmt.Errorf("删除 %s 失败：%w", table, res.Error)
	}
	counts[table] += res.RowsAffected
	return nil
}
