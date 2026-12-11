package singletenant

import (
	"encoding/json"
	"fmt"

	"gorm.io/gorm"
)

// checkT17Migration 校验账号并入与 owner 交接结果。
// 只有对应步骤 completed 后才严格判定；尚未执行时只 WARN，避免 T14/T15/T16
// 的 verify 场景误报。
func checkT17Migration(env *Env, report *preflightReport) error {
	transferMeta, transferDone := t17StepMetadata(env, "transfer-owner")
	mergeMeta, mergeDone := t17StepMetadata(env, "merge-users")
	if !transferDone {
		report.add("T17 owner 交接", checkWarn, "transfer-owner 未完成，跳过 owner 校验")
	} else if err := checkT17Owner(env, report, transferMeta); err != nil {
		return err
	}
	if !mergeDone {
		report.add("T17 账号并入", checkWarn, "merge-users 未完成，跳过账号校验")
		return nil
	}
	return checkT17Accounts(env, report, mergeMeta)
}

func t17StepMetadata(env *Env, name string) (map[string]int64, bool) {
	if !env.StepsTableExists() {
		return nil, false
	}
	rec, err := env.loadStep(name)
	if err != nil || rec == nil || rec.Status != StepStatusCompleted {
		return nil, false
	}
	meta := map[string]int64{}
	if rec.Metadata != "" {
		if err := json.Unmarshal([]byte(rec.Metadata), &meta); err != nil {
			return nil, false
		}
	}
	return meta, true
}

func checkT17Owner(env *Env, report *preflightReport, meta map[string]int64) error {
	exists, err := tableExists(env, "tenant_members")
	if err != nil {
		return err
	}
	if !exists {
		report.add("T17 owner 交接", checkFail, "tenant_members 表不存在；preflight 要求 schema 已到预期版本")
		return nil
	}
	allOwners, err := countT17Rows(env.DB,
		"SELECT COUNT(*) FROM tenant_members WHERE tenant_id = ? AND role = ? AND deleted_at IS NULL",
		ProtectedTenantIDMain, t17RoleOwner)
	if err != nil {
		return err
	}
	activeOwners, err := countT17Rows(env.DB,
		"SELECT COUNT(*) FROM tenant_members WHERE tenant_id = ? AND role = ? "+
			"AND status = 'active' AND deleted_at IS NULL",
		ProtectedTenantIDMain, t17RoleOwner)
	if err != nil {
		return err
	}
	status := checkPass
	detail := fmt.Sprintf("active owner=%d，未软删 owner=%d", activeOwners, allOwners)
	if activeOwners != 1 || allOwners != 1 {
		status = checkFail
	}
	report.count("t17_active_owners", activeOwners)
	report.add("T17 owner 唯一", status, detail)
	if err := checkT17LhgIdentity(env, report); err != nil {
		return err
	}
	if meta["demoted_owner"] > 0 {
		admins, err := countT17Rows(env.DB,
			"SELECT COUNT(*) FROM tenant_members WHERE tenant_id = ? AND role = ? "+
				"AND status = 'active' AND deleted_at IS NULL",
			ProtectedTenantIDMain, t17RoleAdmin)
		if err != nil {
			return err
		}
		status = checkPass
		detail = fmt.Sprintf("active admin=%d（含原 owner 降级）", admins)
		if admins == 0 {
			status = checkFail
		}
		report.add("T17 原 owner 降 admin", status, detail)
	}
	if meta["owner_transferred"] > 0 {
		if err := checkT17TransferAudit(env, report); err != nil {
			return err
		}
	}
	return nil
}

