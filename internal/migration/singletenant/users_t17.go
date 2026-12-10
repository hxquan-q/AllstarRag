package singletenant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// T17 角色常量与层级；与 types.TenantRole 的取值保持一致。
const (
	t17RoleOwner       = "owner"
	t17RoleAdmin       = "admin"
	t17RoleContributor = "contributor"
	t17RoleViewer      = "viewer"
)

func t17RoleLevel(role string) int {
	switch role {
	case t17RoleOwner:
		return 40
	case t17RoleAdmin:
		return 30
	case t17RoleContributor:
		return 20
	case t17RoleViewer:
		return 10
	default:
		return 0
	}
}

// t17UserRow 是 users 表在迁移中需要的最小投影。
type t17UserRow struct {
	ID            string `gorm:"column:id"`
	TenantID      *int64 `gorm:"column:tenant_id"`
	IsActive      bool   `gorm:"column:is_active"`
	IsSystemAdmin bool   `gorm:"column:is_system_admin"`
	CanAccessAll  bool   `gorm:"column:can_access_all_tenants"`
	DeletedAt     *time.Time
	Preferences   string `gorm:"column:preferences"`
}

// t17Membership 是 tenant_members 的一行；DeletedAt 非空表示软删。
type t17Membership struct {
	UserID    string     `gorm:"column:user_id"`
	TenantID  uint64     `gorm:"column:tenant_id"`
	Role      string     `gorm:"column:role"`
	Status    string     `gorm:"column:status"`
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

func (m *t17Membership) deleted() bool { return m != nil && m.DeletedAt != nil }

// t17MergeMove 是一个候选账号的并入计划。
type t17MergeMove struct {
	user       *t17UserRow
	oldActive  []t17Membership
	existing   *t17Membership // 10024 未软删成员行（active/suspended/invited）
	restorable *t17Membership // 10024 已软删成员行，需要恢复而不是插入
	desired    string
	upgrade    bool
	from10022  bool
}

// t17Skip 记录不并入的账号与原因。
type t17Skip struct {
	userID string
	reason string
}

// t17MergePlan 汇总 merge-users 的计划与 dry-run 输出。
type t17MergePlan struct {
	moves              []t17MergeMove
	skipped            []t17Skip
	alreadyIDs         []string
	systemAdminIDs     []string
	externalIDs        []string
	from10022IDs       []string
	upgradeIDs         []string
	joinedNew          int64
	upgraded           int64
	removedMemberships int64
	externalViewers    int64
	notes              []string
}

func (p *t17MergePlan) counts() map[string]int64 {
	counts := map[string]int64{
		"source_candidates":   int64(len(p.moves) + len(p.skipped)),
		"joined_new":          p.joinedNew,
		"already_members":     int64(len(p.alreadyIDs)),
		"upgraded":            p.upgraded,
		"removed_memberships": p.removedMemberships,
		"from_10022":          int64(len(p.from10022IDs)),
		"system_admins":       int64(len(p.systemAdminIDs)),
		"external_viewers":    p.externalViewers,
		"skipped_total":       int64(len(p.skipped)),
	}
	for _, skip := range p.skipped {
		counts["skipped_"+skip.reason]++
	}
	return counts
}

// RunMergeUsers 把非 10000/10024 空间的 active 成员并入 10024：
// 外部账号 viewer，10022 成员与系统管理员 admin；已是 10024 成员的不降级。
// 先移除旧空间 active 成员，再在同一事务内写入 10024 行。
func RunMergeUsers(_ context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("merge-users 需要数据库连接")
	}
	ready, missing, err := t17MergeSchemaReady(env)
	if err != nil {
		return StepResult{}, err
	}
	if !ready {
		detail := "缺少 " + strings.Join(missing, ",")
		if env.DryRun {
			env.Logf("[skip] merge-users：%s；dry-run 只记录", detail)
			return StepResult{
				Counts: map[string]int64{"schema_missing": int64(len(missing))},
				Notes:  []string{"merge-users 跳过：" + detail},
			}, nil
		}
		return StepResult{}, fmt.Errorf("merge-users 无法执行：%s", detail)
	}
	plan, err := buildT17MergePlan(env)
	if err != nil {
		return StepResult{}, err
	}
	printT17MergePlan(env, plan)
	if env.DryRun {
		return StepResult{Counts: plan.counts(), Notes: plan.notes}, nil
	}
	extra, err := applyT17Merge(env, plan)
	if err != nil {
		return StepResult{}, err
	}
	counts := plan.counts()
	for key, value := range extra {
		counts[key] = value
	}
	return StepResult{Counts: counts, Notes: plan.notes}, nil
}

