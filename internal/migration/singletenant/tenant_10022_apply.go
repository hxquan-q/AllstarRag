package singletenant

import (
	"context"
	"fmt"
	"io"

	"github.com/Tencent/WeKnora/internal/logger"
	"gorm.io/gorm"
)

// applyTenant10022 先复制文件并回读校验，再在单事务内切换 DB 归属与路径。
func applyTenant10022(
	ctx context.Context, env *Env, plan *tenant10022Plan, mover *storageFileMover,
) (StepResult, error) {
	plan.TargetBackendID = mover.targetBackendID()
	// 存储驱动会以 App logger 打印完整对象路径；迁移 CLI 自己只输出计数，
	// 这里临时静音应用日志，结束后恢复原 writer。
	previousLogOutput := logger.Output()
	logger.SetOutput(io.Discard)
	defer logger.SetOutput(previousLogOutput)
	copied, err := mover.copyObjects(ctx, plan.Moves)
	if err != nil {
		return StepResult{}, err
	}
	if err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return applyTenant10022Tx(ctx, tx, env, plan, copied.Mapping)
	}); err != nil {
		return StepResult{}, err
	}
	if err := verifyPlanResidual(env, plan); err != nil {
		return StepResult{}, err
	}
	counts := tenant10022PlanCounts(env, plan)
	counts["objects_copied"] = copied.Objects
	counts["objects_verified"] = copied.Verified
	counts["bytes_copied"] = copied.Bytes
	counts["kb_migrated"] = int64(len(plan.IDs))
	notes := append([]string{}, plan.Notes...)
	notes = append(notes, fmt.Sprintf("[done] KB %d、对象 %d（%d 字节）、agent %d 已改归属 10024；旧对象未删除",
		len(plan.IDs), copied.Objects, copied.Bytes, len(plan.MigratedAgents)))
	return StepResult{Counts: counts, Notes: notes}, nil
}

func applyTenant10022Tx(
	_ context.Context, tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	shareStaged, err := stageAgentShares(tx, env, plan)
	if err != nil {
		return err
	}
	if err := updateKnowledgeBases(tx, env, plan, mapping); err != nil {
		return err
	}
	if err := updateKnowledges(tx, env, plan, mapping); err != nil {
		return err
	}
	if err := updateChunks(tx, env, plan, mapping); err != nil {
		return err
	}
	if err := updateTextTables(tx, env, plan, mapping); err != nil {
		return err
	}
	if err := updateResources(tx, env, plan, mapping); err != nil {
		return err
	}
	if err := updateBulkTenantTables(tx, env, plan); err != nil {
		return err
	}
	if err := updateYunzhijiaEmployees(tx, env, plan); err != nil {
		return err
	}
	if err := updateAgentDependencies(tx, env, plan); err != nil {
		return err
	}
	if err := updateCustomAgents(tx, env, plan, mapping); err != nil {
		return err
	}
	if err := finishAgentShares(tx, env, plan, shareStaged); err != nil {
		return err
	}
	return updateShareSourceTenants(tx, env, plan)
}

