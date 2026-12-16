package singletenant

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// T17 用例 1：lhg 解析（UUID/邮箱大小写）、0/多匹配、apply 门禁、dry-run 脱敏。
func TestT17LhgResolution(t *testing.T) {
	env := newT17Env(t)
	seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10022})
	seedT17User(t, env, t17UserSeed{ID: "dup-a", Email: "dup@example.com", Home: 10001})
	seedT17User(t, env, t17UserSeed{ID: "dup-b", Email: "DUP@example.com", Home: 10001})
	seedT17User(t, env, t17UserSeed{
		ID: "11111111-1111-1111-1111-111111111111", Email: "uuid@example.com", Home: 10001,
	})

	id, err := resolveUserReference(env.DB, "11111111-1111-1111-1111-111111111111")
	require.NoError(t, err)
	require.Equal(t, "11111111-1111-1111-1111-111111111111", id, "UUID 走 users.id 精确匹配")
	id, err = resolveUserReference(env.DB, "LHG@EXAMPLE.COM")
	require.NoError(t, err)
	require.Equal(t, "lhg-id", id)

	_, err = resolveUserReference(env.DB, "nobody@example.com")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "nobody@example.com", "错误不得回显输入邮箱")

	_, err = resolveUserReference(env.DB, "dup@example.com")
	require.Error(t, err)
	require.Contains(t, err.Error(), "匹配到 2 个用户")

	env.LhgUser = ""
	_, err = RunTransferOwner(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "必须带 --lhg-user")

	env.DryRun = true
	buf := &bytes.Buffer{}
	env.Out = buf
	result, err := RunTransferOwner(context.Background(), env)
	require.NoError(t, err)
	require.Contains(t, strings.Join(result.Notes, ""), "未传 --lhg-user")
	require.Contains(t, buf.String(), "[skip] transfer-owner")

	buf.Reset()
	env.LhgUser = "lhg@example.com"
	_, err = RunTransferOwner(context.Background(), env)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "l***")
	require.NotContains(t, buf.String(), "lhg@example.com", "dry-run 不得打印完整邮箱")
	require.NotContains(t, buf.String(), "lhg-id", "dry-run 不得打印完整用户 ID")
}

// T17 用例 2：owner 交接三分支（无 owner / 已是 lhg / 他人 owner）。
func TestT17TransferBranches(t *testing.T) {
	t.Run("no owner creates lhg as owner", func(t *testing.T) {
		env := newT17Env(t)
		seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10022})
		seedT17Member(t, env, "lhg-id", 10022, "viewer", "active", false)
		env.LhgUser = "lhg@example.com"

		result, err := RunTransferOwner(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 1, result.Counts["lhg_created"])
		require.EqualValues(t, 1, result.Counts["owner_transferred"])
		role, status, deleted := userRole(t, env, "lhg-id", 10024)
		require.Equal(t, "owner", role)
		require.Equal(t, "active", status)
		require.False(t, deleted)
		_, _, oldDeleted := userRole(t, env, "lhg-id", 10022)
		require.True(t, oldDeleted, "lhg 其他空间 active 行应被软删")
		require.EqualValues(t, 1, countT17Audit(t, env, "rbac.owner_transferred"))
	})

	t.Run("already owner is no-op", func(t *testing.T) {
		env := newT17Env(t)
		seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10024})
		seedT17Member(t, env, "lhg-id", 10024, "owner", "active", false)
		env.LhgUser = "lhg@example.com"

		result, err := RunTransferOwner(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 0, result.Counts["owner_transferred"])
		require.EqualValues(t, 1, result.Counts["lhg_already_owner"])
		var owners int64
		require.NoError(t, env.DB.Table("tenant_members").
			Where("tenant_id = ? AND role = 'owner' AND deleted_at IS NULL", 10024).Count(&owners).Error)
		require.EqualValues(t, 1, owners)
	})

	t.Run("other owner demoted before lhg promoted", func(t *testing.T) {
		env := newT17Env(t)
		seedT17User(t, env, t17UserSeed{ID: "u-old", Email: "old@example.com", Home: 10024})
		seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10024})
		seedT17Member(t, env, "u-old", 10024, "owner", "active", false)
		seedT17Member(t, env, "lhg-id", 10024, "admin", "active", false)
		env.LhgUser = "lhg@example.com"

		result, err := RunTransferOwner(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 1, result.Counts["demoted_owner"])
		role, status, _ := userRole(t, env, "u-old", 10024)
		require.Equal(t, "admin", role)
		require.Equal(t, "active", status, "原 owner 仍可登录")
		role, _, _ = userRole(t, env, "lhg-id", 10024)
		require.Equal(t, "owner", role)
		var owners int64
		require.NoError(t, env.DB.Table("tenant_members").
			Where("tenant_id = ? AND role = 'owner' AND deleted_at IS NULL", 10024).Count(&owners).Error)
		require.EqualValues(t, 1, owners, "owner 唯一索引不撞")
		require.GreaterOrEqual(t, countT17Audit(t, env, "rbac.member_role_changed"), int64(1))
	})
}

