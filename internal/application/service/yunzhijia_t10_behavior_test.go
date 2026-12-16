package service

// T10 TDD 红阶段行为用例 1–5：外壳开关、空部门异常、自动建组、调岗、
// 覆盖口径（部门组以同步为准、个人例外保留）。断言与拆分前逐字一致。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 1. 外壳开关与固定 10024
// ---------------------------------------------------------------------------

func TestYunzhijiaT10EnabledFixesTenantToDefault(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	yzjT10InjectShell(t, syncSvc, &yzjT10SingleTenant{
		enabled: true, defaultID: yzjT10TenantDefault,
	})

	hrTenant, known := syncSvc.departmentTenant(`研发中心\人力资源部`)
	require.True(t, known)
	require.Equal(t, yzjT10TenantDefault, hrTenant,
		"外壳开启时员工 tenant_id 必须固定为默认空间，不再走 TenantHR")

	row := syncSvc.employeeRow(
		yunzhijia.Employee{OpenID: "open-t10-hr", Name: "占位员工", Department: "人力资源部"},
		types.YunzhijiaEmployeeStatusActive, time.Now(),
	)
	require.Equal(t, yzjT10TenantDefault, row.TenantID)
}

func TestYunzhijiaT10DisabledKeepsLegacyTenantMapping(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	yzjT10InjectShell(t, syncSvc, &yzjT10SingleTenant{
		enabled: false, defaultID: yzjT10TenantDefault,
	})

	hrTenant, known := syncSvc.departmentTenant("人力资源部")
	require.True(t, known)
	require.Equal(t, yzjT10TenantHR, hrTenant, "外壳关闭时必须保持旧 TenantHR 行为")

	defaultTenant, known := syncSvc.departmentTenant("研发中心")
	require.True(t, known)
	require.Equal(t, yzjT10TenantDefault, defaultTenant)

	emptyTenant, known := syncSvc.departmentTenant("   ")
	require.False(t, known, "空部门仍按未知部门处理")
	require.Equal(t, yzjT10TenantDefault, emptyTenant)
}

func TestYunzhijiaT10NilShellKeepsLegacyTenantMapping(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	hrTenant, known := syncSvc.departmentTenant("人力资源部")
	require.True(t, known)
	require.Equal(t, yzjT10TenantHR, hrTenant, "未接线外壳时必须保持旧行为")
}

func TestYunzhijiaT10EnabledButZeroDefaultFallsBackToLegacy(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	yzjT10InjectShell(t, syncSvc, &yzjT10SingleTenant{enabled: true, defaultID: 0})
	hrTenant, _ := syncSvc.departmentTenant("人力资源部")
	require.Equal(t, yzjT10TenantHR, hrTenant,
		"默认空间 ID 未配置时不得把员工租户写成 0，按 fail-safe 回落旧映射")
}

// ---------------------------------------------------------------------------
// 2. 空部门异常：只对 active 记 unknown_department（修 32 条误报）
// ---------------------------------------------------------------------------