func updateKnowledgeBases(
	tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	if len(plan.VectorStoreMove) > 0 {
		if err := tx.Table("vector_stores").
			Where("tenant_id = ? AND id IN ?", env.SourceSpaceTenantID, plan.VectorStoreMove).
			UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
			return fmt.Errorf("迁移 vector_stores 归属失败：%w", err)
		}
	}
	for _, kb := range plan.KBs {
		// 目标后端是环境默认（无 DB 行）时写 NULL，避免继续指向 10022 的后端 ID。
		newBackend := plan.TargetBackendID
		newVectorStore := plan.VectorRemap[kb.ID]
		values := map[string]any{
			"tenant_id":          env.TargetTenantID,
			"storage_backend_id": nullableString(newBackend),
			"vector_store_id":    nullableString(newVectorStore),
		}
		result := tx.Table("knowledge_bases").
			Where("id = ? AND tenant_id = ?", kb.ID, env.SourceSpaceTenantID).
			UpdateColumns(values)
		if result.Error != nil {
			return fmt.Errorf("迁移 KB %s 失败：%w", kb.ID, result.Error)
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("迁移 KB %s 影响 %d 行（预期 1），已回滚", kb.ID, result.RowsAffected)
		}
	}
	for _, row := range plan.KBConfigRows {
		for _, item := range []struct {
			column string
			value  *string
		}{
			{"wiki_config", row.WikiConfig},
			{"extract_config", row.Extract},
		} {
			value := stringOrEmpty(item.value)
			if value == "" || len(mapping) == 0 {
				continue
			}
			rewritten, hits := rewritePaths(value, mapping)
			if hits == 0 {
				continue
			}
			if err := updateSingle(tx, "knowledge_bases", item.column, rewritten, "id = ?", row.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func updateKnowledges(
	tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	for _, row := range plan.KnowledgeRows {
		newPath := replacePath(row.Path, mapping)
		// source 也是路径/来源列（file 类型保存原对象路径），verify 会按
		// 真实 schema 扫描到它；只改 file_path 会留下 10022 前缀引用。
		newSource := replacePath(row.Source, mapping)
		result := tx.Table("knowledges").
			Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{
				"tenant_id": env.TargetTenantID, "file_path": newPath, "source": newSource,
			})
		if err := requireOne(result, "knowledge", row.ID); err != nil {
			return err
		}
	}
	return nil
}

func updateChunks(
	tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	for _, row := range plan.ChunkRows {
		newInfo, _ := rewritePaths(row.ImageInfo, mapping)
		newContent, _ := rewritePaths(row.Content, mapping)
		result := tx.Table("chunks").
			Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{
				"tenant_id": env.TargetTenantID, "image_info": newInfo, "content": newContent,
			})
		if err := requireOne(result, "chunk", row.ID); err != nil {
			return err
		}
	}
	for _, row := range plan.ChunkImageRows {
		newURL, _ := rewritePaths(row.URL, mapping)
		newOriginal, _ := rewritePaths(row.OriginalURL, mapping)
		newKey := row.ImageKey
		if newURL != "" {
			newKey = newURL
		} else if newOriginal != "" {
			newKey = newOriginal
		}
		result := tx.Table("chunk_images").
			Where("chunk_id = ? AND image_index = ? AND tenant_id = ?",
				row.ChunkID, row.ImageIndex, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{
				"tenant_id": env.TargetTenantID, "url": newURL,
				"original_url": newOriginal, "image_key": newKey,
			})
		if err := requireAtMostOne(result, "chunk_image", row.ChunkID); err != nil {
			return err
		}
	}
	// chunk_images 已按主键 (chunk_id,image_index) 逐行迁移；不再做按 KB 的兜底
	// UPDATE（提交后父行已改归属，兜底会静默更新 0 行，M-6）。
	return nil
}

func updateTextTables(
	tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	for _, row := range plan.ChunkRevision {
		newContent, _ := rewritePaths(row.Content, mapping)
		result := tx.Table("chunk_revisions").
			Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{"tenant_id": env.TargetTenantID, "content": newContent})
		if err := requireOne(result, "chunk_revision", row.ID); err != nil {
			return err
		}
	}
	for _, row := range plan.WikiRows {
		newContent, _ := rewritePaths(row.Content, mapping)
		newSummary, _ := rewritePaths(row.Summary, mapping)
		result := tx.Table("wiki_pages").Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{
				"tenant_id": env.TargetTenantID, "content": newContent, "summary": newSummary,
			})
		if err := requireOne(result, "wiki_page", row.ID); err != nil {
			return err
		}
	}
	for _, row := range plan.WikiRevision {
		newContent, _ := rewritePaths(row.Content, mapping)
		result := tx.Table("wiki_page_revisions").
			Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{"tenant_id": env.TargetTenantID, "content": newContent})
		if err := requireOne(result, "wiki_revision", row.ID); err != nil {
			return err
		}
	}
	return nil
}