func checkT17LhgIdentity(env *Env, report *preflightReport) error {
	if env.LhgUser == "" {
		report.add("T17 owner 身份", checkFail,
			"transfer-owner 已完成但未传 --lhg-user，无法核对 owner 身份")
		return nil
	}
	lhgID, err := resolveUserReference(env.DB, env.LhgUser)
	if err != nil {
		report.add("T17 owner 身份", checkFail, "无法解析 --lhg-user："+err.Error())
		return nil
	}
	var owners []string
	err = env.DB.Table("tenant_members").
		Where("tenant_id = ? AND role = ? AND status = 'active' AND deleted_at IS NULL",
			ProtectedTenantIDMain, t17RoleOwner).
		Pluck("user_id", &owners).Error
	if err != nil {
		return fmt.Errorf("读取 10024 active owner 失败：%w", err)
	}
	status := checkPass
	detail := "active owner 为 lhg（" + maskUserIdentifier(lhgID) + "）"
	if len(owners) != 1 || owners[0] != lhgID {
		status = checkFail
		detail = "active owner 不是 --lhg-user 指定账号"
	}
	report.add("T17 owner 身份", status, detail)
	return nil
}

func checkT17TransferAudit(env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "audit_logs")
	if err != nil {
		return err
	}
	if !exists {
		report.add("T17 owner 审计", checkFail, "audit_logs 表不存在；preflight 要求 schema 已到预期版本")
		return nil
	}
	n, err := countT17Rows(env.DB,
		"SELECT COUNT(*) FROM audit_logs WHERE tenant_id = ? AND action = ?",
		ProtectedTenantIDMain, "rbac.owner_transferred")
	if err != nil {
		return err
	}
	status := checkPass
	detail := fmt.Sprintf("rbac.owner_transferred=%d", n)
	if n == 0 {
		status = checkFail
	}
	report.add("T17 owner 审计", status, detail)
	return nil
}

func checkT17Accounts(env *Env, report *preflightReport, meta map[string]int64) error {
	for _, table := range []string{"users", "tenant_members", "audit_logs"} {
		exists, err := tableExists(env, table)
		if err != nil {
			return err
		}
		if !exists {
			report.add("T17 账号并入", checkFail,
				table+" 表不存在；preflight 要求 schema 已到预期版本")
			return nil
		}
	}
	if err := checkT17OldActiveResidual(env, report); err != nil {
		return err
	}
	if err := checkT17SingleSpace(env, report); err != nil {
		return err
	}
	if err := checkT17DuplicateRows(env, report); err != nil {
		return err
	}
	if err := checkT17SystemAdminRoles(env, report); err != nil {
		return err
	}
	if err := checkT17HomePointers(env, report); err != nil {
		return err
	}
	if err := checkT17From10022(env, report); err != nil {
		return err
	}
	return checkT17MergeAudit(env, report, meta)
}

// t17OldActiveQuery 统计「应已并走、却仍保留 active 旧成员关系」的账号：
// 只排除「10024 没有任何 active 行、但有软删/非 active 行」的跳过账号；
// 10024 同时有 active 和软删行的账号 merge 不会跳过，必须计入（M-2）。
const t17OldActiveQuery = `SELECT COUNT(*) FROM tenant_members tm
    JOIN users u ON u.id = tm.user_id
    WHERE tm.status = 'active' AND tm.deleted_at IS NULL
      AND tm.tenant_id NOT IN ?
      AND u.deleted_at IS NULL AND u.is_active = ?
      AND NOT (
          NOT EXISTS (
              SELECT 1 FROM tenant_members a
              WHERE a.user_id = tm.user_id AND a.tenant_id = ?
                AND a.status = 'active' AND a.deleted_at IS NULL)
          AND EXISTS (
              SELECT 1 FROM tenant_members s
              WHERE s.user_id = tm.user_id AND s.tenant_id = ?
                AND (s.deleted_at IS NOT NULL OR s.status <> 'active')))`

func checkT17OldActiveResidual(env *Env, report *preflightReport) error {
	n, err := countT17Rows(env.DB, t17OldActiveQuery,
		ProtectedTenantIDs, true, ProtectedTenantIDMain, ProtectedTenantIDMain)
	if err != nil {
		return err
	}
	status := checkPass
	detail := "active 外部账号均已收敛到 10024"
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个 active 账号仍只/还留在待删空间", n)
	}
	report.count("t17_old_active_residual", n)
	report.add("T17 旧空间 active 成员", status, detail)
	return nil
}

