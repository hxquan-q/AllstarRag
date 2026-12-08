package service

// T10 TDD 红阶段守卫用例 6–7：非 active/封禁/失败不误写误删，以及
// D41 ACL 恒生效与外壳开关无关。断言与拆分前逐字一致。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 6. 守卫：非 active / 缺部门 / 同步失败不误写、不误删
// ---------------------------------------------------------------------------

func TestYunzhijiaT10BlockedEmployeeWritesNoGroup(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-blocked", "open-t10-blocked", "研发中心")
	employee.Blocked = true
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	ensure, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, ensure+add+remove, "blocked 员工不得写任何权限组数据")
}

func TestYunzhijiaT10AdminBannedWritesNoGroup(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	userID := "u-t10-banned"
	user := yzjT06SeedActiveUser(users, userID)
	user.IsActive = false
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	employee := yzjT06Employee("open-t10-banned", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, ErrYunzhijiaAccountBanned)
	ensure, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, ensure+add+remove, "管理员封禁账号不得被同步写组或移组")
}

func TestYunzhijiaT10GroupEnsureFailurePropagatesWithoutPartialWrite(t *testing.T) {
	groups := newYZJT10GroupRepo()
	boom := errors.New("permission group store unavailable")
	groups.ensureErr = boom
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-ensure-err", "open-t10-ensure-err", "研发中心")

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, boom, "组写入失败必须向上传递，由同步记 provision_failed")
	_, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, add, "组创建失败后不得继续写成员")
	require.Zero(t, remove, "组创建失败后不得误删成员")
}

func TestYunzhijiaT10GroupListFailureFailsClosed(t *testing.T) {
	groups := newYZJT10GroupRepo()
	boom := errors.New("permission group list unavailable")
	groups.listErr = boom
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-list-err", "open-t10-list-err", "研发中心")

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, boom,
		"无法读取现有部门组时不得继续写，否则会残留手工成员（fail-closed）")
	_, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, add, "读取现有组失败后不得继续加成员")
	require.Zero(t, remove, "读取现有组失败后不得误删成员")
}

func TestYunzhijiaT10InactiveBlockedNoGroupRemoval(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-inactive-blocked", "open-t10-inactive-blocked", "研发中心")
	employee.Status = types.YunzhijiaEmployeeStatusInactive
	employee.Blocked = true
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyInactive(context.Background(), employee)
	require.NoError(t, err)
	_, _, remove, _ := groups.snapshotCounts()
	require.Zero(t, remove, "blocked 离职员工不得被误删组")
}

func TestYunzhijiaT10InactiveAdminBannedNoGroupRemoval(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	userID := "u-t10-inactive-banned"
	user := yzjT06SeedActiveUser(users, userID)
	user.IsActive = false
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	employee := yzjT06Employee("open-t10-inactive-banned", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	employee.Status = types.YunzhijiaEmployeeStatusInactive
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyInactive(context.Background(), employee)
	require.NoError(t, err)
	_, _, remove, _ := groups.snapshotCounts()
	require.Zero(t, remove, "管理员封禁的离职行不得被同步误删组")
}

func TestYunzhijiaT10InactiveRemovesDepartmentGroups(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-leave", "open-t10-leave", "研发中心")
	group := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "研发中心", "u-t10-leave")
	employee.Status = types.YunzhijiaEmployeeStatusInactive
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyInactive(context.Background(), employee)
	require.NoError(t, err)
	require.False(t, groups.hasMember(group.ID, "u-t10-leave"),
		"正常离职必须移除部门组成员（与移除空间成员同向收权）")
}

// ---------------------------------------------------------------------------
// 7. ACL 恒生效（D41）：默认空间的有效集合与外壳开关无关
// ---------------------------------------------------------------------------

func TestYunzhijiaT10ACLIndependentOfShellSwitch(t *testing.T) {
	newService := func(enabled bool) *PermissionGroupService {
		repo := newFakePermissionGroupRepo()
		all, err := repo.EnsureAllMembersGroup(context.Background(), testTenantID, "全员")
		require.NoError(t, err)
		require.NoError(t, repo.BindKnowledgeBase(
			context.Background(), testTenantID, all.ID, "kb-d41"))
		svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
		svc.WithSingleTenantService(&yzjT10SingleTenant{
			enabled: enabled, defaultID: testTenantID,
		})
		return svc
	}

	for _, enabled := range []bool{true, false} {
		svc := newService(enabled)
		caller := viewer("u-d41")
		access, err := svc.EffectiveAccess(viewerContext(caller), caller)
		require.NoError(t, err)
		require.True(t, access.AllowsKB("kb-d41"),
			"外壳开关 enabled=%v 时默认空间 ACL 必须继续生效（D41）", enabled)
	}
}
