package service

// C3-FIX 红阶段：Codex P3-OCR-9D7C 逻辑轴 C-L1 / C-L4 / C-L5。
//
// 来源与口径见 docs/devflow/single-tenant/REVIEW-CODEX-P3-OCR-9D7C.md 与
// 06-review-fixes.md「R3 Codex 独立终审」。本轮只写测试，不改生产实现。
//
//   - C-L1：permission_groups.name 为 varchar(255)，department_key 为 500。
//     256–500 字符路径必须仍能建组（department_key 全量、显示名 ≤255），
//     并完成「加入新组、移除旧组」。替身按 DB 语义拒绝超长 name。
//   - C-L4：未回填 user_id 的员工按合成邮箱命中已封禁账号时，不得写部门组、
//     不得计作新开号；生命周期返回 ErrYunzhijiaAccountBanned，同步记
//     banned_skipped 且 created_count=0。
//   - C-L5：迁移/更新已经生效但部门组写入失败时，仍返回实际动作
//     （Migrated/Updated）+ 错误，Run 的 migrated_count 如实计数。
//
// 所有姓名、open_id、userId 均为占位数据，不使用真实员工信息。

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 按 DB 语义限制字段长度的组仓储替身（只覆盖 EnsureDepartmentGroup）
// ---------------------------------------------------------------------------

const (
	c3NameLimit = 255
	c3KeyLimit  = 500
)

type c3LimitsGroupRepo struct {
	*yzjT10GroupRepo

	nameLimit     int
	keyLimit      int
	rejectedNames []string
}

var _ interfaces.PermissionGroupRepository = (*c3LimitsGroupRepo)(nil)

func newC3LimitsGroupRepo() *c3LimitsGroupRepo {
	return &c3LimitsGroupRepo{
		yzjT10GroupRepo: newYZJT10GroupRepo(),
		nameLimit:       c3NameLimit,
		keyLimit:        c3KeyLimit,
	}
}

// EnsureDepartmentGroup 模拟 permission_groups.name varchar(255) /
// department_key varchar(500) 的数据库约束：超长直接返回错误，与 PG 一致。
func (r *c3LimitsGroupRepo) EnsureDepartmentGroup(
	_ context.Context, tenantID uint64, departmentKey, name string,
) (*types.PermissionGroup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureCalls++
	if r.ensureErr != nil {
		return nil, r.ensureErr
	}
	if utf8.RuneCountInString(strings.TrimSpace(departmentKey)) > r.keyLimit {
		return nil, fmt.Errorf(
			"c3 fake: department_key 超过 %d 字符（DB varchar(500) 语义）", r.keyLimit)
	}
	if utf8.RuneCountInString(name) > r.nameLimit {
		r.rejectedNames = append(r.rejectedNames, name)
		return nil, fmt.Errorf(
			"c3 fake: permission_groups.name 超过 %d 字符（DB varchar(255) 语义）", r.nameLimit)
	}
	key := yzjT10DeptKey(tenantID, departmentKey)
	if id, ok := r.deptIdx[key]; ok {
		return r.groups[id], nil
	}
	r.nextID++
	group := &types.PermissionGroup{
		ID:            fmt.Sprintf("group-%d", r.nextID),
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
	}
	r.groups[group.ID] = group
	r.deptIdx[key] = group.ID
	return group, nil
}

func (r *c3LimitsGroupRepo) rejected() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.rejectedNames...)
}

// ---------------------------------------------------------------------------
// C-L1：长部门路径建组 + 撤旧组；显示名取末段/截断
// ---------------------------------------------------------------------------

func TestYunzhijiaC3L1LongDepartmentPathKeepsFullKeyAndRetiresOldGroup(t *testing.T) {
	groups := newC3LimitsGroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)

	const userID = "u-c3-l1-long"
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, userID, "open-c3-l1-long", "旧部门")
	oldGroup := yzjT10SeedGroup(
		t, groups.yzjT10GroupRepo, yzjT10TenantDefault, "旧部门", userID)

	// 256–500 字符的新部门路径：DB 允许写入 employee.department 与
	// permission_groups.department_key，但 name 列只有 255。
	longPath := strings.Repeat("长部门路径", 60) // 300 runes
	require.Greater(t, utf8.RuneCountInString(longPath), c3NameLimit)
	require.LessOrEqual(t, utf8.RuneCountInString(longPath), c3KeyLimit)

	employee.Department = longPath
	yzjT06SeedEmployeeRow(employees, employee)

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err,
		"C-L1：长部门路径必须仍能建组，不能因 name 超限中断并留下旧组权限")
	require.Equal(t, types.YunzhijiaAccountResultUpdated, result,
		"同空间在职账号应计为 updated")
	require.Empty(t, groups.rejected(), "不得再把超长路径原样当 name 提交")

	group := groups.groupByDept(yzjT10TenantDefault, longPath)
	require.NotNil(t, group, "必须按完整 department_key 建组")
	require.Equal(t, longPath, group.DepartmentKey, "department_key 必须保留全量路径")
	require.LessOrEqual(t, utf8.RuneCountInString(group.Name), c3NameLimit,
		"显示名必须符合 permission_groups.name varchar(255)")
	require.NotEmpty(t, group.Name)
	require.True(t, strings.HasPrefix(longPath, group.Name),
		"无分隔符的长路径按前缀截断到 ≤255，实际 %q", group.Name)

	require.True(t, groups.hasMember(group.ID, userID), "必须加入新部门组")
	require.False(t, groups.hasMember(oldGroup.ID, userID),
		"必须移除旧部门组；旧组残留正是 L1 的撤权漏洞")
}