// t17MergeSchemaReady 校验 merge-users 依赖的表与列；dry-run 允许跳过。
func t17MergeSchemaReady(env *Env) (bool, []string, error) {
	var missing []string
	for _, table := range []string{"users", "tenant_members"} {
		exists, err := tableExists(env, table)
		if err != nil {
			return false, nil, err
		}
		if !exists {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		return false, missing, nil
	}
	userColumns := []string{
		"id", "tenant_id", "is_active", "is_system_admin",
		"can_access_all_tenants", "deleted_at", "preferences",
	}
	memberColumns := []string{"user_id", "tenant_id", "role", "status", "deleted_at"}
	for _, column := range userColumns {
		ok, err := tableHasColumn(env, "users", column)
		if err != nil {
			return false, nil, err
		}
		if !ok {
			missing = append(missing, "users."+column)
		}
	}
	for _, column := range memberColumns {
		ok, err := tableHasColumn(env, "tenant_members", column)
		if err != nil {
			return false, nil, err
		}
		if !ok {
			missing = append(missing, "tenant_members."+column)
		}
	}
	return len(missing) == 0, missing, nil
}

func buildT17MergePlan(env *Env) (*t17MergePlan, error) {
	ids, err := t17CandidateUserIDs(env)
	if err != nil {
		return nil, err
	}
	plan := &t17MergePlan{}
	if len(ids) == 0 {
		plan.notes = append(plan.notes, "没有需要并入的 active 外部账号")
		return plan, nil
	}
	users, err := loadT17Users(env, ids)
	if err != nil {
		return nil, err
	}
	members, err := loadT17Memberships(env, ids)
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	for _, userID := range ids {
		user, ok := users[userID]
		if !ok {
			plan.skipped = append(plan.skipped, t17Skip{userID: userID, reason: "missing_user"})
			continue
		}
		rows := members[userID]
		oldActive := activeRowsOutsideProtected(rows)
		if len(oldActive) == 0 {
			continue
		}
		classifyT17User(plan, user, rows, oldActive)
	}
	sortT17Plan(plan)
	return plan, nil
}

func t17CandidateUserIDs(env *Env) ([]string, error) {
	var ids []string
	err := env.DB.Table("tenant_members").Distinct("user_id").
		Where("status = ? AND deleted_at IS NULL AND tenant_id NOT IN ?",
			"active", ProtectedTenantIDs).
		Pluck("user_id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("读取待并入账号失败：%w", err)
	}
	return ids, nil
}

func loadT17Users(env *Env, ids []string) (map[string]*t17UserRow, error) {
	var rows []t17UserRow
	err := env.DB.Table("users").
		Select("id, tenant_id, is_active, is_system_admin, can_access_all_tenants, "+
			"deleted_at, preferences").
		Where("id IN ?", ids).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取用户失败：%w", err)
	}
	out := make(map[string]*t17UserRow, len(rows))
	for index := range rows {
		out[rows[index].ID] = &rows[index]
	}
	return out, nil
}

func loadT17Memberships(env *Env, ids []string) (map[string][]t17Membership, error) {
	var rows []t17Membership
	err := env.DB.Table("tenant_members").
		Select("user_id, tenant_id, role, status, deleted_at").
		Where("user_id IN ?", ids).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取成员关系失败：%w", err)
	}
	out := make(map[string][]t17Membership, len(ids))
	for _, row := range rows {
		out[row.UserID] = append(out[row.UserID], row)
	}
	return out, nil
}