// T17 用例 3：lhg 异常（suspended/invited FAIL、单条软删行按 id 恢复）。
func TestT17TransferAbnormal(t *testing.T) {
	for _, status := range []string{"suspended", "invited"} {
		t.Run(status, func(t *testing.T) {
			env := newT17Env(t)
			seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10024})
			seedT17Member(t, env, "lhg-id", 10024, "admin", status, false)
			env.LhgUser = "lhg@example.com"
			_, err := RunTransferOwner(context.Background(), env)
			require.Error(t, err)
			require.Contains(t, err.Error(), "非 active")
			role, _, _ := userRole(t, env, "lhg-id", 10024)
			require.Equal(t, "admin", role, "不得自动激活或改角色")
		})
	}

	t.Run("single soft-deleted row restored by id", func(t *testing.T) {
		env := newT17Env(t)
		seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10001})
		rowID := seedT17Member(t, env, "lhg-id", 10024, "viewer", "active", true)
		env.LhgUser = "lhg@example.com"
		result, err := RunTransferOwner(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 1, result.Counts["lhg_created"])
		var restoredID int64
		require.NoError(t, env.DB.Raw(
			"SELECT id FROM tenant_members WHERE user_id = 'lhg-id' AND tenant_id = 10024").
			Scan(&restoredID).Error)
		require.Equal(t, rowID, restoredID, "按 tenant_members.id 恢复同一条行")
		role, status, deleted := userRole(t, env, "lhg-id", 10024)
		require.Equal(t, "owner", role)
		require.Equal(t, "active", status)
		require.False(t, deleted)
	})
}

