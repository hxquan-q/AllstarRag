package service

// 同步摘要的瞬时计数（T11）：待新建/已新建的部门组数与调岗人数。
//
// 这两个数不落库，只出现在预检结果与手动同步响应里；状态页从数据库
// 读回时恒为 0，面板因此只在「预检结果」「本次手动同步」两处展示。
// 权限组仓储未注入（测试/旧装配）时计数为 0，不报错。

import (
	"context"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// yzjRunCounters 累计一轮同步的账号动作计数（AC-14）。
type yzjRunCounters struct {
	created  int
	updated  int
	disabled int
	migrated int
	// transferred 记录本轮 ApplyEmployee 成功（err=nil）返回 Updated/Migrated
	// 的 open_id；Run 的调岗数再叠加部门变化条件后从这里取（L4）。
	transferred map[string]struct{}
}

// add 按生命周期结果累加对应计数，none 不计。
func (c *yzjRunCounters) add(result types.YunzhijiaAccountResult) {
	switch result {
	case types.YunzhijiaAccountResultCreated:
		c.created++
	case types.YunzhijiaAccountResultUpdated:
		c.updated++
	case types.YunzhijiaAccountResultDisabled:
		c.disabled++
	case types.YunzhijiaAccountResultMigrated:
		c.migrated++
	}
}

// markTransferred 记录生命周期确认成功更新/迁移的员工。
func (c *yzjRunCounters) markTransferred(openID string) {
	if c.transferred == nil {
		c.transferred = make(map[string]struct{})
	}
	c.transferred[openID] = struct{}{}
}

// WithPermissionGroups 注入只读统计用的权限组管理仓储（T11）。
func (s *YunzhijiaSyncService) WithPermissionGroups(
	repo interfaces.PermissionGroupAdminRepository,
) *YunzhijiaSyncService {
	s.permissionGroups = repo
	return s
}

// yzjSummaryBaseline 是运行前的快照：在职员工旧部门与目标租户现有组。
type yzjSummaryBaseline struct {
	oldEmployees map[string]*types.YunzhijiaEmployee
	targets      map[uint64]map[string]struct{}
	existing     map[uint64]map[string]struct{}
}

// captureSummaryBaseline 在写任何员工/账号之前取快照。摘要只用于展示，
// 读取失败时记警告并按保守口径继续（对应计数保持 0），不阻断真实同步；
// 员工基线不可读时组基线一并跳过，避免混用新旧数据算出错误摘要。
func (s *YunzhijiaSyncService) captureSummaryBaseline(
	ctx context.Context, active []yunzhijia.Employee,
) *yzjSummaryBaseline {
	baseline := &yzjSummaryBaseline{}
	rows, err := s.employeeRepo.ListByStatus(ctx, types.YunzhijiaEmployeeStatusActive)
	if err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 统计摘要基线读取在职员工失败: %v", err)
		return baseline
	}
	baseline.oldEmployees = indexActiveEmployees(rows)
	if s.permissionGroups == nil {
		return baseline
	}
	baseline.targets = s.targetDepartments(active)
	existing, err := s.listDepartmentGroupKeys(ctx, baseline.targets)
	if err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 统计摘要基线读取权限组失败: %v", err)
		return baseline
	}
	baseline.existing = existing
	return baseline
}

// previewSummaryCounts 只读计算预检的「待新建组数」与「调岗人数」。
func (s *YunzhijiaSyncService) previewSummaryCounts(
	ctx context.Context, active []yunzhijia.Employee,
) (int, int, error) {
	rows, err := s.employeeRepo.ListByStatus(ctx, types.YunzhijiaEmployeeStatusActive)
	if err != nil {
		return 0, 0, fmt.Errorf("yunzhijia: 查询本地在职员工失败: %w", err)
	}
	newGroups := 0
	if s.permissionGroups != nil {
		targets := s.targetDepartments(active)
		existing, listErr := s.listDepartmentGroupKeys(ctx, targets)
		if listErr != nil {
			return 0, 0, listErr
		}
		newGroups = countMissingDepartmentGroups(targets, existing)
	}
	return newGroups, countTransferred(active, indexActiveEmployees(rows)), nil
}

// fillSummaryCounts 在同步写完后求差：已新建组数按运行前后组集合；调岗
// 人数按 ApplyEmployee 成功结果集合叠加部门变化。组读取失败只记警告，
// 不把已成功的同步改成失败。
func (s *YunzhijiaSyncService) fillSummaryCounts(
	ctx context.Context, run *types.YunzhijiaSyncRun,
	baseline *yzjSummaryBaseline, active []yunzhijia.Employee,
	counters *yzjRunCounters,
) {
	run.TransferredCount = countSuccessfulTransfers(
		active, baseline.oldEmployees, counters.transferred,
	)
	if s.permissionGroups == nil || baseline.existing == nil {
		return
	}
	after, err := s.listDepartmentGroupKeys(ctx, baseline.targets)
	if err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 统计新建权限组数失败: %v", err)
		return
	}
	run.CreatedGroupCount = countCreatedDepartmentGroups(
		baseline.targets, baseline.existing, after,
	)
}