func activeRowsOutsideProtected(rows []t17Membership) []t17Membership {
	var out []t17Membership
	for _, row := range rows {
		if row.Status != "active" || row.deleted() || IsProtectedTenant(row.TenantID) {
			continue
		}
		out = append(out, row)
	}
	return out
}

func classifyT17User(plan *t17MergePlan, user *t17UserRow, rows []t17Membership, oldActive []t17Membership) {
	if user.DeletedAt != nil {
		plan.skipped = append(plan.skipped, t17Skip{user.ID, "soft_deleted"})
		return
	}
	if !user.IsActive {
		plan.skipped = append(plan.skipped, t17Skip{user.ID, "user_inactive"})
		return
	}
	if skipReason := nonActive10024Reason(rows); skipReason != "" {
		plan.skipped = append(plan.skipped, t17Skip{user.ID, skipReason})
		return
	}
	from10022 := t17ContainsTenant(oldActive, envSourceSpaceTenantID())
	desired := t17RoleViewer
	if from10022 || user.IsSystemAdmin {
		desired = t17RoleAdmin
	}
	move := t17MergeMove{user: user, oldActive: oldActive, desired: desired, from10022: from10022}
	plan.removedMemberships += int64(len(oldActive))
	if from10022 {
		plan.from10022IDs = append(plan.from10022IDs, user.ID)
	}
	if user.IsSystemAdmin {
		plan.systemAdminIDs = append(plan.systemAdminIDs, user.ID)
	}
	if existing := nonDeletedRowForTenant(rows, ProtectedTenantIDMain); existing != nil {
		move.existing = existing
		move.upgrade = t17RoleLevel(existing.Role) < t17RoleLevel(desired)
		plan.alreadyIDs = append(plan.alreadyIDs, user.ID)
		if move.upgrade {
			plan.upgraded++
			plan.upgradeIDs = append(plan.upgradeIDs, user.ID)
		}
	} else {
		move.restorable = deletedRowForTenant(rows, ProtectedTenantIDMain)
		plan.joinedNew++
		if desired == t17RoleViewer {
			plan.externalViewers++
			plan.externalIDs = append(plan.externalIDs, user.ID)
		}
	}
	plan.moves = append(plan.moves, move)
}

func envSourceSpaceTenantID() uint64 { return DefaultSourceSpaceTenantID }

func t17ContainsTenant(rows []t17Membership, tenantID uint64) bool {
	for _, row := range rows {
		if row.TenantID == tenantID {
			return true
		}
	}
	return false
}

func nonDeletedRowForTenant(rows []t17Membership, tenantID uint64) *t17Membership {
	for index := range rows {
		if rows[index].TenantID == tenantID && !rows[index].deleted() {
			return &rows[index]
		}
	}
	return nil
}

func deletedRowForTenant(rows []t17Membership, tenantID uint64) *t17Membership {
	for index := range rows {
		if rows[index].TenantID == tenantID && rows[index].deleted() {
			return &rows[index]
		}
	}
	return nil
}

func nonActive10024Reason(rows []t17Membership) string {
	row := nonDeletedRowForTenant(rows, ProtectedTenantIDMain)
	if row == nil || row.Status == "active" {
		return ""
	}
	return "10024_" + row.Status
}

func sortT17Plan(plan *t17MergePlan) {
	sort.SliceStable(plan.moves, func(i, j int) bool {
		return plan.moves[i].user.ID < plan.moves[j].user.ID
	})
	sort.SliceStable(plan.skipped, func(i, j int) bool {
		return plan.skipped[i].userID < plan.skipped[j].userID
	})
	sort.Strings(plan.externalIDs)
	sort.Strings(plan.upgradeIDs)
}