func updateResources(
	tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	for _, row := range plan.ResourceRows {
		newPath := replacePath(row.Path, mapping)
		newHash := resourceLocationHash(newPath)
		if !row.Deleted {
			if err := ensureResourceLocationFree(tx, env, row.ID, newHash); err != nil {
				return err
			}
		}
		backend := plan.TargetBackendID
		result := tx.Table("resources").
			Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(map[string]any{
				"tenant_id": env.TargetTenantID, "storage_backend_id": nullableString(backend),
				"physical_path": newPath, "location_hash": newHash,
			})
		if err := requireOne(result, "resource", row.ID); err != nil {
			return err
		}
	}
	return nil
}

func ensureResourceLocationFree(tx *gorm.DB, env *Env, resourceID, hash string) error {
	var n int64
	err := tx.Table("resources").
		Where("tenant_id = ? AND location_hash = ? AND deleted_at IS NULL AND id <> ?",
			env.TargetTenantID, hash, resourceID).Count(&n).Error
	if err != nil {
		return fmt.Errorf("检查资源路径冲突失败：%w", err)
	}
	if n > 0 {
		return fmt.Errorf("资源 %s 的新 location_hash 在 10024 已存在，拒绝覆盖", resourceID)
	}
	return nil
}

func updateBulkTenantTables(tx *gorm.DB, env *Env, plan *tenant10022Plan) error {
	if len(plan.IDs) == 0 {
		return nil
	}
	tables := []string{"knowledge_tags", "wiki_folders", "wiki_page_issues"}
	for _, table := range tables {
		if !tableExistsOn(tx, table) {
			continue
		}
		hasKB, err := tableHasColumnOn(tx, env, table, "knowledge_base_id")
		if err != nil {
			return err
		}
		query := tx.Table(table).Where("tenant_id = ?", env.SourceSpaceTenantID)
		if hasKB {
			query = query.Where("knowledge_base_id IN ?", plan.IDs)
		}
		if hasDeleted, err := tableHasColumnOn(tx, env, table, "deleted_at"); err != nil {
			return err
		} else if hasDeleted {
			query = query.Where("deleted_at IS NULL")
		}
		if err := query.UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
			return fmt.Errorf("迁移 %s 归属失败：%w", table, err)
		}
	}
	if len(plan.ResourceIDs) > 0 {
		if err := tx.Table("resource_bindings").
			Where("tenant_id = ? AND resource_id IN ?", env.SourceSpaceTenantID, plan.ResourceIDs).
			UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
			return fmt.Errorf("迁移 resource_bindings 失败：%w", err)
		}
	}
	return nil
}

// updateYunzhijiaEmployees 把源空间的云之家员工重归属到目标空间。
// user_id/blocked/disabled_by_sync/status 不在更新列内；open_id 全局唯一，
// 直接 UPDATE，不做跨空间去重。
func updateYunzhijiaEmployees(tx *gorm.DB, env *Env, plan *tenant10022Plan) error {
	result := tx.Table("yunzhijia_employees").
		Where("tenant_id = ?", env.SourceSpaceTenantID).
		UpdateColumn("tenant_id", env.TargetTenantID)
	if result.Error != nil {
		return fmt.Errorf("迁移 yunzhijia_employees 归属失败：%w", result.Error)
	}
	plan.YzjEmployeesMigrated = result.RowsAffected
	return nil
}

