package singletenant

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// t17MergeMetrics 累计 merge-users 的实际写入与审计计数。
type t17MergeMetrics struct {
	joinedNew          int64
	upgraded           int64
	removedMemberships int64
	homesSynced        int64
	lastActiveSynced   int64
	tokensRevoked      int64
	auditsWritten      int64
	roleOwnerTotal     int64
	roleAdminTotal     int64
	roleViewerTotal    int64
}

func (m *t17MergeMetrics) counts() map[string]int64 {
	return map[string]int64{
		"joined_new_actual":          m.joinedNew,
		"upgraded_actual":            m.upgraded,
		"removed_memberships_actual": m.removedMemberships,
		"homes_synced":               m.homesSynced,
		"last_active_synced":         m.lastActiveSynced,
		"tokens_revoked":             m.tokensRevoked,
		"audits_written":             m.auditsWritten,
		"role_owner_total":           m.roleOwnerTotal,
		"role_admin_total":           m.roleAdminTotal,
		"role_viewer_total":          m.roleViewerTotal,
	}
}

func applyT17Merge(env *Env, plan *t17MergePlan) (map[string]int64, error) {
	metrics := &t17MergeMetrics{}
	touched := make([]string, 0, len(plan.moves))
	err := env.DB.Transaction(func(tx *gorm.DB) error {
		now := utcNow()
		for index := range plan.moves {
			if err := applyT17MergeMove(tx, env, &plan.moves[index], now, metrics); err != nil {
				return err
			}
			touched = append(touched, plan.moves[index].user.ID)
		}
		homes, lastActive, err := syncT17HomePointers(tx, env, now)
		if err != nil {
			return err
		}
		metrics.homesSynced, metrics.lastActiveSynced = homes, lastActive
		revoked, err := revokeT17Tokens(tx, touched)
		if err != nil {
			return err
		}
		metrics.tokensRevoked = revoked
		if err := writeT17MergeAudits(tx, plan, metrics); err != nil {
			return err
		}
		return collectT17RoleCounts(tx, metrics)
	})
	if err != nil {
		return nil, err
	}
	return metrics.counts(), nil
}

func applyT17MergeMove(tx *gorm.DB, env *Env, move *t17MergeMove,
	now time.Time, metrics *t17MergeMetrics,
) error {
	removed, err := removeT17ActiveOutsideProtected(tx, move.user.ID, now)
	if err != nil {
		return err
	}
	if removed != int64(len(move.oldActive)) {
		return fmt.Errorf("移除旧空间成员行影响 %d 行（预期 %d），已回滚（%s）",
			removed, len(move.oldActive), maskUserIdentifier(move.user.ID))
	}
	metrics.removedMemberships += removed
	switch {
	case move.existing != nil && move.upgrade:
		updates := map[string]any{"role": move.desired, "updated_at": now}
		res := tx.Table("tenant_members").
			Where("user_id = ? AND tenant_id = ? AND deleted_at IS NULL AND role = ?",
				move.user.ID, ProtectedTenantIDMain, move.existing.Role).
			UpdateColumns(updates)
		if err := requireOne(res, "tenant_members.role", move.user.ID); err != nil {
			return err
		}
		metrics.upgraded++
	case move.existing != nil:
		// 已是 10024 成员且角色不低：不降级，只清理旧空间 active 行。
	case move.restorable != nil:
		res := tx.Table("tenant_members").
			Where("user_id = ? AND tenant_id = ? AND deleted_at IS NOT NULL",
				move.user.ID, ProtectedTenantIDMain).
			UpdateColumns(map[string]any{
				"deleted_at": nil, "role": move.desired, "status": "active",
				"updated_at": now,
			})
		if err := requireOne(res, "tenant_members.restore", move.user.ID); err != nil {
			return err
		}
		metrics.joinedNew++
	default:
		row := map[string]any{
			"user_id": move.user.ID, "tenant_id": ProtectedTenantIDMain,
			"role": move.desired, "status": "active", "invited_by": nil,
			"joined_at": now, "created_at": now, "updated_at": now,
			"deleted_at": nil,
		}
		if err := tx.Table("tenant_members").Create(row).Error; err != nil {
			return fmt.Errorf("加入 10024 失败（%s）：%w", maskUserIdentifier(move.user.ID), err)
		}
		metrics.joinedNew++
	}
	return nil
}

// removeT17ActiveOutsideProtected 软删用户在非 10000/10024 空间的 active 成员行。
func removeT17ActiveOutsideProtected(tx *gorm.DB, userID string, now time.Time) (int64, error) {
	res := tx.Table("tenant_members").
		Where("user_id = ? AND status = ? AND deleted_at IS NULL AND tenant_id NOT IN ?",
			userID, "active", ProtectedTenantIDs).
		UpdateColumns(map[string]any{"deleted_at": now, "updated_at": now})
	if res.Error != nil {
		return 0, fmt.Errorf("移除旧空间成员行失败（%s）：%w", maskUserIdentifier(userID), res.Error)
	}
	return res.RowsAffected, nil
}