func printT17MergePlan(env *Env, plan *t17MergePlan) {
	counts := plan.counts()
	for _, key := range []string{
		"source_candidates", "external_viewers", "from_10022",
		"system_admins", "already_members", "joined_new", "upgraded", "removed_memberships",
	} {
		env.Logf("[plan] %s=%d", key, counts[key])
	}
	for _, id := range plan.externalIDs {
		env.Logf("[plan] 外部账号 %s → viewer", maskUserIdentifier(id))
	}
	for _, id := range plan.from10022IDs {
		env.Logf("[plan] 10022 成员 %s → admin", maskUserIdentifier(id))
	}
	for _, id := range plan.systemAdminIDs {
		env.Logf("[plan] 系统管理员 %s → admin（不降级已有更高角色）", maskUserIdentifier(id))
	}
	for _, id := range plan.upgradeIDs {
		env.Logf("[plan] 已是 10024 成员 %s：viewer/contributor → admin", maskUserIdentifier(id))
	}
	for _, skip := range plan.skipped {
		env.Logf("[skip] %s：%s（不复活、不强制加入）", maskUserIdentifier(skip.userID), skip.reason)
	}
}

// RunTransferOwner 把 10024 的 owner 交接给 --lhg-user 指定的账号；
// 原 owner 在同一事务内先降 admin，再提升/加入 lhg，避免撞 owner 唯一索引。
func RunTransferOwner(_ context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("transfer-owner 需要数据库连接")
	}
	ref := strings.TrimSpace(env.LhgUser)
	if ref == "" {
		if env.DryRun {
			env.Logf("[skip] transfer-owner：未传 --lhg-user，dry-run 跳过交接计划")
			return StepResult{Notes: []string{"dry-run 未传 --lhg-user，跳过交接"}}, nil
		}
		return StepResult{}, fmt.Errorf("transfer-owner --apply 必须带 --lhg-user（用户 ID 或邮箱）")
	}
	lhgID, err := resolveUserReference(env.DB, ref)
	if err != nil {
		return StepResult{}, err
	}
	env.Logf("[plan] lhg 账号：%s", maskUserIdentifier(lhgID))
	if env.DryRun {
		return planT17Transfer(env, lhgID)
	}
	extra, err := applyT17Transfer(env, lhgID)
	if err != nil {
		return StepResult{}, err
	}
	return StepResult{Counts: extra, Notes: []string{"owner 已交接给 lhg"}}, nil
}

// resolveUserReference 解析 --lhg-user：UUID 按 users.id，否则按 email
// 大小写不敏感精确匹配；0 个或多于 1 个都失败。
func resolveUserReference(db *gorm.DB, ref string) (string, error) {
	query := db.Table("users").Where("deleted_at IS NULL AND is_active = ?", true)
	if _, err := uuid.Parse(ref); err == nil {
		query = query.Where("id = ?", ref)
	} else {
		query = query.Where("LOWER(email) = LOWER(?)", ref)
	}
	var ids []string
	if err := query.Pluck("id", &ids).Error; err != nil {
		return "", fmt.Errorf("解析 --lhg-user 失败：%w", err)
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("--lhg-user 未匹配到启用用户；请确认用户 ID 或邮箱")
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("--lhg-user 匹配到 %d 个用户；请改用用户 ID", len(ids))
	}
}

// maskUserIdentifier 只输出脱敏标识：邮箱保留首字符与域名，ID 只留前 8 位。
func maskUserIdentifier(value string) string {
	value = strings.TrimSpace(value)
	if at := strings.Index(value, "@"); at > 0 {
		return string([]rune(value)[0]) + "***@" + value[at+1:]
	}
	if len(value) > 8 {
		return value[:8] + "…"
	}
	if value == "" {
		return ""
	}
	return value[:1] + "***"
}

// t17Audit 写一条迁移审计；actor 固定为 system。
func t17Audit(tx *gorm.DB, tenantID uint64, action types.AuditAction,
	targetUserID string, details map[string]string,
) error {
	payload := types.JSON(nil)
	if len(details) > 0 {
		raw, err := json.Marshal(details)
		if err != nil {
			return err
		}
		payload = types.JSON(raw)
	}
	entry := &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  "system",
		ActorRole:    "system_admin",
		Action:       action,
		TargetType:   "tenant_member",
		TargetUserID: targetUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      payload,
		CreatedAt:    utcNow(),
	}
	if err := tx.Table("audit_logs").Create(entry).Error; err != nil {
		return fmt.Errorf("写审计 %s 失败：%w", action, err)
	}
	return nil
}