func TestYunzhijiaC3L1DisplayNameUsesLastPathSegment(t *testing.T) {
	groups := newC3LimitsGroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)

	const userID = "u-c3-l1-seg"
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, userID, "open-c3-l1-seg", "旧部门")

	department := `研发中心\人力资源部`
	employee.Department = department
	yzjT06SeedEmployeeRow(employees, employee)

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.Equal(t, types.YunzhijiaAccountResultUpdated, result)

	group := groups.groupByDept(yzjT10TenantDefault, department)
	require.NotNil(t, group)
	require.Equal(t, department, group.DepartmentKey, "department_key 保留完整路径")
	// OQ1 用户裁决 (b)：完整路径 ≤255 时显示名保留完整路径，超长才取末段。
	require.Equal(t, department, group.Name,
		"OQ1b：短时间内多级路径的自动显示名保留完整路径，不再取末段")
}

// ---------------------------------------------------------------------------
// C-L4：未回填 user_id 的封禁账号复用
// ---------------------------------------------------------------------------

type c3BannedUserRepo struct {
	*yzjT06UserRepo
	byEmail map[string]*types.User
}

func newC3BannedUserRepo() *c3BannedUserRepo {
	return &c3BannedUserRepo{
		yzjT06UserRepo: newYZJT06UserRepo(),
		byEmail:        map[string]*types.User{},
	}
}

func (r *c3BannedUserRepo) GetUserByEmail(
	_ context.Context, email string,
) (*types.User, error) {
	if user, ok := r.byEmail[email]; ok {
		return user, nil
	}
	return nil, apprepo.ErrUserNotFound
}

func c3SeedBannedReusedAccount(repo *c3BannedUserRepo, openID string) *types.User {
	user := &types.User{
		ID:           "u-c3-l4-banned",
		Username:     "占位封禁账号",
		Email:        fmt.Sprintf("yzj_%s@%s", openID, yunzhijiaEmailDomain),
		PasswordHash: "",
		TenantID:     yzjT10TenantDefault,
		IsActive:     false,
	}
	yzjT06MarkUserEmployee(user)
	repo.users[user.ID] = user
	repo.byEmail[user.Email] = user
	return user
}

func c3NewLifecycleWithUserRepo(
	t *testing.T, groups interfaces.PermissionGroupRepository, users interfaces.UserRepository,
) (*YunzhijiaLifecycle, *yzjT06MemberService, *yzjT06EmployeeRepo) {
	t.Helper()
	cfg := yzjT06Config(true)
	members := newYZJT06MemberService()
	employees := newYZJT06EmployeeRepo()
	provisioner := NewYunzhijiaProvisioner(cfg, users, members, employees, &yzjT06Remover{})
	lifecycle := NewYunzhijiaLifecycle(cfg, provisioner, users, members, employees)
	yzjT10InjectGroups(t, lifecycle, groups)
	return lifecycle, members, employees
}

func TestYunzhijiaC3L4ReusedBannedAccountWritesNoGroupAndIsNotCreated(t *testing.T) {
	groups := newC3LimitsGroupRepo()
	users := newC3BannedUserRepo()
	lifecycle, _, _ := c3NewLifecycleWithUserRepo(t, groups, users)

	const openID = "open-c3-l4-banned"
	banned := c3SeedBannedReusedAccount(users, openID)
	employee := yzjT06Employee(openID, "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	// 关键场景：员工尚未回填 user_id，开号流程按合成邮箱命中已封禁账号。
	employee.UserID = nil

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, ErrYunzhijiaAccountBanned,
		"C-L4：命中的封禁账号必须按 banned 处理，而不是当作新开号成功")
	require.Equal(t, types.YunzhijiaAccountResultNone, result,
		"封禁账号不得计作 created")
	ensure, add, remove, groupCount := groups.snapshotCounts()
	require.Zero(t, ensure+add+remove,
		"封禁账号不得写部门组（L4）；实际 ensure=%d add=%d remove=%d", ensure, add, remove)
	require.Zero(t, groupCount, "不得创建权限组")
	require.NotNil(t, banned)
}