// syncT17HomePointers 把 10024 active 成员的用户 home / last_active 指针
// 从待删空间收敛到 10024；指针已是 10000/10024 时不动。
func syncT17HomePointers(tx *gorm.DB, env *Env, now time.Time) (int64, int64, error) {
	var ids []string
	err := tx.Table("tenant_members").Distinct("user_id").
		Where("tenant_id = ? AND status = ? AND deleted_at IS NULL",
			ProtectedTenantIDMain, "active").Pluck("user_id", &ids).Error
	if err != nil {
		return 0, 0, fmt.Errorf("读取 10024 active 成员失败：%w", err)
	}
	if len(ids) == 0 {
		return 0, 0, nil
	}
	res := tx.Table("users").
		Where("id IN ? AND (tenant_id IS NULL OR tenant_id NOT IN ?)", ids, ProtectedTenantIDs).
		UpdateColumns(map[string]any{"tenant_id": ProtectedTenantIDMain, "updated_at": now})
	if res.Error != nil {
		return 0, 0, fmt.Errorf("同步 users.tenant_id 失败：%w", res.Error)
	}
	lastActive, err := syncT17LastActive(tx, env, ids, now)
	if err != nil {
		return 0, 0, err
	}
	return res.RowsAffected, lastActive, nil
}

func syncT17LastActive(tx *gorm.DB, env *Env, ids []string, now time.Time) (int64, error) {
	var rows []t17UserRow
	if err := tx.Table("users").Select("id, preferences").
		Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return 0, fmt.Errorf("读取用户偏好失败：%w", err)
	}
	var synced int64
	for index := range rows {
		updated, err := t17SetLastActive(tx, env, &rows[index], now)
		if err != nil {
			return 0, err
		}
		if updated {
			synced++
		}
	}
	return synced, nil
}

func t17SetLastActive(tx *gorm.DB, env *Env, row *t17UserRow, now time.Time) (bool, error) {
	raw := strings.TrimSpace(row.Preferences)
	if raw == "" || raw == "{}" {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return false, fmt.Errorf("用户偏好不是合法 JSON（%s）：%w", maskUserIdentifier(row.ID), err)
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	last := lastActiveTenantID(fields)
	if last == nil || IsProtectedTenant(*last) {
		return false, nil
	}
	encoded, err := json.Marshal(ProtectedTenantIDMain)
	if err != nil {
		return false, err
	}
	fields["last_active_tenant_id"] = encoded
	payload, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	var execErr error
	if env.Dialect == DialectPostgres {
		execErr = tx.Exec(
			"UPDATE users SET preferences = CAST(? AS jsonb), updated_at = ? WHERE id = ?",
			string(payload), now, row.ID).Error
	} else {
		execErr = tx.Exec(
			"UPDATE users SET preferences = ?, updated_at = ? WHERE id = ?",
			string(payload), now, row.ID).Error
	}
	if execErr != nil {
		return false, fmt.Errorf("同步 last_active_tenant_id 失败（%s）：%w",
			maskUserIdentifier(row.ID), execErr)
	}
	return true, nil
}

func lastActiveTenantID(fields map[string]json.RawMessage) *uint64 {
	raw, ok := fields["last_active_tenant_id"]
	if !ok {
		return nil
	}
	var value uint64
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return &value
}

// revokeT17Tokens 吊销被并入/改角色账号的旧会话令牌；无 auth_tokens 表时跳过。
func revokeT17Tokens(tx *gorm.DB, userIDs []string) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	if !tx.Migrator().HasTable("auth_tokens") {
		return 0, nil
	}
	res := tx.Table("auth_tokens").
		Where("user_id IN ? AND is_revoked = ?", userIDs, false).
		UpdateColumns(map[string]any{"is_revoked": true, "updated_at": utcNow()})
	if res.Error != nil {
		return 0, fmt.Errorf("吊销旧会话失败：%w", res.Error)
	}
	return res.RowsAffected, nil
}

func collectT17RoleCounts(tx *gorm.DB, metrics *t17MergeMetrics) error {
	for role, target := range map[string]*int64{
		t17RoleOwner:  &metrics.roleOwnerTotal,
		t17RoleAdmin:  &metrics.roleAdminTotal,
		t17RoleViewer: &metrics.roleViewerTotal,
	} {
		n, err := countT17Rows(tx,
			"SELECT COUNT(*) FROM tenant_members WHERE tenant_id = ? AND role = ? "+
				"AND status = 'active' AND deleted_at IS NULL",
			ProtectedTenantIDMain, role)
		if err != nil {
			return err
		}
		*target = n
	}
	return nil
}

func writeT17MergeAudits(tx *gorm.DB, plan *t17MergePlan, metrics *t17MergeMetrics) error {
	for index := range plan.moves {
		move := &plan.moves[index]
		for _, old := range move.oldActive {
			details := map[string]string{
				"old_role": old.Role, "new_role": "removed",
				"reason": "single_tenant_merge",
			}
			if err := t17Audit(tx, old.TenantID, types.AuditActionMemberRemoved,
				move.user.ID, details); err != nil {
				return err
			}
			metrics.auditsWritten++
		}
		if move.existing == nil {
			if err := t17Audit(tx, ProtectedTenantIDMain, types.AuditActionMemberAdded,
				move.user.ID, map[string]string{
					"role":   move.desired,
					"reason": "single_tenant_merge",
				}); err != nil {
				return err
			}
			metrics.auditsWritten++
			continue
		}
		if move.upgrade {
			if err := t17Audit(tx, ProtectedTenantIDMain, types.AuditActionMemberRoleChanged,
				move.user.ID, map[string]string{
					"old_role": move.existing.Role,
					"new_role": move.desired, "reason": "single_tenant_merge",
				}); err != nil {
				return err
			}
			metrics.auditsWritten++
		}
	}
	return nil
}