// T17 用例 4/5/6/7：账号矩阵、跳过不复活、一人一空间、token/审计/home。
func TestT17MergeMatrix(t *testing.T) {
	env := newT17Env(t)
	seedT17User(t, env, t17UserSeed{ID: "p-owner", Email: "p0@example.com", Home: 10022})
	seedT17User(t, env, t17UserSeed{
		ID: "p1", Email: "p1@example.com", Home: 10022,
		Preferences: `{"last_active_tenant_id":10022}`,
	})
	for _, id := range []string{"p2", "p3", "p4"} {
		seedT17User(t, env, t17UserSeed{ID: id, Email: id + "@example.com", Home: 10022})
	}
	seedT17User(t, env, t17UserSeed{ID: "e1", Email: "e1@example.com", Home: 10001})
	seedT17User(t, env, t17UserSeed{ID: "sys", Email: "sys@example.com", Home: 10001, SystemAdmin: true})
	seedT17User(t, env, t17UserSeed{ID: "m-admin", Email: "ma@example.com", Home: 10024})
	seedT17User(t, env, t17UserSeed{ID: "m-up", Email: "mu@example.com", Home: 10022})
	seedT17User(t, env, t17UserSeed{ID: "u-susp", Email: "us@example.com", Home: 10001})
	seedT17User(t, env, t17UserSeed{ID: "u-del24", Email: "ud@example.com", Home: 10001})
	seedT17User(t, env, t17UserSeed{ID: "u-banned", Email: "ub@example.com", Home: 10001, Inactive: true})
	seedT17User(t, env, t17UserSeed{ID: "u-platform", Email: "up@example.com", Home: 10000})

	seedT17Member(t, env, "p-owner", 10022, "owner", "active", false)
	for _, id := range []string{"p1", "p2", "p3", "p4"} {
		seedT17Member(t, env, id, 10022, "viewer", "active", false)
	}
	seedT17Member(t, env, "e1", 10001, "viewer", "active", false)
	seedT17Member(t, env, "sys", 10001, "viewer", "active", false)
	seedT17Member(t, env, "m-admin", 10024, "admin", "active", false)
	seedT17Member(t, env, "m-admin", 10001, "viewer", "active", false)
	seedT17Member(t, env, "m-up", 10024, "viewer", "active", false)
	seedT17Member(t, env, "m-up", 10022, "viewer", "active", false)
	seedT17Member(t, env, "u-susp", 10001, "viewer", "active", false)
	seedT17Member(t, env, "u-susp", 10024, "viewer", "suspended", false)
	seedT17Member(t, env, "u-del24", 10001, "viewer", "active", false)
	seedT17Member(t, env, "u-del24", 10024, "viewer", "active", true)
	seedT17Member(t, env, "u-banned", 10001, "viewer", "active", false)
	seedT17Member(t, env, "u-platform", 10000, "viewer", "active", false)
	seedT17Token(t, env, "t1", "p1")
	seedT17Token(t, env, "t2", "e1")

	result, err := RunMergeUsers(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Counts["system_admins"])
	require.GreaterOrEqual(t, result.Counts["from_10022"], int64(6))

	for _, id := range []string{"p-owner", "p1", "p2", "p3", "p4", "m-up"} {
		role, status, deleted := userRole(t, env, id, 10024)
		require.Equal(t, "admin", role, "%s 应升为 admin", id)
		require.Equal(t, "active", status)
		require.False(t, deleted)
	}
	for _, id := range []string{"e1", "sys"} {
		role, status, _ := userRole(t, env, id, 10024)
		if id == "sys" {
			require.Equal(t, "admin", role)
		} else {
			require.Equal(t, "viewer", role)
		}
		require.Equal(t, "active", status)
	}
	role, status, _ := userRole(t, env, "m-admin", 10024)
	require.Equal(t, "admin", role, "已有 admin 不降级")
	require.Equal(t, "active", status)

	for _, id := range []string{"u-susp", "u-del24", "u-banned"} {
		_, _, oldDeleted := userRole(t, env, id, 10001)
		require.False(t, oldDeleted, "%s 跳过时旧 active 行必须保留", id)
	}
	role, status, _ = userRole(t, env, "u-susp", 10024)
	require.Equal(t, "suspended", status, "不得复活 suspended")
	require.Equal(t, "viewer", role)
	role, status, _ = userRole(t, env, "u-platform", 10000)
	require.Equal(t, "viewer", role, "10000 成员关系不动")
	require.Equal(t, "active", status)

	var home uint64
	require.NoError(t, env.DB.Table("users").Select("tenant_id").Where("id = 'p1'").Scan(&home).Error)
	require.Equal(t, uint64(10024), home)
	var preferences string
	require.NoError(t, env.DB.Table("users").Select("preferences").Where("id = 'p1'").Scan(&preferences).Error)
	require.NotContains(t, preferences, "10022", "last_active 应收敛到 10024")

	for _, tokenID := range []string{"t1", "t2"} {
		var revoked bool
		require.NoError(t, env.DB.Table("auth_tokens").Select("is_revoked").
			Where("id = ?", tokenID).Scan(&revoked).Error)
		require.True(t, revoked, "并入账号旧 token 必须吊销")
	}
	require.GreaterOrEqual(t, countT17Audit(t, env, "rbac.member_removed"), int64(1))
	var oldSpaceAudit int64
	require.NoError(t, env.DB.Table("audit_logs").
		Where("action = ? AND tenant_id IN ?", "rbac.member_removed", []uint64{10001, 10022}).
		Count(&oldSpaceAudit).Error)
	require.GreaterOrEqual(t, oldSpaceAudit, int64(1), "移除审计记原空间 tenant_id")
	require.GreaterOrEqual(t, countT17Audit(t, env, "rbac.member_added"), int64(1))
}