func TestYunzhijiaC3L4SyncRecordsBannedSkippedWithoutCreated(t *testing.T) {
	groups := newC3LimitsGroupRepo()
	users := newC3BannedUserRepo()
	lifecycle, _, _ := c3NewLifecycleWithUserRepo(t, groups, users)

	const openID = "open-c3-l4-run"
	c3SeedBannedReusedAccount(users, openID)

	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 10, 1,
		yzjT05Employee(openID, "占位员工", "研发中心")))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 10, 0))

	repo := newYZJT05EmployeeRepo()
	run, err := NewYunzhijiaSyncService(
		yzjT05Config(10, true), client, repo, &yzjT05RunRepo{}, lifecycle,
	).Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	require.NotNil(t, run)

	anomalies := yzjT05RunAnomalies(t, run)
	require.True(t, yzjT05HasAnomaly(anomalies, types.YunzhijiaAnomalyBannedSkipped, openID),
		"C-L4：同步必须记 banned_skipped，实际 %+v", anomalies)
	require.Zero(t, run.CreatedCount, "封禁账号不得计作新开号")
	ensure, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, ensure+add+remove, "同步不得为封禁账号写部门组")
}

// ---------------------------------------------------------------------------
// C-L5：迁移/更新已生效但组写失败
// ---------------------------------------------------------------------------

func TestYunzhijiaC3L5MigratedWithGroupFailureReturnsMigrated(t *testing.T) {
	groups := newYZJT10GroupRepo()
	boom := fmt.Errorf("c3 fake: 部门组写入失败")
	groups.ensureErr = boom
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)

	const userID = "u-c3-l5-migrated"
	user := yzjT06SeedActiveUser(users, userID)
	user.TenantID = yzjT10TenantDefault
	yzjT06MarkUserEmployee(user)
	// 旧空间成员关系会被移除，迁移已生效。
	yzjT06SeedMembership(members, userID, yzjT10TenantHR, types.TenantRoleViewer)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)

	employee := yzjT06Employee("open-c3-l5-migrated", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	yzjT06SeedEmployeeRow(employees, employee)

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, boom, "组写失败仍要向上传递")
	require.Equal(t, types.YunzhijiaAccountResultMigrated, result,
		"C-L5：迁移已生效时即使组写失败也必须返回 migrated，不能丢计数")
}

func TestYunzhijiaC3L5UpdatedWithGroupFailureReturnsUpdated(t *testing.T) {
	groups := newYZJT10GroupRepo()
	boom := fmt.Errorf("c3 fake: 部门组写入失败")
	groups.ensureErr = boom
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)

	const userID = "u-c3-l5-updated"
	user := yzjT06SeedActiveUser(users, userID)
	user.TenantID = yzjT10TenantDefault
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)

	employee := yzjT06Employee("open-c3-l5-updated", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	yzjT06SeedEmployeeRow(employees, employee)

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, boom)
	require.Equal(t, types.YunzhijiaAccountResultUpdated, result,
		"C-L5：同空间更新已生效时组写失败也必须返回 updated")
}

func TestYunzhijiaC3L5RunCountsMigratedWhenGroupWriteFails(t *testing.T) {
	groups := newYZJT10GroupRepo()
	groups.ensureErr = fmt.Errorf("c3 fake: 部门组写入失败")

	const userID = "u-c3-l5-run"
	users := newYZJT06UserRepo()
	members := newYZJT06MemberService()
	employeeRows := newYZJT06EmployeeRepo()

	user := yzjT06SeedActiveUser(users, userID)
	user.TenantID = yzjT10TenantDefault
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantHR, types.TenantRoleViewer)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)

	employee := yzjT06Employee("open-c3-l5-run", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	yzjT06SeedEmployeeRow(employeeRows, employee)

	cfg := yzjT06Config(true)
	provisioner := NewYunzhijiaProvisioner(cfg, users, members, employeeRows, &yzjT06Remover{})
	lifecycle := NewYunzhijiaLifecycle(cfg, provisioner, users, members, employeeRows)
	yzjT10InjectGroups(t, lifecycle, groups)

	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 10, 1,
		yzjT05Employee("open-c3-l5-run", "占位员工", "研发中心")))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 10, 0))

	// 同步侧员工仓储需保留已有 user_id；T06 仓储供生命周期锁内重读。
	syncRows := newYZJT05EmployeeRepo(yzjT05CloneEmployee(employee))
	run, err := NewYunzhijiaSyncService(
		yzjT05Config(10, true), client, syncRows, &yzjT05RunRepo{}, lifecycle,
	).Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err, "单条组写失败不应让整轮同步失败")
	require.NotNil(t, run)
	require.Equal(t, 1, run.MigratedCount,
		"C-L5：迁移已生效但组写失败时 migrated_count 仍须为 1，实际 %d", run.MigratedCount)

	anomalies := yzjT05RunAnomalies(t, run)
	require.True(t, yzjT05HasAnomaly(
		anomalies, types.YunzhijiaAnomalyProvisionFailed, "open-c3-l5-run"),
		"组写失败仍须记异常，实际 %+v", anomalies)
}
