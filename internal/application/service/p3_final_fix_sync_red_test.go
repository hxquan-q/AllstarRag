package service

// P3 终态审查修复红阶段：L4 / L7（Go 侧）。
//
// 来源：REVIEW-ALLSTARRAG-P3-FINAL-2026-12-10-SUMMARY.md
//   - L4：Run 的调岗数只算 ApplyEmployee 返回 Updated/Migrated 且 err=nil
//     的人；provision_failed、banned 等一律不计（当前按旧部门差计数）。
//   - L7：空部门异常 detail 改为「部门为空，未加入任何部门组」。
//
// 本文件只写测试，不改生产实现；所有数据均为占位。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// L4：Run 调岗数按生命周期实际动作计数
// ---------------------------------------------------------------------------

func TestP3FinalL4RunTransferredCountsOnlySuccessfulAccountActions(t *testing.T) {
	// 三名员工部门都发生变化：旧逻辑会按「部门字段变化」计 3。
	store := newYZJT05EmployeeRepo(
		yzjT11ActiveRow("p3-l4-ok", "旧部门A", "u-p3-l4-ok"),
		yzjT11ActiveRow("p3-l4-fail", "旧部门B", "u-p3-l4-fail"),
		yzjT11ActiveRow("p3-l4-banned", "旧部门C", "u-p3-l4-banned"),
	)

	lifecycle := newYZJT05Lifecycle()
	// 一人仅成功更新；一人部门组写入失败（provision_failed）；一人被封禁。
	lifecycle.employeeResults["p3-l4-ok"] = types.YunzhijiaAccountResultUpdated
	lifecycle.employeeErrs["p3-l4-fail"] = errors.New("p3 final fake: 部门组写入失败")
	lifecycle.employeeErrs["p3-l4-banned"] = ErrYunzhijiaAccountBanned

	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 3,
		yzjT05Employee("p3-l4-ok", "占位成功", "新部门A"),
		yzjT05Employee("p3-l4-fail", "占位失败", "新部门B"),
		yzjT05Employee("p3-l4-banned", "占位封禁", "新部门C"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))

	svc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), client, store, &yzjT05RunRepo{}, lifecycle,
	)
	run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err, "单条员工失败不得让整轮同步失败")
	require.NotNil(t, run)

	require.Equal(t, 1, run.TransferredCount,
		"L4：只有 ApplyEmployee 返回 Updated/Migrated 且 err=nil 的人计为调岗；"+
			"provision_failed 与 banned 不得计入（旧按部门差计数会得到 3）")
	require.Equal(t, 1, run.UpdatedCount, "GUARD：成功更新计数仍为 1")
}

// ---------------------------------------------------------------------------
// L7：空部门异常文案
// ---------------------------------------------------------------------------

func TestP3FinalL7UnknownDepartmentAnomalyDetailExplainsConsequence(t *testing.T) {
	anomaly := unknownDepartmentAnomaly(yunzhijia.Employee{
		OpenID: "p3-l7-empty-dept",
		Name:   "占位空部门",
	})
	require.Equal(t, types.YunzhijiaAnomalyUnknownDepartment, anomaly.Kind)
	require.Equal(t, "部门为空，未加入任何部门组", anomaly.Detail,
		"L7：异常 detail 必须说清实际后果，不能再写「已归入默认系统」")
}
