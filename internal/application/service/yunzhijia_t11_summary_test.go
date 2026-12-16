package service

// T11 票级验收：同步摘要的瞬时计数（预检 new_group_count / transferred_count，
// 手动同步 created_group_count / transferred_count）与真实运行结果一致。
//
// 只新增测试文件，不改生产实现；矩阵见 docs/devflow/single-tenant/05-tests.md
// 「P3 T11 票级验收」。夹具见 yunzhijia_t11_fixtures_test.go。

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// B1：Preview new_group_count
// ---------------------------------------------------------------------------

func TestYunzhijiaT11PreviewNewGroupCount(t *testing.T) {
	t.Run("已有部门组不重复计，新部门计数，trim 空不计", func(t *testing.T) {
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 4,
			yzjT05Employee("oid-a", "占位A", "部门A"),
			yzjT05Employee("oid-b", "占位B", "部门B"),
			yzjT05Employee("oid-blank", "占位空", "   "),
			yzjT05Employee("oid-a-space", "占位A2", " 部门A "),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
		groups := newYZJT11AdminRepo()
		groups.seed(yzjT10TenantDefault, "部门A")

		result, err := yzjT11PreviewService(client, nil, groups, nil).Preview(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, result.NewGroupCount,
			"只有新部门 B 计 1；已有 A、trim 后空部门、带空白但与 A 同名的部门都不计")
	})

	t.Run("外壳开启时 HR 部门按默认租户的现有组判断", func(t *testing.T) {
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
			yzjT05Employee("oid-hr", "占位HR", "人力资源部"),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))

		defaultGroups := newYZJT11AdminRepo()
		defaultGroups.seed(yzjT10TenantDefault, "人力资源部")
		shellOn := yzjT11PreviewService(client, nil, defaultGroups, &yzjT10SingleTenant{
			enabled: true, defaultID: yzjT10TenantDefault,
		})
		result, err := shellOn.Preview(context.Background())
		require.NoError(t, err)
		require.Equal(t, 0, result.NewGroupCount,
			"外壳开启时 HR 部门归默认租户，默认租户已有同名组则不计新建")

		legacyGroups := newYZJT11AdminRepo()
		legacyGroups.seed(yzjT10TenantDefault, "人力资源部")
		legacy := yzjT11PreviewService(client, nil, legacyGroups, nil)
		result, err = legacy.Preview(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, result.NewGroupCount,
			"外壳未接线时 HR 部门仍映射 TenantHR，默认租户的同名组不算已存在")
	})
}

// ---------------------------------------------------------------------------
// B2：Preview transferred_count
// ---------------------------------------------------------------------------

