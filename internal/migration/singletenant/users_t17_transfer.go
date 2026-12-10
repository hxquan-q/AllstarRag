package singletenant

import (
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// t17OwnerState 是 10024 owner 交接前的成员状态。
type t17OwnerState struct {
	owners        []t17Membership // role=owner 且未软删（含非 active）
	lhgRow        *t17Membership  // lhg 在 10024 的未软删行（任意角色）
	lhgRestorable []t17Membership // lhg 的已软删 10024 行
}

func loadT17OwnerState(tx *gorm.DB, lhgID string) (*t17OwnerState, error) {
	var rows []t17Membership
	err := tx.Table("tenant_members").
		Select("id, user_id, tenant_id, role, status, deleted_at").
		Where("tenant_id = ? AND deleted_at IS NULL AND (role = ? OR user_id = ?)",
			ProtectedTenantIDMain, t17RoleOwner, lhgID).
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 10024 owner 状态失败：%w", err)
	}
	state := &t17OwnerState{}
	for index := range rows {
		row := rows[index]
		if row.UserID == lhgID {
			state.lhgRow = &rows[index]
		}
		if row.Role == t17RoleOwner {
			state.owners = append(state.owners, row)
		}
	}
	if err := tx.Table("tenant_members").
		Select("id, user_id, tenant_id, role, status, deleted_at").
		Where("tenant_id = ? AND user_id = ? AND deleted_at IS NOT NULL",
			ProtectedTenantIDMain, lhgID).Scan(&state.lhgRestorable).Error; err != nil {
		return nil, fmt.Errorf("读取 lhg 已软删成员行失败：%w", err)
	}
	return state, nil
}

func (s *t17OwnerState) activeOwners() []t17Membership {
	var out []t17Membership
	for _, owner := range s.owners {
		if owner.Status == "active" {
			out = append(out, owner)
		}
	}
	return out
}

func (s *t17OwnerState) demotedCount(lhgID string) int64 {
	var n int64
	for _, owner := range s.owners {
		if owner.UserID != lhgID {
			n++
		}
	}
	return n
}

func (s *t17OwnerState) alreadyLhg(lhgID string) bool {
	active := s.activeOwners()
	return len(active) == 1 && active[0].UserID == lhgID &&
		s.lhgRow != nil && s.lhgRow.Role == t17RoleOwner && len(s.owners) == 1
}

func planT17Transfer(env *Env, lhgID string) (StepResult, error) {
	state, err := loadT17OwnerState(env.DB, lhgID)
	if err != nil {
		return StepResult{}, err
	}
	if err := validateT17OwnerState(state, lhgID); err != nil {
		return StepResult{}, err
	}
	oldRows, err := loadT17ActiveOutsideProtected(env.DB, lhgID)
	if err != nil {
		return StepResult{}, err
	}
	demoted := state.demotedCount(lhgID)
	active := state.activeOwners()
	if len(active) == 0 {
		env.Logf("[plan] 10024 当前无 active owner；lhg 将成为唯一 owner")
	} else if active[0].UserID == lhgID {
		env.Logf("[plan] 10024 当前 active owner 已是 lhg；不重复写入")
	} else {
		env.Logf("[plan] 10024 当前 active owner %s → admin（先降级）",
			maskUserIdentifier(active[0].UserID))
	}
	if demoted > 0 {
		env.Logf("[plan] 将降级 %d 个非 lhg 的 owner 行为 admin", demoted)
	}
	switch {
	case state.lhgRow != nil:
		env.Logf("[plan] lhg 当前角色 %s/%s；将提升为 owner",
			state.lhgRow.Role, state.lhgRow.Status)
	case len(state.lhgRestorable) == 1:
		env.Logf("[plan] lhg 有 1 条已软删的 10024 成员行；将按行 id 恢复为 owner")
	default:
		env.Logf("[plan] lhg 无 10024 成员行；将加入并提升为 owner")
	}
	env.Logf("[plan] 将移除 lhg 在其他空间的 active 成员行 %d 条", len(oldRows))
	counts := map[string]int64{
		"owner_transferred":   boolToInt64(!state.alreadyLhg(lhgID)),
		"demoted_owner":       demoted,
		"removed_memberships": int64(len(oldRows)),
	}
	return StepResult{Counts: counts, Notes: []string{"dry-run 只打印交接计划"}}, nil
}

func validateT17OwnerState(state *t17OwnerState, lhgID string) error {
	if len(state.owners) > 1 {
		return fmt.Errorf("10024 存在 %d 个未软删 owner 行，违反唯一 owner 约束；先人工修复",
			len(state.owners))
	}
	if state.lhgRow != nil && state.lhgRow.Status != "active" {
		return fmt.Errorf("lhg 在 10024 的成员状态为 %s（非 active）；"+
			"按移出/挂起不自动复活口径需人工处理", state.lhgRow.Status)
	}
	if state.lhgRow == nil && len(state.lhgRestorable) > 1 {
		return fmt.Errorf("lhg 在 10024 有 %d 条已软删成员行，无法确定恢复哪一条；先人工修复",
			len(state.lhgRestorable))
	}
	return nil
}

