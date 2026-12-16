package service

// P3 CP3 修复轮 2（外部全量审查）红阶段：L1 调岗数排除 blocked、L2 新开号
// 组写入失败仍计开号。
//
// 验收口径见 docs/devflow/single-tenant/06-review-fixes.md「R2 外部全量审查」：
//   - L1：countTransferred 跳过旧行 Blocked=true 的员工；普通已开号员工部门
//     变化仍计 1。blocked 员工上游部门变化每轮都会命中，不能重复计入。
//   - L2：新开号后部门组写入失败时，ApplyEmployee 返回 ResultCreated + err；
//     同步 Run 的 created_count 仍 +1，异常明细能看出「账号已开、组写入失败」。
//
// 只新增测试文件，不改生产实现；当前预期两条均为 RED。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// L1：调岗数排除 blocked
// ---------------------------------------------------------------------------

func TestP3CP3R2CountTransferredSkipsBlocked(t *testing.T) {
	t.Run("仅 blocked 员工部门变化 → 不计调岗", func(t *testing.T) {
		active := []yunzhijia.Employee{
			{OpenID: "oid-blocked", Department: "新部门"},
		}
		old := map[string]*types.YunzhijiaEmployee{
			"oid-blocked": {
				OpenID:     "oid-blocked",
				Department: "旧部门",
				UserID:     yzjT06Ptr("u-blocked"),
				Blocked:    true,
			},
		}
		require.Equal(t, 0, countTransferred(active, old),
			"blocked 员工上游部门变化每轮都会命中，不得计入调岗数（L1）")
	})

	t.Run("普通已开号员工部门变化 → 计 1", func(t *testing.T) {
		active := []yunzhijia.Employee{
			{OpenID: "oid-normal", Department: "新部门"},
		}
		old := map[string]*types.YunzhijiaEmployee{
			"oid-normal": {
				OpenID:     "oid-normal",
				Department: "旧部门",
				UserID:     yzjT06Ptr("u-normal"),
			},
		}
		require.Equal(t, 1, countTransferred(active, old),
			"普通已开号员工部门实质变化仍应计 1（L1 守卫）")
	})
}

// ---------------------------------------------------------------------------
// L2：新开号 + 组写入失败
// ---------------------------------------------------------------------------

func TestP3CP3R2NewAccountGroupFailureReturnsCreated(t *testing.T) {
	groups := newYZJT10GroupRepo()
	groups.ensureErr = errors.New("p3cp3r2 fake: 权限组仓储不可用")
	lifecycle, users, _, _ := yzjT10NewLifecycle(t, groups)

	employee := yzjT06Employee("open-r2-new", "占位新员工", yzjT10TenantDefault)
	employee.Department = "交付中心"

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.Error(t, err, "组写入失败必须向上返回错误")
	require.Equal(t, types.YunzhijiaAccountResultCreated, result,
		"账号已成功创建，必须返回 Created，不能返回 None 让开号数永久少算（L2）")
	require.Len(t, users.createCalls, 1, "账号必须已经创建")
}

func TestP3CP3R2RunCountsCreatedWhenGroupWriteFails(t *testing.T) {
	store := newT11EmployeeStore()
	users := newYZJT06UserRepo()
	members := newYZJT06MemberService()
	groups := newYZJT10GroupRepo()
	groups.ensureErr = errors.New("p3cp3r2 fake: 权限组仓储不可用")

	provisioner := NewYunzhijiaProvisioner(
		yzjT05Config(50, true), users, members, store, &yzjT06Remover{},
	)
	lifecycle := NewYunzhijiaLifecycle(
		yzjT05Config(50, true), provisioner, users, members, store,
	).WithPermissionGroups(groups)

	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
		yzjT05Employee("open-r2-new", "占位新员工", "交付中心"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
	svc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), client, store, &yzjT05RunRepo{}, lifecycle,
	)

	run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err, "单条组写入失败只记异常，不中断整轮同步")
	require.Equal(t, 1, run.CreatedCount,
		"新开号成功但组写入失败，created_count 仍应 +1（L2）")

	anomalies := yzjT05RunAnomalies(t, run)
	require.Len(t, anomalies, 1)
	require.Equal(t, types.YunzhijiaAnomalyProvisionFailed, anomalies[0].Kind)
	require.Contains(t, anomalies[0].Detail, "账号已开",
		"异常明细必须说明账号已经开好（L2）")
	require.Contains(t, anomalies[0].Detail, "组写入失败",
		"异常明细必须说明是部门组写入失败（L2）")
}