// T17 用例 6：一人一空间 + 无唯一索引冲突。
func TestT17MultiSpaceConverges(t *testing.T) {
	env := newT17Env(t)
	seedT17User(t, env, t17UserSeed{
		ID: "multi", Email: "multi@example.com", Home: 10001,
		Preferences: `{"last_active_tenant_id":10001}`,
	})
	seedT17Member(t, env, "multi", 10001, "viewer", "active", false)
	seedT17Member(t, env, "multi", 10002, "viewer", "active", false)

	result, err := RunMergeUsers(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Counts["removed_memberships"])
	for _, tenantID := range []uint64{10001, 10002} {
		_, _, deleted := userRole(t, env, "multi", tenantID)
		require.True(t, deleted)
	}
	var active int64
	require.NoError(t, env.DB.Table("tenant_members").
		Where("user_id = ? AND status = 'active' AND deleted_at IS NULL", "multi").Count(&active).Error)
	require.EqualValues(t, 1, active)
	var home uint64
	require.NoError(t, env.DB.Table("users").Select("tenant_id").Where("id = 'multi'").Scan(&home).Error)
	require.Equal(t, uint64(10024), home)
}

// T17 用例 9：dry-run 零写、二次 apply 幂等、10000 成员不动。
func TestT17DryRunAndIdempotent(t *testing.T) {
	env := newT17Env(t)
	seedT17User(t, env, t17UserSeed{ID: "p1", Email: "p1@example.com", Home: 10022})
	seedT17User(t, env, t17UserSeed{ID: "plat", Email: "plat@example.com", Home: 10000})
	seedT17Member(t, env, "p1", 10022, "viewer", "active", false)
	seedT17Member(t, env, "plat", 10000, "viewer", "active", false)

	env.DryRun = true
	dry, err := RunMergeUsers(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 1, dry.Counts["joined_new"])
	require.False(t, env.StepsTableExists())
	_, _, deleted := userRole(t, env, "p1", 10022)
	require.False(t, deleted, "dry-run 不得改写成员")

	env.DryRun = false
	_, err = RunMergeUsers(context.Background(), env)
	require.NoError(t, err)
	second, err := RunMergeUsers(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 0, second.Counts["joined_new"])
	require.EqualValues(t, 0, second.Counts["removed_memberships"])
	role, status, _ := userRole(t, env, "plat", 10000)
	require.Equal(t, "viewer", role)
	require.Equal(t, "active", status)
}

// T17 用例 8：verify（合并+交接后 PASS；缺 --lhg-user FAIL；步骤未完成 WARN）。
func TestT17Verify(t *testing.T) {
	env := newT17Env(t)
	seedT17User(t, env, t17UserSeed{ID: "u-old", Email: "old@example.com", Home: 10024})
	seedT17User(t, env, t17UserSeed{ID: "lhg-id", Email: "lhg@example.com", Home: 10022})
	seedT17User(t, env, t17UserSeed{ID: "p1", Email: "p1@example.com", Home: 10022})
	seedT17Member(t, env, "u-old", 10024, "owner", "active", false)
	seedT17Member(t, env, "lhg-id", 10022, "viewer", "active", false)
	seedT17Member(t, env, "p1", 10022, "viewer", "active", false)

	env.LhgUser = "lhg@example.com"
	require.NoError(t, runT17StepViaRegistry(t, env, "merge-users"))
	require.NoError(t, runT17StepViaRegistry(t, env, "transfer-owner"))

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT17Migration(env, report))
	require.Zero(t, report.failures(), "合并+交接后 T17 verify 应 PASS")
	require.EqualValues(t, 1, report.counts["t17_active_owners"])

	env.LhgUser = ""
	missing := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT17Migration(env, missing))
	require.Positive(t, missing.failures(), "transfer 完成后缺 --lhg-user 必须 FAIL")

	fresh := newT17Env(t)
	warn := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT17Migration(fresh, warn))
	require.Zero(t, warn.failures())
	require.Contains(t, warn.items[0].detail, "未完成")
}

// T17 用例 10：脱敏函数不输出完整邮箱/UUID。
func TestT17Masking(t *testing.T) {
	require.Equal(t, "l***@example.com", maskUserIdentifier("lhg@example.com"))
	require.NotContains(t, maskUserIdentifier("12345678-aaaa-bbbb-cccc-123456789012"), "aaaa")
	require.NotContains(t, maskUserIdentifier("lhg@example.com"), "lhg@")
}