// t17TransferMetrics 累计 owner 交接的写入与审计计数。
type t17TransferMetrics struct {
	transferred   bool
	demoted       int64
	created       bool
	promoted      bool
	removedOld    int64
	homesSynced   int64
	lastActSynced int64
	tokensRevoked int64
	auditsWritten int64
	alreadyOwner  bool
}

func (m *t17TransferMetrics) counts() map[string]int64 {
	return map[string]int64{
		"owner_transferred":   boolToInt64(m.transferred),
		"demoted_owner":       m.demoted,
		"lhg_created":         boolToInt64(m.created),
		"lhg_promoted":        boolToInt64(m.promoted),
		"lhg_already_owner":   boolToInt64(m.alreadyOwner),
		"removed_memberships": m.removedOld,
		"homes_synced":        m.homesSynced,
		"last_active_synced":  m.lastActSynced,
		"tokens_revoked":      m.tokensRevoked,
		"audits_written":      m.auditsWritten,
	}
}

func boolToInt64(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func applyT17Transfer(env *Env, lhgID string) (map[string]int64, error) {
	metrics := &t17TransferMetrics{}
	var touched []string
	var oldRows []t17Membership
	err := env.DB.Transaction(func(tx *gorm.DB) error {
		now := utcNow()
		state, err := loadT17OwnerState(tx, lhgID)
		if err != nil {
			return err
		}
		if err := validateT17OwnerState(state, lhgID); err != nil {
			return err
		}
		oldRows, err = loadT17ActiveOutsideProtected(tx, lhgID)
		if err != nil {
			return err
		}
		removed, err := removeT17ActiveOutsideProtected(tx, lhgID, now)
		if err != nil {
			return err
		}
		if removed != int64(len(oldRows)) {
			return fmt.Errorf("移除 lhg 旧空间成员行影响 %d 行（预期 %d），已回滚",
				removed, len(oldRows))
		}
		metrics.removedOld = removed
		if err := demoteT17Owners(tx, state, lhgID, now, metrics, &touched); err != nil {
			return err
		}
		if err := promoteT17Lhg(tx, state, lhgID, now, metrics); err != nil {
			return err
		}
		if metrics.transferred || metrics.promoted || metrics.removedOld > 0 {
			touched = append(touched, lhgID)
		}
		homes, lastActive, err := syncT17HomePointers(tx, env, now)
		if err != nil {
			return err
		}
		metrics.homesSynced, metrics.lastActSynced = homes, lastActive
		revoked, err := revokeT17Tokens(tx, touched)
		if err != nil {
			return err
		}
		metrics.tokensRevoked = revoked
		return writeT17TransferAudits(tx, state, lhgID, oldRows, metrics)
	})
	if err != nil {
		return nil, err
	}
	return metrics.counts(), nil
}

func loadT17ActiveOutsideProtected(tx *gorm.DB, userID string) ([]t17Membership, error) {
	var rows []t17Membership
	err := tx.Table("tenant_members").
		Select("id, user_id, tenant_id, role, status, deleted_at").
		Where("user_id = ? AND status = ? AND deleted_at IS NULL AND tenant_id NOT IN ?",
			userID, "active", ProtectedTenantIDs).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取用户旧空间成员行失败：%w", err)
	}
	return rows, nil
}

func demoteT17Owners(tx *gorm.DB, state *t17OwnerState, lhgID string,
	now time.Time, metrics *t17TransferMetrics, touched *[]string,
) error {
	for _, owner := range state.owners {
		if owner.UserID == lhgID {
			continue
		}
		res := tx.Table("tenant_members").
			Where("id = ? AND tenant_id = ? AND role = ? AND deleted_at IS NULL",
				owner.ID, ProtectedTenantIDMain, t17RoleOwner).
			UpdateColumns(map[string]any{"role": t17RoleAdmin, "updated_at": now})
		if err := requireOne(res, "tenant_members.demote", maskUserIdentifier(owner.UserID)); err != nil {
			return err
		}
		metrics.demoted++
		*touched = append(*touched, owner.UserID)
	}
	if metrics.demoted > 0 {
		metrics.transferred = true
	}
	return nil
}

