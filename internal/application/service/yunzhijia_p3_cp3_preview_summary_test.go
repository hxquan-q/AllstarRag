package service

// P3 CP3 修复红阶段 A2：预检摘要读取失败时降级为 Warn + 计数 0，不中止预检。
//
// 验收口径（06-review-fixes.md A2）：组仓储或员工 ListByStatus 读取失败时，
// Preview 仍返回其余结果，new_group_count / transferred_count 为 0，日志 Warn，
// 运行记录不得写成 failed。对照 T11 B8 的 Run 用例
// （yunzhijia_t11_summary_test.go TestYunzhijiaT11SummaryBaselineFailureDoesNotAbort）。

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// p3FailingListEmployeeRepo 让 ListByStatus 恒定失败，模拟预检摘要读取员工基线失败。
type p3FailingListEmployeeRepo struct {
	*yzjT05EmployeeRepo
	err error
}

func (r *p3FailingListEmployeeRepo) ListByStatus(
	_ context.Context, _ types.YunzhijiaEmployeeStatus,
) ([]*types.YunzhijiaEmployee, error) {
	return nil, r.err
}

func newP3CP3Client() *yzjT05Client {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
		yzjT05Employee("oid-a", "占位A", "部门A"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
	return client
}

func p3CP3CaptureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	logger.SetOutput(&logs)
	logger.SetLogLevel(logger.LevelInfo)
	t.Cleanup(func() { logger.ConfigureFromEnv() })
	return &logs
}

// A2-1：权限组仓储读取失败不得让整次预检失败。
func TestP3CP3PreviewGroupSummaryFailureDegrades(t *testing.T) {
	logs := p3CP3CaptureLogs(t)

	rows := []*types.YunzhijiaEmployee{yzjT11ActiveRow("oid-a", "部门A", "u-a")}
	groups := newYZJT11AdminRepo()
	groups.listErr = errors.New("p3 fake: 权限组读取失败")
	runs := &yzjT05RunRepo{}
	svc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), newP3CP3Client(), newYZJT05EmployeeRepo(rows...),
		runs, newYZJT05Lifecycle(),
	).WithPermissionGroups(groups)

	result, err := svc.Preview(context.Background())
	require.NoError(t, err, "组仓储读取失败只降级摘要，不得让预检失败")
	require.NotNil(t, result)
	require.Equal(t, 1, result.ActiveCount, "其余预检结果必须照常返回")
	require.Equal(t, 0, result.NewGroupCount, "组仓储不可读时新建组数置 0")
	require.Equal(t, 0, result.TransferredCount, "摘要读取失败时调岗数置 0")

	run := runs.latestPreview()
	require.NotNil(t, run, "预检必须有一条 preview 运行记录")
	require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status,
		"摘要读取失败不得把预检运行记录写成 failed")
	require.Contains(t, strings.ToUpper(logs.String()), "WARNING", "必须记录 Warn 日志")
}

// A2-2：员工 ListByStatus 读取失败同样只降级摘要。
func TestP3CP3PreviewEmployeeSummaryFailureDegrades(t *testing.T) {
	logs := p3CP3CaptureLogs(t)

	store := &p3FailingListEmployeeRepo{
		yzjT05EmployeeRepo: newYZJT05EmployeeRepo(),
		err:                errors.New("p3 fake: 员工基线读取失败"),
	}
	runs := &yzjT05RunRepo{}
	svc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), newP3CP3Client(), store, runs, newYZJT05Lifecycle(),
	).WithPermissionGroups(newYZJT11AdminRepo())

	result, err := svc.Preview(context.Background())
	require.NoError(t, err, "员工基线读取失败只降级摘要，不得让预检失败")
	require.NotNil(t, result)
	require.Equal(t, 1, result.ActiveCount, "其余预检结果必须照常返回")
	require.Equal(t, 0, result.NewGroupCount, "摘要读取失败时新建组数置 0")
	require.Equal(t, 0, result.TransferredCount, "摘要读取失败时调岗数置 0")

	run := runs.latestPreview()
	require.NotNil(t, run, "预检必须有一条 preview 运行记录")
	require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status,
		"摘要读取失败不得把预检运行记录写成 failed")
	require.Contains(t, strings.ToUpper(logs.String()), "WARNING", "必须记录 Warn 日志")
}