func updateAgentDependencies(tx *gorm.DB, env *Env, plan *tenant10022Plan) error {
	if err := moveSandboxConfigs(tx, env, plan.SandboxMoves); err != nil {
		return err
	}
	if len(plan.MCPMoves) > 0 {
		if err := tx.Table("mcp_services").Where("tenant_id = ? AND id IN ?",
			env.SourceSpaceTenantID, plan.MCPMoves).
			UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
			return fmt.Errorf("迁移 mcp_services 失败：%w", err)
		}
	}
	if len(plan.SkillMoves) > 0 {
		ids := make([]string, 0, len(plan.SkillMoves))
		for _, skill := range plan.SkillMoves {
			ids = append(ids, skill.ID)
		}
		if err := tx.Table("tenant_skills").Where("tenant_id = ? AND id IN ?",
			env.SourceSpaceTenantID, ids).
			UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
			return fmt.Errorf("迁移 tenant_skills 失败：%w", err)
		}
	}
	if len(plan.SandboxMoves) > 0 {
		if tableExistsOn(tx, "tenant_skill_snapshots") {
			if err := tx.Table("tenant_skill_snapshots").
				Where("tenant_id = ? AND sandbox_config_id IN ?",
					env.SourceSpaceTenantID, plan.SandboxMoves).
				UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
				return fmt.Errorf("迁移 tenant_skill_snapshots 失败：%w", err)
			}
		}
	}
	return nil
}