func promoteT17Lhg(tx *gorm.DB, state *t17OwnerState, lhgID string,
	now time.Time, metrics *t17TransferMetrics,
) error {
	if state.lhgRow != nil && state.lhgRow.Role == t17RoleOwner &&
		state.lhgRow.Status == "active" {
		metrics.alreadyOwner = true
		return nil
	}
	if state.lhgRow != nil {
		if state.lhgRow.Role != t17RoleOwner {
			metrics.promoted = true
			metrics.transferred = true
		}
		res := tx.Table("tenant_members").
			Where("id = ? AND tenant_id = ? AND user_id = ? AND deleted_at IS NULL",
				state.lhgRow.ID, ProtectedTenantIDMain, lhgID).
			UpdateColumns(map[string]any{
				"role": t17RoleOwner, "status": "active",
				"updated_at": now,
			})
		if err := requireOne(res, "tenant_members.promote", maskUserIdentifier(lhgID)); err != nil {
			return err
		}
		return nil
	}
	if len(state.lhgRestorable) == 1 {
		restore := state.lhgRestorable[0]
		res := tx.Table("tenant_members").
			Where("id = ? AND tenant_id = ? AND user_id = ? AND deleted_at IS NOT NULL",
				restore.ID, ProtectedTenantIDMain, lhgID).
			UpdateColumns(map[string]any{
				"deleted_at": nil, "role": t17RoleOwner,
				"status": "active", "updated_at": now,
			})
		if err := requireOne(res, "tenant_members.restore-owner", maskUserIdentifier(lhgID)); err != nil {
			return err
		}
		metrics.created = true
		metrics.transferred = true
		return nil
	}
	row := map[string]any{
		"user_id": lhgID, "tenant_id": ProtectedTenantIDMain,
		"role": t17RoleOwner, "status": "active", "invited_by": nil,
		"joined_at": now, "created_at": now, "updated_at": now, "deleted_at": nil,
	}
	if err := tx.Table("tenant_members").Create(row).Error; err != nil {
		return fmt.Errorf("加入 lhg 为 owner 失败：%w", err)
	}
	metrics.created = true
	metrics.transferred = true
	return nil
}

func writeT17TransferAudits(tx *gorm.DB, state *t17OwnerState, lhgID string,
	oldRows []t17Membership, metrics *t17TransferMetrics,
) error {
	from := "none"
	for _, owner := range state.owners {
		if owner.UserID != lhgID {
			from = maskUserIdentifier(owner.UserID)
			break
		}
	}
	for _, old := range oldRows {
		if err := t17Audit(tx, old.TenantID, types.AuditActionMemberRemoved,
			lhgID, map[string]string{
				"old_role": old.Role, "new_role": "removed",
				"reason": "single_tenant_transfer",
			}); err != nil {
			return err
		}
		metrics.auditsWritten++
	}
	if err := writeT17DemoteAudits(tx, state, lhgID, metrics); err != nil {
		return err
	}
	if err := writeT17LhgAudit(tx, state, lhgID, metrics); err != nil {
		return err
	}
	if !metrics.transferred {
		return nil
	}
	if err := t17Audit(tx, ProtectedTenantIDMain, types.AuditActionOwnerTransferred,
		lhgID, map[string]string{
			"from": from, "to": maskUserIdentifier(lhgID),
			"reason": "single_tenant_migration",
		}); err != nil {
		return err
	}
	metrics.auditsWritten++
	return nil
}

func writeT17DemoteAudits(tx *gorm.DB, state *t17OwnerState, lhgID string,
	metrics *t17TransferMetrics,
) error {
	if metrics.demoted == 0 {
		return nil
	}
	for _, owner := range state.owners {
		if owner.UserID == lhgID {
			continue
		}
		if err := t17Audit(tx, ProtectedTenantIDMain, types.AuditActionMemberRoleChanged,
			owner.UserID, map[string]string{
				"old_role": t17RoleOwner,
				"new_role": t17RoleAdmin, "reason": "single_tenant_transfer",
			}); err != nil {
			return err
		}
		metrics.auditsWritten++
	}
	return nil
}

func writeT17LhgAudit(tx *gorm.DB, state *t17OwnerState, lhgID string,
	metrics *t17TransferMetrics,
) error {
	if metrics.created {
		if err := t17Audit(tx, ProtectedTenantIDMain, types.AuditActionMemberAdded,
			lhgID, map[string]string{
				"role":   t17RoleOwner,
				"reason": "single_tenant_transfer",
			}); err != nil {
			return err
		}
		metrics.auditsWritten++
		return nil
	}
	if !metrics.promoted {
		return nil
	}
	oldRole := t17RoleAdmin
	if state.lhgRow != nil && state.lhgRow.Role != "" {
		oldRole = state.lhgRow.Role
	}
	if err := t17Audit(tx, ProtectedTenantIDMain, types.AuditActionMemberRoleChanged,
		lhgID, map[string]string{
			"old_role": oldRole, "new_role": t17RoleOwner,
			"reason": "single_tenant_transfer",
		}); err != nil {
		return err
	}
	metrics.auditsWritten++
	return nil
}