const t17MultiSpaceQuery = `SELECT COUNT(*) FROM (
    SELECT tm.user_id FROM tenant_members tm
    JOIN users u ON u.id = tm.user_id
    WHERE tm.status = 'active' AND tm.deleted_at IS NULL
      AND u.deleted_at IS NULL AND u.is_active = ?
      AND NOT (COALESCE(u.is_system_admin, FALSE) OR COALESCE(u.can_access_all_tenants, FALSE))
      AND NOT (
          NOT EXISTS (
              SELECT 1 FROM tenant_members a
              WHERE a.user_id = tm.user_id AND a.tenant_id = ?
                AND a.status = 'active' AND a.deleted_at IS NULL)
          AND EXISTS (
              SELECT 1 FROM tenant_members s
              WHERE s.user_id = tm.user_id AND s.tenant_id = ?
                AND (s.deleted_at IS NOT NULL OR s.status <> 'active')))
    GROUP BY tm.user_id HAVING COUNT(*) > 1) t17_multi`

func checkT17SingleSpace(env *Env, report *preflightReport) error {
	n, err := countT17Rows(env.DB, t17MultiSpaceQuery,
		true, ProtectedTenantIDMain, ProtectedTenantIDMain)
	if err != nil {
		return err
	}
	status := checkPass
	detail := "每个非平台用户只有 1 个 active 成员关系"
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个非平台用户仍持有多个 active 成员关系", n)
	}
	report.count("t17_multi_space_users", n)
	report.add("T17 一人一空间", status, detail)
	return nil
}

func checkT17DuplicateRows(env *Env, report *preflightReport) error {
	n, err := countT17Rows(env.DB, `SELECT COUNT(*) FROM (
        SELECT user_id FROM tenant_members
        WHERE tenant_id = ? AND deleted_at IS NULL
        GROUP BY user_id HAVING COUNT(*) > 1) t17_dup`, ProtectedTenantIDMain)
	if err != nil {
		return err
	}
	status := checkPass
	detail := "10024 无重复成员行"
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个用户在 10024 有重复成员行", n)
	}
	report.add("T17 10024 成员唯一", status, detail)
	return nil
}

func checkT17SystemAdminRoles(env *Env, report *preflightReport) error {
	n, err := countT17Rows(env.DB, `SELECT COUNT(*) FROM tenant_members tm
        JOIN users u ON u.id = tm.user_id
        WHERE tm.tenant_id = ? AND tm.status = 'active' AND tm.deleted_at IS NULL
          AND u.is_system_admin = ? AND tm.role NOT IN (?, ?)`,
		ProtectedTenantIDMain, true, t17RoleOwner, t17RoleAdmin)
	if err != nil {
		return err
	}
	status := checkPass
	detail := "系统管理员均为 admin 或 owner"
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个系统管理员被降为 viewer/contributor", n)
	}
	report.add("T17 系统管理员角色", status, detail)
	return nil
}

func checkT17HomePointers(env *Env, report *preflightReport) error {
	n, err := countT17Rows(env.DB, `SELECT COUNT(*) FROM users u
        WHERE (u.tenant_id IS NULL OR u.tenant_id NOT IN ?)
          AND EXISTS (SELECT 1 FROM tenant_members tm
              WHERE tm.user_id = u.id AND tm.tenant_id = ?
                AND tm.status = 'active' AND tm.deleted_at IS NULL)`,
		ProtectedTenantIDs, ProtectedTenantIDMain)
	if err != nil {
		return err
	}
	status := checkPass
	detail := "10024 active 成员的 home 均指向 10000/10024"
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个 10024 active 成员的 users.tenant_id 未同步", n)
	}
	report.count("t17_home_unsynced", n)
	report.add("T17 users.tenant_id", status, detail)
	return checkT17LastActive(env, report)
}