func TestYunzhijiaT10BuildPlanUnknownDepartmentOnlyActive(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	plan := syncSvc.buildPlan(&yzjFetched{
		active: []yunzhijia.Employee{
			{OpenID: "open-t10-active-empty", Name: "占位在职空部门", Department: "   "},
			{OpenID: "open-t10-active-dept", Name: "占位在职有部门", Department: "研发中心"},
		},
		inactive: []yunzhijia.Employee{
			{OpenID: "open-t10-inactive-empty", Name: "占位离职空部门", Department: ""},
		},
	})

	require.Equal(t, 1, yzjT05AnomalyCount(
		plan.anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-active-empty"),
		"在职空部门必须记 unknown_department")
	require.Equal(t, 0, yzjT05AnomalyCount(
		plan.anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-inactive-empty"),
		"离职空部门不得再记 unknown_department（修复 32 条误报）")
	require.Len(t, plan.active, 2, "空部门在职员工仍需进入同步，只是没有部门组")
	require.Len(t, plan.inactive, 1)
}

func TestYunzhijiaT10RunAnomaliesOnlyActiveUnknownDepartment(t *testing.T) {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 2,
		yzjT05Employee("open-t10-run-active-empty", "占位在职空部门", ""),
		yzjT05Employee("open-t10-run-active-dept", "占位在职有部门", "研发中心"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 1,
		yzjT05Employee("open-t10-run-inactive-empty", "占位离职空部门", ""),
	))
	syncSvc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), client, newYZJT05EmployeeRepo(), &yzjT05RunRepo{}, newYZJT05Lifecycle())

	run, err := syncSvc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	anomalies := yzjT05RunAnomalies(t, run)
	require.True(t, yzjT05HasAnomaly(
		anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-run-active-empty"))
	require.False(t, yzjT05HasAnomaly(
		anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-run-inactive-empty"))
}

// ---------------------------------------------------------------------------
// 3. 新部门自动建同名组 + 成员写入 permission_group_members
// ---------------------------------------------------------------------------

func TestYunzhijiaT10ApplyEmployeeCreatesDepartmentGroupAndMember(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-new-dept", "open-t10-new-dept", " 研发中心 ")

	// 个人例外必须不随同步变化。
	require.NoError(t, groups.AddUserGrant(
		context.Background(), yzjT10TenantDefault, "u-t10-new-dept", types.PermissionResourceKB, "kb-grant"))

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	group := groups.groupByDept(yzjT10TenantDefault, "研发中心")
	require.NotNil(t, group, "首次同步必须自动创建 trim 后的同名部门组")
	require.Equal(t, "研发中心", group.Name)
	require.False(t, group.IsAllMembers)
	require.True(t, groups.hasMember(group.ID, "u-t10-new-dept"),
		"成员关系必须写入 permission_group_members（唯一事实源）")
	require.True(t, groups.hasGrant(
		yzjT10TenantDefault, "u-t10-new-dept", types.PermissionResourceKB, "kb-grant"),
		"个人例外不得被同步覆盖")
}

func TestYunzhijiaT10NewAccountGetsDepartmentGroup(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, _, _ := yzjT10NewLifecycle(t, groups)
	employee := yzjT06Employee("open-t10-brand-new", "占位新员工", yzjT10TenantDefault)
	employee.Department = "交付中心"

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.Equal(t, types.YunzhijiaAccountResultCreated, result)
	require.Len(t, users.createCalls, 1)

	group := groups.groupByDept(yzjT10TenantDefault, "交付中心")
	require.NotNil(t, group)
	require.True(t, groups.hasMember(group.ID, users.createCalls[0].ID),
		"新开号员工也必须在同一次同步内写入部门组")
}

func TestYunzhijiaT10RepeatedSyncIsIdempotent(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-idem", "open-t10-idem", "研发中心")

	for i := 0; i < 2; i++ {
		_, err := lifecycle.ApplyEmployee(context.Background(), employee)
		require.NoError(t, err)
	}

	require.Len(t, groups.departmentGroups(), 1, "重复同步只能保留一行部门组")
	group := groups.groupByDept(yzjT10TenantDefault, "研发中心")
	require.NotNil(t, group)
	require.Equal(t, 1, groups.memberCount(group.ID), "重复同步不得产生重复成员行")
}

func TestYunzhijiaT10ConcurrentSyncCreatesSingleGroupRow(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	first := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-conc-a", "open-t10-conc-a", "并发部门")
	second := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-conc-b", "open-t10-conc-b", "并发部门")

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, employee := range []*types.YunzhijiaEmployee{first, second} {
		wg.Add(1)
		go func(emp *types.YunzhijiaEmployee) {
			defer wg.Done()
			_, err := lifecycle.ApplyEmployee(context.Background(), emp)
			errs <- err
		}(employee)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Len(t, groups.departmentGroups(), 1, "并发同步同一部门只能建一行组")
	group := groups.groupByDept(yzjT10TenantDefault, "并发部门")
	require.NotNil(t, group)
	require.True(t, groups.hasMember(group.ID, "u-t10-conc-a"))
	require.True(t, groups.hasMember(group.ID, "u-t10-conc-b"))
}

// ---------------------------------------------------------------------------
// 4. 调岗只改部门组，不触发空间 RemoveMember/AddMember
// ---------------------------------------------------------------------------

func TestYunzhijiaT10TransferChangesGroupWithoutTenantMemberOps(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-transfer", "open-t10-transfer", "新部门")
	oldGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "旧部门", "u-t10-transfer")

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.Equal(t, types.YunzhijiaAccountResultUpdated, result,
		"同空间调岗不是空间迁移，计数应为 updated")

	require.Empty(t, members.removeCalls, "调岗不得移除空间成员（会吊销会话）")
	require.Empty(t, members.addCalls, "调岗不得重复加入空间")
	require.True(t, members.hasMembership("u-t10-transfer", yzjT10TenantDefault),
		"账号与会话归属的空间保持不变")

	newGroup := groups.groupByDept(yzjT10TenantDefault, "新部门")
	require.NotNil(t, newGroup)
	require.True(t, groups.hasMember(newGroup.ID, "u-t10-transfer"))
	require.False(t, groups.hasMember(oldGroup.ID, "u-t10-transfer"),
		"调岗后必须从旧部门组移除")
}

// ---------------------------------------------------------------------------
// 5. 覆盖口径：部门组以同步为准，个人例外保留
// ---------------------------------------------------------------------------

func TestYunzhijiaT10ManualAddIsRemovedAndManualRemoveIsRestored(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-override", "open-t10-override", "金蝶社区")

	syncedGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "金蝶社区", "u-t10-override")
	manualGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "手工组", "u-t10-override")
	require.NoError(t, groups.AddUserGrant(
		context.Background(), yzjT10TenantDefault, "u-t10-override",
		types.PermissionResourceAgent, "agent-grant"))

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	require.True(t, groups.hasMember(syncedGroup.ID, "u-t10-override"),
		"同步成员保持")
	require.False(t, groups.hasMember(manualGroup.ID, "u-t10-override"),
		"手工加入部门组的成员必须被下一次同步移除")

	// 模拟超管手工移除同步成员，下一轮同步必须加回。
	require.NoError(t, groups.RemoveMember(
		context.Background(), yzjT10TenantDefault, syncedGroup.ID, "u-t10-override"))
	require.False(t, groups.hasMember(syncedGroup.ID, "u-t10-override"))

	_, err = lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.True(t, groups.hasMember(syncedGroup.ID, "u-t10-override"),
		"手工移除的同步成员必须被下一次同步加回")

	require.True(t, groups.hasGrant(
		yzjT10TenantDefault, "u-t10-override", types.PermissionResourceAgent, "agent-grant"),
		"个人例外 permission_user_grants 不随同步变化")
}

func TestYunzhijiaT10EmptyDepartmentRemovesDepartmentGroups(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-empty", "open-t10-empty", "")
	oldGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "旧部门", "u-t10-empty")
	before := groups.ensureCallsSafe()

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	require.Equal(t, before, groups.ensureCallsSafe(), "空部门不得新建部门组")
	require.False(t, groups.hasMember(oldGroup.ID, "u-t10-empty"),
		"空部门员工必须从原部门组移除")
	require.Len(t, groups.departmentGroups(), 1, "空部门不得新增组")
}

func TestYunzhijiaT10AllMembersGroupGetsNoExplicitMemberRow(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	allGroup, err := groups.EnsureAllMembersGroup(
		context.Background(), yzjT10TenantDefault, "全员")
	require.NoError(t, err)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-all", "open-t10-all", "研发中心")

	_, err = lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	require.Equal(t, 0, groups.memberCount(allGroup.ID),
		"全员组动态展开，不得写 permission_group_members 行")
}
