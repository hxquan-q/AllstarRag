package singletenant

import (
	"fmt"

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