func checkT17LastActive(env *Env, report *preflightReport) error {
	var rows []t17UserRow
	err := env.DB.Table("users").Distinct("users.id, users.preferences").
		Joins("JOIN tenant_members tm ON tm.user_id = users.id").
		Where("tm.tenant_id = ? AND tm.status = 'active' AND tm.deleted_at IS NULL",
			ProtectedTenantIDMain).Scan(&rows).Error
	if err != nil {
		return fmt.Errorf("读取 10024 成员偏好失败：%w", err)
	}
	var unsynced, invalid int64
	for index := range rows {
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(rows[index].Preferences), &fields); err != nil {
			invalid++
			continue
		}
		last := lastActiveTenantID(fields)
		if last != nil && !IsProtectedTenant(*last) {
			unsynced++
		}
	}
	status := checkPass
	detail := "last_active_tenant_id 均指向 10000/10024"
	if unsynced > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个账号 last_active_tenant_id 仍指向待删空间", unsynced)
	}
	report.count("t17_last_active_unsynced", unsynced)
	report.add("T17 last_active_tenant_id", status, detail)
	if invalid > 0 {
		report.add("T17 偏好格式", checkWarn,
			fmt.Sprintf("%d 个账号 preferences 不是合法 JSON，未计入 last_active 检查", invalid))
	}
	return nil
}

func checkT17From10022(env *Env, report *preflightReport) error {
	n, err := countT17Rows(env.DB, `SELECT COUNT(*) FROM (
        SELECT DISTINCT tm.user_id FROM tenant_members tm
        WHERE tm.tenant_id = ? AND tm.status = 'active'
          AND NOT (
              NOT EXISTS (
                  SELECT 1 FROM tenant_members a
                  WHERE a.user_id = tm.user_id AND a.tenant_id = ?
                    AND a.status = 'active' AND a.deleted_at IS NULL)
              AND EXISTS (
                  SELECT 1 FROM tenant_members s
                  WHERE s.user_id = tm.user_id AND s.tenant_id = ?
                    AND (s.deleted_at IS NOT NULL OR s.status <> 'active')))) origin
        WHERE NOT EXISTS (
            SELECT 1 FROM tenant_members m
            WHERE m.user_id = origin.user_id AND m.tenant_id = ?
              AND m.status = 'active' AND m.deleted_at IS NULL
              AND m.role IN (?, ?))`,
		env.SourceSpaceTenantID, ProtectedTenantIDMain, ProtectedTenantIDMain,
		ProtectedTenantIDMain, t17RoleOwner, t17RoleAdmin)
	if err != nil {
		return err
	}
	status := checkPass
	detail := "10022 来的成员在 10024 均为 admin 或 owner"
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个 10022 来的成员不是 10024 admin/owner", n)
	}
	report.count("t17_from_10022_not_admin", n)
	report.add("T17 10022 成员角色", status, detail)
	return nil
}

func checkT17MergeAudit(env *Env, report *preflightReport, meta map[string]int64) error {
	if meta["audits_written"] == 0 && meta["joined_new"] == 0 &&
		meta["upgraded"] == 0 && meta["removed_memberships"] == 0 {
		return nil
	}
	exists, err := tableExists(env, "audit_logs")
	if err != nil {
		return err
	}
	if !exists {
		report.add("T17 账号审计", checkFail, "audit_logs 表不存在；preflight 要求 schema 已到预期版本")
		return nil
	}
	n, err := countT17Rows(env.DB, `SELECT COUNT(*) FROM audit_logs
        WHERE actor_user_id = 'system'
          AND action IN (?, ?, ?)`,
		"rbac.member_added", "rbac.member_removed", "rbac.member_role_changed")
	if err != nil {
		return err
	}
	status := checkPass
	detail := fmt.Sprintf("system 账号审计行=%d", n)
	if n == 0 {
		status = checkFail
	}
	report.add("T17 账号审计", status, detail)
	return nil
}

func countT17Rows(db *gorm.DB, query string, args ...any) (int64, error) {
	var n int64
	if err := db.Raw(query, args...).Scan(&n).Error; err != nil {
		return 0, fmt.Errorf("T17 统计失败：%w", err)
	}
	return n, nil
}