func moveSandboxConfigs(tx *gorm.DB, env *Env, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	var rows []struct {
		ID   string `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	if err := tx.Table("tenant_sandbox_configs").Select("id, name").
		Where("tenant_id = ? AND id IN ?", env.SourceSpaceTenantID, ids).Scan(&rows).Error; err != nil {
		return fmt.Errorf("读取 tenant_sandbox_configs 失败：%w", err)
	}
	for _, row := range rows {
		var n int64
		if err := tx.Table("tenant_sandbox_configs").
			Where("tenant_id = ? AND name = ? AND deleted_at IS NULL", env.TargetTenantID, row.Name).
			Count(&n).Error; err != nil {
			return fmt.Errorf("检查 sandbox 重名失败：%w", err)
		}
		if n > 0 {
			return fmt.Errorf("sandbox 配置 %s 在 10024 已有同名实例，拒绝覆盖", row.ID)
		}
	}
	if err := tx.Table("tenant_sandbox_configs").Where("tenant_id = ? AND id IN ?",
		env.SourceSpaceTenantID, ids).
		UpdateColumn("tenant_id", env.TargetTenantID).Error; err != nil {
		return fmt.Errorf("迁移 tenant_sandbox_configs 失败：%w", err)
	}
	return nil
}

func updateCustomAgents(
	tx *gorm.DB, env *Env, plan *tenant10022Plan, mapping map[string]string,
) error {
	for _, row := range plan.MigratedAgents {
		newConfig, hits := rewritePaths(row.Config, mapping)
		values := map[string]any{"tenant_id": env.TargetTenantID}
		if hits > 0 {
			values["config"] = newConfig
		}
		result := tx.Table("custom_agents").
			Where("id = ? AND tenant_id = ?", row.ID, env.SourceSpaceTenantID).
			UpdateColumns(values)
		if err := requireOne(result, "agent", row.ID); err != nil {
			return err
		}
	}
	return nil
}

func stageAgentShares(tx *gorm.DB, env *Env, plan *tenant10022Plan) (bool, error) {
	if plan.ShareCount == 0 || !plan.Tables["agent_shares"].Exists {
		return false, nil
	}
	ids := make([]string, 0, len(plan.MigratedAgents))
	for _, row := range plan.MigratedAgents {
		ids = append(ids, row.ID)
	}
	list, args := inList(ids)
	args = append(args, env.SourceSpaceTenantID)
	if err := tx.Exec("DROP TABLE IF EXISTS t16_agent_shares_stage").Error; err != nil {
		return false, fmt.Errorf("清理 agent_shares 暂存表失败：%w", err)
	}
	// custom_agents 是复合主键（id + tenant_id）；只处理 10022 作为来源的共享，
	// 避免别的空间同 ID agent 的共享被改写。
	create := "CREATE TEMP TABLE t16_agent_shares_stage AS SELECT * FROM agent_shares " +
		"WHERE agent_id IN (" + list + ") AND source_tenant_id = ?"
	if err := tx.Exec(create, args...).Error; err != nil {
		return false, fmt.Errorf("暂存 agent_shares 失败：%w", err)
	}
	del := "DELETE FROM agent_shares WHERE agent_id IN (" + list + ") AND source_tenant_id = ?"
	if err := tx.Exec(del, args...).Error; err != nil {
		return false, fmt.Errorf("删除旧 agent_shares 失败：%w", err)
	}
	return true, nil
}

func finishAgentShares(tx *gorm.DB, env *Env, plan *tenant10022Plan, staged bool) error {
	if !staged {
		return nil
	}
	insert := `INSERT INTO agent_shares
		(id, agent_id, organization_id, shared_by_user_id, source_tenant_id, permission,
		 created_at, updated_at, deleted_at)
		SELECT id, agent_id, organization_id, shared_by_user_id, ?, permission,
		       created_at, updated_at, deleted_at
		FROM t16_agent_shares_stage`
	if err := tx.Exec(insert, env.TargetTenantID).Error; err != nil {
		return fmt.Errorf("重建 agent_shares 失败：%w", err)
	}
	if err := tx.Exec("DROP TABLE IF EXISTS t16_agent_shares_stage").Error; err != nil {
		return fmt.Errorf("清理 agent_shares 暂存表失败：%w", err)
	}
	return updateTenantDisabledShares(tx, env, plan)
}

func updateTenantDisabledShares(tx *gorm.DB, env *Env, plan *tenant10022Plan) error {
	if !tableExistsOn(tx, "tenant_disabled_shared_agents") || len(plan.MigratedAgents) == 0 {
		return nil
	}
	ids := make([]string, 0, len(plan.MigratedAgents))
	for _, row := range plan.MigratedAgents {
		ids = append(ids, row.ID)
	}
	list, args := inList(ids)
	conflict := `DELETE FROM tenant_disabled_shared_agents WHERE tenant_id = ? AND source_tenant_id = ?
		AND agent_id IN (` + list + `) AND EXISTS (
			SELECT 1 FROM tenant_disabled_shared_agents b
			WHERE b.tenant_id = tenant_disabled_shared_agents.tenant_id
			  AND b.agent_id = tenant_disabled_shared_agents.agent_id
			  AND b.source_tenant_id = ?)`
	allArgs := append([]any{env.TargetTenantID, env.SourceSpaceTenantID}, args...)
	allArgs = append(allArgs, env.TargetTenantID)
	if err := tx.Exec(conflict, allArgs...).Error; err != nil {
		return fmt.Errorf("清理 tenant_disabled_shared_agents 冲突失败：%w", err)
	}
	update := `UPDATE tenant_disabled_shared_agents SET source_tenant_id = ?
		WHERE tenant_id = ? AND source_tenant_id = ? AND agent_id IN (` + list + `)`
	allArgs = append([]any{env.TargetTenantID, env.TargetTenantID, env.SourceSpaceTenantID}, args...)
	if err := tx.Exec(update, allArgs...).Error; err != nil {
		return fmt.Errorf("迁移 tenant_disabled_shared_agents 失败：%w", err)
	}
	return nil
}

func updateShareSourceTenants(tx *gorm.DB, env *Env, plan *tenant10022Plan) error {
	if len(plan.IDs) == 0 {
		return nil
	}
	if !tableExistsOn(tx, "kb_shares") {
		return nil
	}
	err := tx.Table("kb_shares").
		Where("knowledge_base_id IN ? AND source_tenant_id = ?", plan.IDs, env.SourceSpaceTenantID).
		UpdateColumn("source_tenant_id", env.TargetTenantID).Error
	if err != nil {
		return fmt.Errorf("迁移 kb_shares 来源空间失败：%w", err)
	}
	return nil
}