// targetDepartments 按目标租户收集在职员工的非空部门（trim 后去重）。
func (s *YunzhijiaSyncService) targetDepartments(
	active []yunzhijia.Employee,
) map[uint64]map[string]struct{} {
	targets := make(map[uint64]map[string]struct{})
	for _, employee := range active {
		department := strings.TrimSpace(employee.Department)
		if department == "" {
			continue
		}
		tenantID, _ := s.departmentTenant(employee.Department)
		if targets[tenantID] == nil {
			targets[tenantID] = make(map[string]struct{})
		}
		targets[tenantID][department] = struct{}{}
	}
	return targets
}

// listDepartmentGroupKeys 读各目标租户的部门键集合；全员组没有部门键，跳过。
func (s *YunzhijiaSyncService) listDepartmentGroupKeys(
	ctx context.Context, targets map[uint64]map[string]struct{},
) (map[uint64]map[string]struct{}, error) {
	existing := make(map[uint64]map[string]struct{}, len(targets))
	for tenantID := range targets {
		groups, err := s.permissionGroups.ListGroups(ctx, tenantID)
		if err != nil {
			return nil, fmt.Errorf("yunzhijia: 查询权限组失败: %w", err)
		}
		keys := make(map[string]struct{}, len(groups))
		for _, group := range groups {
			key := strings.TrimSpace(group.DepartmentKey)
			if key != "" {
				keys[key] = struct{}{}
			}
		}
		existing[tenantID] = keys
	}
	return existing, nil
}

// indexActiveEmployees 按 open_id 建索引，保留运行前的旧部门与 user_id。
func indexActiveEmployees(
	rows []*types.YunzhijiaEmployee,
) map[string]*types.YunzhijiaEmployee {
	indexed := make(map[string]*types.YunzhijiaEmployee, len(rows))
	for _, row := range rows {
		indexed[row.OpenID] = row
	}
	return indexed
}

// countTransferred 只统计已有本地账号（user_id 非空）、未被封禁且部门
// 发生变化的人，即「部门字段变化的已开号人数」。blocked 员工上游部门变化
// 每轮都会命中，必须跳过，否则会被重复计入调岗数。这是 Preview 的估算
// 口径；Run 按生命周期实际动作计数，见 countSuccessfulTransfers。
func countTransferred(
	active []yunzhijia.Employee,
	oldEmployees map[string]*types.YunzhijiaEmployee,
) int {
	count := 0
	for _, employee := range active {
		old, ok := oldEmployees[employee.OpenID]
		if !ok || old.UserID == nil || old.Blocked {
			continue
		}
		if strings.TrimSpace(old.Department) != strings.TrimSpace(employee.Department) {
			count++
		}
	}
	return count
}

// countSuccessfulTransfers 统计本轮 ApplyEmployee 成功（err=nil）返回
// Updated/Migrated、且部门 trim 后确有变化的人（L4）。组写入失败、封禁等
// 未成功更新的员工不在成功集合里；没想到账的更新也不计调岗。
func countSuccessfulTransfers(
	active []yunzhijia.Employee,
	oldEmployees map[string]*types.YunzhijiaEmployee,
	succeeded map[string]struct{},
) int {
	count := 0
	for _, employee := range active {
		if _, ok := succeeded[employee.OpenID]; !ok {
			continue
		}
		old, ok := oldEmployees[employee.OpenID]
		if !ok {
			continue
		}
		if strings.TrimSpace(old.Department) != strings.TrimSpace(employee.Department) {
			count++
		}
	}
	return count
}

// countMissingDepartmentGroups 统计目标租户里尚不存在的部门组（预检口径）。
func countMissingDepartmentGroups(
	targets, existing map[uint64]map[string]struct{},
) int {
	count := 0
	for tenantID, departments := range targets {
		present := existing[tenantID]
		for department := range departments {
			if _, ok := present[department]; !ok {
				count++
			}
		}
	}
	return count
}

// countCreatedDepartmentGroups 统计运行前不存在、运行后已存在的部门组。
func countCreatedDepartmentGroups(
	targets, before, after map[uint64]map[string]struct{},
) int {
	count := 0
	for tenantID, departments := range targets {
		for department := range departments {
			if _, existed := before[tenantID][department]; existed {
				continue
			}
			if _, created := after[tenantID][department]; created {
				count++
			}
		}
	}
	return count
}
