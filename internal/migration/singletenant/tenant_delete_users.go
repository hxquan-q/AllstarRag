package singletenant

import (
	"encoding/json"
	"fmt"
	"strings"
)

// clearTargetOrphanHomes 在删除一个空间的 tenants 行之前，把被 accept 的孤儿
// 账号 home 显式置 NULL。只作用于清单内 ID，且要求这些 ID 当前 home 就是该空间；
// 若空间下还有清单外的未软删账号仍以它为 home，说明 T17 有漏网，直接 FAIL。
func clearTargetOrphanHomes(env *Env, target tenantDeleteTarget, counts map[string]int64) error {
	unexpected, err := countUnexpectedHome(env, target.ID, target.OrphanIDs)
	if err != nil {
		return err
	}
	if unexpected > 0 {
		return fmt.Errorf("空间 %d 下仍有 %d 个未软删账号不在 accept 孤儿清单内；"+
			"先复核 T17 账号并入，不能把清单外账号一起置空", target.ID, unexpected)
	}
	if len(target.OrphanIDs) == 0 {
		return nil
	}
	var pending int64
	if err := env.DB.Table("users").
		Where("id IN ? AND tenant_id = ?", target.OrphanIDs, target.ID).
		Count(&pending).Error; err != nil {
		return fmt.Errorf("统计空间 %d 待置空孤儿失败：%w", target.ID, err)
	}
	if pending == 0 {
		// home 已置空（重跑幂等）；last_active 仍可能待清理，继续尝试。
		return clearOrphanLastActive(env, target.OrphanIDs, counts)
	}
	if pending != int64(len(target.OrphanIDs)) {
		return fmt.Errorf("空间 %d 的 accept 孤儿清单有 %d 个账号当前 home 不是该空间；"+
			"拒绝部分置空", target.ID, int64(len(target.OrphanIDs))-pending)
	}
	res := env.DB.Exec("UPDATE users SET tenant_id = NULL, updated_at = ? "+
		"WHERE id IN ? AND tenant_id = ?", utcTimestamp(), target.OrphanIDs, target.ID)
	if res.Error != nil {
		return fmt.Errorf("置空空间 %d 孤儿 home 失败：%w", target.ID, res.Error)
	}
	if res.RowsAffected != int64(len(target.OrphanIDs)) {
		return fmt.Errorf("置空空间 %d 孤儿 home 影响 %d 行，预期 %d 行",
			target.ID, res.RowsAffected, len(target.OrphanIDs))
	}
	counts["orphan_homes_cleared"] += res.RowsAffected
	return clearOrphanLastActive(env, target.OrphanIDs, counts)
}

// clearMissingHomeOrphans 处理 home 指向已不存在、又不在本次清单里的孤儿，
// 仍按窄条件只动清单内 ID。
func clearMissingHomeOrphans(env *Env, ids []string, counts map[string]int64) error {
	if len(ids) == 0 {
		return nil
	}
	res := env.DB.Exec("UPDATE users SET tenant_id = NULL, updated_at = ? "+
		"WHERE id IN ? AND tenant_id IS NOT NULL AND tenant_id NOT IN ?",
		utcTimestamp(), ids, ProtectedTenantIDs)
	if res.Error != nil {
		return fmt.Errorf("置空无主空间孤儿 home 失败：%w", res.Error)
	}
	counts["orphan_homes_cleared"] += res.RowsAffected
	return clearOrphanLastActive(env, ids, counts)
}

// countUnexpectedHome 统计以 tenantID 为 home 的未软删账号中不在 accept 清单内的数量。
func countUnexpectedHome(env *Env, tenantID uint64, orphanIDs []string) (int64, error) {
	query := env.DB.Table("users").Where("tenant_id = ? AND deleted_at IS NULL", tenantID)
	if len(orphanIDs) > 0 {
		query = query.Where("id NOT IN ?", orphanIDs)
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计空间 %d 清单外 home 账号失败：%w", tenantID, err)
	}
	return n, nil
}

// clearOrphanLastActive 把孤儿账号 preferences.last_active_tenant_id 中指向
// 非保护空间的值删掉；列不存在或 JSON 非法时跳过并计数。
func clearOrphanLastActive(env *Env, ids []string, counts map[string]int64) error {
	exists, err := tableHasColumn(env, "users", "preferences")
	if err != nil || !exists {
		return err
	}
	var rows []struct {
		ID          string `gorm:"column:id"`
		Preferences string `gorm:"column:preferences"`
	}
	if err := env.DB.Table("users").Select("id, preferences").
		Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return fmt.Errorf("读取孤儿账号偏好失败：%w", err)
	}
	now := utcTimestamp()
	for _, row := range rows {
		fields := map[string]json.RawMessage{}
		if strings.TrimSpace(row.Preferences) != "" {
			if err := json.Unmarshal([]byte(row.Preferences), &fields); err != nil {
				counts["orphan_last_active_invalid"]++
				continue
			}
		}
		last := lastActiveTenantID(fields)
		if last == nil || IsProtectedTenant(*last) {
			continue
		}
		delete(fields, "last_active_tenant_id")
		payload, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		affected, err := updateUserPreferences(env, row.ID, string(payload), now)
		if err != nil {
			return fmt.Errorf("清理孤儿 last_active_tenant_id 失败：%w", err)
		}
		if affected != 1 {
			return fmt.Errorf("清理孤儿 last_active_tenant_id 影响 %d 行，预期 1 行", affected)
		}
		counts["orphan_last_active_cleared"]++
	}
	return nil
}

func updateUserPreferences(env *Env, userID, payload, now string) (int64, error) {
	if env.Dialect == DialectPostgres {
		res := env.DB.Exec(
			"UPDATE users SET preferences = CAST(? AS jsonb), updated_at = ? WHERE id = ?",
			payload, now, userID)
		return res.RowsAffected, res.Error
	}
	res := env.DB.Exec("UPDATE users SET preferences = ?, updated_at = ? WHERE id = ?",
		payload, now, userID)
	return res.RowsAffected, res.Error
}