func TestYunzhijiaT11PreviewTransferredCount(t *testing.T) {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 5,
		yzjT05Employee("oid-transfer", "占位调岗", "部门Y"),
		yzjT05Employee("oid-same", "占位未变", "部门X"),
		yzjT05Employee("oid-new", "占位新员工", "部门Z"),
		yzjT05Employee("oid-no-user", "占位未开号", "部门Y"),
		yzjT05Employee("oid-trim", "占位空白", "部门X"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
	rows := []*types.YunzhijiaEmployee{
		yzjT11ActiveRow("oid-transfer", "部门X", "u-transfer"),
		yzjT11ActiveRow("oid-same", "部门X", "u-same"),
		yzjT11ActiveRow("oid-no-user", "部门X", ""),
		yzjT11ActiveRow("oid-trim", " 部门X ", "u-trim"),
	}

	result, err := yzjT11PreviewService(client, rows, nil, nil).Preview(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, result.TransferredCount,
		"只有已有账号且部门实质变化的人计 1；旧=新、新员工 user_id 空、仅空白差异都不计")
}

// ---------------------------------------------------------------------------
// B3：Run 计数与真实运行结果一致，二次运行 0/0
// ---------------------------------------------------------------------------

func TestYunzhijiaT11RunCountsMatchActualGroups(t *testing.T) {
	fixture := yzjT11NewRunFixture(t)
	ctx := context.Background()

	first, err := fixture.svc.Run(ctx, types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	require.Equal(t, 2, first.CreatedGroupCount,
		"运行前只有部门A；本轮创建部门C（调岗）与部门D（新员工）")
	require.Equal(t, 1, first.TransferredCount, "只有 oid-b 从部门B调到部门C")
	require.Len(t, fixture.groups.departmentGroups(), 3,
		"真实建组数必须与 created_group_count 一致")

	second, err := fixture.svc.Run(ctx, types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	require.Equal(t, 0, second.CreatedGroupCount, "组已存在、部门未变时新建组数为 0")
	require.Equal(t, 0, second.TransferredCount, "部门未变时调岗数为 0")
}

// ---------------------------------------------------------------------------
// B4：组仓储未注入（旧装配 / 替身）时计数为 0，不报错
// ---------------------------------------------------------------------------

func TestYunzhijiaT11WithoutGroupRepo(t *testing.T) {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 2,
		yzjT05Employee("oid-a", "占位A", "部门A"),
		yzjT05Employee("oid-b", "占位B", "部门C"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
	rows := []*types.YunzhijiaEmployee{
		yzjT11ActiveRow("oid-a", "部门A", "u-a"),
		yzjT11ActiveRow("oid-b", "部门B", "u-b"),
	}

	t.Run("preview", func(t *testing.T) {
		result, err := yzjT11PreviewService(client, rows, nil, nil).Preview(context.Background())
		require.NoError(t, err, "未注入组仓储不得报错")
		require.Equal(t, 0, result.NewGroupCount)
		require.Equal(t, 1, result.TransferredCount, "调岗数仍按员工表计算")
	})

	t.Run("run", func(t *testing.T) {
		svc := NewYunzhijiaSyncService(
			yzjT05Config(50, true), client, newYZJT05EmployeeRepo(rows...),
			&yzjT05RunRepo{}, newYZJT05Lifecycle(),
		)
		run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
		require.NoError(t, err, "未注入组仓储不得把同步判失败")
		require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
		require.Equal(t, 0, run.CreatedGroupCount)
		// L4（P3 终态）：Run 调岗数改为按 ApplyEmployee 实际动作计数；
		// 该替身生命周期未配置动作，统一返回 none，故不计调岗。
		require.Equal(t, 0, run.TransferredCount,
			"L4：替身生命周期返回 none 时不得按部门差计为调岗")
	})
}

// ---------------------------------------------------------------------------
// B5：JSON 字段名
// ---------------------------------------------------------------------------

func TestYunzhijiaT11JSONFieldNames(t *testing.T) {
	previewJSON, err := json.Marshal(YunzhijiaPreviewResult{})
	require.NoError(t, err)
	for _, key := range []string{`"new_group_count"`, `"transferred_count"`} {
		require.Contains(t, string(previewJSON), key)
	}

	runJSON, err := json.Marshal(types.YunzhijiaSyncRun{})
	require.NoError(t, err)
	for _, key := range []string{`"created_group_count"`, `"transferred_count"`} {
		require.Contains(t, string(runJSON), key)
	}
}

// ---------------------------------------------------------------------------
// B8（队长追加）：摘要基线读取失败不得中止整轮同步
// ---------------------------------------------------------------------------

func TestYunzhijiaT11SummaryBaselineFailureDoesNotAbort(t *testing.T) {
	t.Run("组列表基线失败仍开号与收敛部门组", func(t *testing.T) {
		store := newT11EmployeeStore(yzjT11ActiveRow("oid-a", "部门A", "u-a"))
		groups := newYZJT10GroupRepo()
		admin := &t11SharedGroupRepo{base: groups, failFirst: true}
		users := newYZJT06UserRepo()
		members := newYZJT06MemberService()
		user := yzjT06SeedActiveUser(users, "u-a")
		yzjT06MarkUserEmployee(user)
		yzjT06SeedMembership(members, "u-a", yzjT10TenantDefault, types.TenantRoleViewer)

		provisioner := NewYunzhijiaProvisioner(
			yzjT05Config(50, true), users, members, store, &yzjT06Remover{},
		)
		lifecycle := NewYunzhijiaLifecycle(
			yzjT05Config(50, true), provisioner, users, members, store,
		).WithPermissionGroups(groups)
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
			yzjT05Employee("oid-a", "占位A", "部门A"),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
		svc := NewYunzhijiaSyncService(
			yzjT05Config(50, true), client, store, &yzjT05RunRepo{}, lifecycle,
		).WithPermissionGroups(admin)

		run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
		require.NoError(t, err, "摘要基线读取失败不得中止整轮同步")
		require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
		require.Equal(t, 0, run.CreatedGroupCount, "基线不可读时计数置 0")
		require.Equal(t, 0, run.TransferredCount, "基线不可读时计数置 0")
		require.Len(t, groups.departmentGroups(), 1, "部门组收敛必须照常执行")
	})

	t.Run("员工列表基线失败仍开号与收敛部门组", func(t *testing.T) {
		flaky := &t11FlakyEmployeeStore{
			t11EmployeeStore: newT11EmployeeStore(
				yzjT11ActiveRow("oid-a", "部门A", "u-a"),
			),
		}
		groups := newYZJT10GroupRepo()
		users := newYZJT06UserRepo()
		members := newYZJT06MemberService()
		user := yzjT06SeedActiveUser(users, "u-a")
		yzjT06MarkUserEmployee(user)
		yzjT06SeedMembership(members, "u-a", yzjT10TenantDefault, types.TenantRoleViewer)

		provisioner := NewYunzhijiaProvisioner(
			yzjT05Config(50, true), users, members, flaky, &yzjT06Remover{},
		)
		lifecycle := NewYunzhijiaLifecycle(
			yzjT05Config(50, true), provisioner, users, members, flaky,
		).WithPermissionGroups(groups)
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
			yzjT05Employee("oid-a", "占位A", "部门A"),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
		svc := NewYunzhijiaSyncService(
			yzjT05Config(50, true), client, flaky, &yzjT05RunRepo{}, lifecycle,
		).WithPermissionGroups(&t11SharedGroupRepo{base: groups})

		run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
		require.NoError(t, err, "摘要基线读取失败不得中止整轮同步")
		require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
		require.Equal(t, 0, run.CreatedGroupCount, "基线不可读时计数置 0")
		require.Equal(t, 0, run.TransferredCount, "基线不可读时计数置 0")
		require.Len(t, groups.departmentGroups(), 1, "部门组收敛必须照常执行")
	})
}
