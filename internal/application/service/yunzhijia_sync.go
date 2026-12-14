package service

// 云之家员工同步编排：Run 抓取后 upsert 员工并调用账号生命周期，
// Preview 只读地给出计数、空间分布与异常。单运行互斥覆盖两者。
//
// T05 只定义生命周期窄接口并用测试替身验证编排；离职/调岗/再入职的
// 具体账号动作由 T06 实现，后台调度由 T07 包装。Run/Preview 同步返回。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/redis/go-redis/v9"
)

var (
	// ErrSyncRunning 表示已有同步或预检在进行，新的 Run/Preview 直接拒绝。
	ErrSyncRunning = errors.New("yunzhijia: 同步或预检已在进行中")
	// ErrYunzhijiaAccountBanned 由生命周期实现返回：账号被封禁，同步跳过。
	ErrYunzhijiaAccountBanned = errors.New("yunzhijia: 账号已封禁")
	// ErrYunzhijiaLocalUserMissing 由生命周期实现返回：关联本地用户不存在。
	ErrYunzhijiaLocalUserMissing = errors.New("yunzhijia: 关联本地用户不存在")
)

// YunzhijiaPreviewResult 是管理员预检的只读结果。
// NewGroupCount / TransferredCount 是本次同步预计会新建的部门组数与调岗人数。
type YunzhijiaPreviewResult struct {
	ActiveCount        int                          `json:"active_count"`
	InactiveCount      int                          `json:"inactive_count"`
	TenantDefaultCount int                          `json:"tenant_default_count"`
	TenantHRCount      int                          `json:"tenant_hr_count"`
	NewGroupCount      int                          `json:"new_group_count"`
	TransferredCount   int                          `json:"transferred_count"`
	Anomalies          []types.YunzhijiaSyncAnomaly `json:"anomalies"`
}

// YunzhijiaSyncService 编排一轮员工同步或预检。
type YunzhijiaSyncService struct {
	cfg          *config.YunzhijiaSSOConfig
	client       yunzhijia.Client
	employeeRepo interfaces.YunzhijiaEmployeeRepository
	runRepo      interfaces.YunzhijiaSyncRunRepository
	lifecycle    interfaces.YunzhijiaAccountLifecycle
	// singleTenant 只决定员工的目标租户映射（T10）；nil 时走旧映射。
	singleTenant interfaces.SingleTenantService
	// permissionGroups 用于只读统计新建组数；nil 时计数为 0（T11）。
	permissionGroups interfaces.PermissionGroupAdminRepository
	tenantService    interfaces.TenantService
	redis            redis.UniversalClient
	running          atomic.Bool
}

const (
	yunzhijiaSyncLockKey   = "weknora-yunzhijia-sync-lock"
	yunzhijiaSyncLockLease = 2 * time.Minute
	yunzhijiaSyncLockRenew = 30 * time.Second
)

// NewYunzhijiaSyncService 构造同步服务。
func NewYunzhijiaSyncService(
	cfg *config.YunzhijiaSSOConfig,
	client yunzhijia.Client,
	employeeRepo interfaces.YunzhijiaEmployeeRepository,
	runRepo interfaces.YunzhijiaSyncRunRepository,
	lifecycle interfaces.YunzhijiaAccountLifecycle,
) *YunzhijiaSyncService {
	return &YunzhijiaSyncService{
		cfg:          cfg,
		client:       client,
		employeeRepo: employeeRepo,
		runRepo:      runRepo,
		lifecycle:    lifecycle,
	}
}

// WithSingleTenantService 注入单租户外壳开关（T10）。只影响员工的目标租户
// 映射；权限组写入与开关无关（D41）。
func (s *YunzhijiaSyncService) WithSingleTenantService(
	svc interfaces.SingleTenantService,
) *YunzhijiaSyncService {
	s.singleTenant = svc
	return s
}

// WithTenantService 注入空间服务，供同步前校验配置目标空间存在。
// 单测可继续用窄生命周期替身构造服务，生产容器必须注入。
func (s *YunzhijiaSyncService) WithTenantService(tenantService interfaces.TenantService) {
	s.tenantService = tenantService
}

// WithRedisClient 注入 Redis 后可跨进程互斥；没有 Redis 时退化为进程内互斥。
func (s *YunzhijiaSyncService) WithRedisClient(client redis.UniversalClient) {
	s.redis = client
}

// Run 执行一轮同步并同步返回运行记录。
// trigger 由调用方给出（manual / startup / cron）；enabled 开关不影响手动同步。
func (s *YunzhijiaSyncService) Run(
	ctx context.Context, trigger types.YunzhijiaSyncTrigger,
) (*types.YunzhijiaSyncRun, error) {
	if !s.running.CompareAndSwap(false, true) {
		return nil, ErrSyncRunning
	}
	defer s.running.Store(false)

	var run *types.YunzhijiaSyncRun
	err := s.withDistributedLock(ctx, func(lockCtx context.Context) error {
		var runErr error
		run, runErr = s.run(lockCtx, trigger)
		return runErr
	})
	return run, err
}

func (s *YunzhijiaSyncService) run(
	ctx context.Context, trigger types.YunzhijiaSyncTrigger,
) (*types.YunzhijiaSyncRun, error) {
	run, err := s.startRun(ctx, trigger)
	if err != nil {
		return nil, err
	}
	// AC-20：开始日志只记录触发方式与运行 id，不打印员工姓名/名单/ticket；
	// 完成日志由调度器带计数与耗时。
	logger.Infof(ctx, "[Yunzhijia] 同步开始（trigger=%s, run=%d）", trigger, run.ID)
	fetched, err := s.fetchAll(ctx)
	if err != nil {
		return s.failRun(ctx, run, err)
	}
	plan := s.buildPlan(fetched)
	now := time.Now()
	run.ActiveCount = len(fetched.active)
	run.InactiveCount = len(fetched.inactive)

	baseline := s.captureSummaryBaseline(ctx, plan.active)

	counters := &yzjRunCounters{}
	anomalies := append([]types.YunzhijiaSyncAnomaly(nil), plan.anomalies...)
	for _, employee := range plan.active {
		anomalies = append(anomalies, s.applyActive(ctx, employee, now, counters)...)
	}
	for _, employee := range plan.inactive {
		anomalies = append(anomalies, s.applyInactive(ctx, employee, now, counters)...)
	}
	// 先把已发生的账号计数落进运行记录，后续步骤失败时失败记录也能反映
	// 实际开号/更新/停用/迁移人数。
	run.CreatedCount = counters.created
	run.UpdatedCount = counters.updated
	run.DisabledCount = counters.disabled
	run.MigratedCount = counters.migrated
	missingAnomalies, err := s.applyMissingActive(ctx, fetched, now, counters)
	if err != nil {
		return s.failRun(ctx, run, err)
	}
	anomalies = append(anomalies, missingAnomalies...)
	if err := context.Cause(ctx); err != nil {
		return s.failRun(ctx, run, err)
	}
	s.fillSummaryCounts(ctx, run, baseline, plan.active, counters)

	encoded, err := marshalAnomalies(anomalies)
	if err != nil {
		return s.failRun(ctx, run, err)
	}
	run.Status = types.YunzhijiaSyncStatusSuccess
	run.CreatedCount = counters.created
	run.UpdatedCount = counters.updated
	run.DisabledCount = counters.disabled
	run.MigratedCount = counters.migrated
	run.Anomalies = encoded
	run.AnomalyCount = len(anomalies)
	if err := s.finishRun(ctx, run); err != nil {
		return run, err
	}
	return run, nil
}

// Preview 只抓取、校验、计数并写一条 trigger=preview 运行记录，
// 不写员工记录、不调用账号生命周期。enabled=false 时仍可用。
func (s *YunzhijiaSyncService) Preview(
	ctx context.Context,
) (*YunzhijiaPreviewResult, error) {
	if !s.running.CompareAndSwap(false, true) {
		return nil, ErrSyncRunning
	}
	defer s.running.Store(false)

	var result *YunzhijiaPreviewResult
	err := s.withDistributedLock(ctx, func(lockCtx context.Context) error {
		var previewErr error
		result, previewErr = s.preview(lockCtx)
		return previewErr
	})
	return result, err
}

func (s *YunzhijiaSyncService) preview(
	ctx context.Context,
) (*YunzhijiaPreviewResult, error) {
	run, err := s.startRun(ctx, types.YunzhijiaSyncTriggerPreview)
	if err != nil {
		return nil, err
	}
	fetched, err := s.fetchAll(ctx)
	if err != nil {
		_, retErr := s.failRun(ctx, run, err)
		return nil, retErr
	}
	plan := s.buildPlan(fetched)
	result := &YunzhijiaPreviewResult{
		ActiveCount:   len(fetched.active),
		InactiveCount: len(fetched.inactive),
		Anomalies:     append([]types.YunzhijiaSyncAnomaly{}, plan.anomalies...),
	}
	for _, employee := range plan.active {
		tenantID, _ := s.departmentTenant(employee.Department)
		if tenantID == s.cfg.TenantHR {
			result.TenantHRCount++
		} else {
			result.TenantDefaultCount++
		}
	}
	// 摘要计数只用于展示：读取失败时记警告、两计数保持 0，
	// 与 Run 的 B8 同口径，不把整次预检改成失败。
	newGroups, transferred, err := s.previewSummaryCounts(ctx, plan.active)
	if err != nil {
		logger.Warnf(ctx, "[Yunzhijia] 预检摘要计数读取失败，按 0 展示: %v", err)
	} else {
		result.NewGroupCount = newGroups
		result.TransferredCount = transferred
	}

	encoded, err := marshalAnomalies(plan.anomalies)
	if err != nil {
		_, retErr := s.failRun(ctx, run, err)
		return nil, retErr
	}
	run.Status = types.YunzhijiaSyncStatusSuccess
	run.ActiveCount = result.ActiveCount
	run.InactiveCount = result.InactiveCount
	run.Anomalies = encoded
	run.AnomalyCount = len(plan.anomalies)
	if err := s.finishRun(ctx, run); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *YunzhijiaSyncService) withDistributedLock(
	ctx context.Context, fn func(context.Context) error,
) error {
	if s.redis == nil {
		return fn(ctx)
	}
	acquired, err := redislock.WithTryRenewableLock(
		ctx, s.redis, yunzhijiaSyncLockKey, yunzhijiaSyncLockLease, yunzhijiaSyncLockRenew, fn,
	)
	if err != nil {
		return err
	}
	if !acquired {
		return ErrSyncRunning
	}
	return nil
}

// applyActive upsert 在职员工，重新读出库内行后判断 blocked 并交给生命周期。
// 单条失败只记异常，不影响其他人。
//
// blocked 记录整条跳过：先按 open_id 读取现有行，已 blocked 时不做 upsert，
// 避免同步字段写回被禁止重建的行（AC-10 / AC-11）。
func (s *YunzhijiaSyncService) applyActive(
	ctx context.Context, employee yunzhijia.Employee, now time.Time,
	counters *yzjRunCounters,
) []types.YunzhijiaSyncAnomaly {
	if anomaly, skip := s.blockedBeforeUpsert(ctx, employee); skip {
		return []types.YunzhijiaSyncAnomaly{*anomaly}
	}
	row := s.employeeRow(employee, types.YunzhijiaEmployeeStatusActive, now)
	persisted, anomaly := s.persistAndReload(ctx, row)
	if anomaly != nil {
		return []types.YunzhijiaSyncAnomaly{*anomaly}
	}
	if persisted.Blocked {
		return []types.YunzhijiaSyncAnomaly{blockedSkippedAnomaly(persisted)}
	}
	result, err := s.lifecycle.ApplyEmployee(ctx, persisted)
	// 先计数再记异常：账号已开但后续步骤失败时返回 Created+err，开号数
	// 不能少算；返回 None 时 add 自然不计（L2）。
	counters.add(result)
	// 只有生命周期成功（err=nil）返回 Updated/Migrated 才算调岗候选；组写入
	// 失败、封禁等不计（L4）。部门是否真的变化由 fillSummaryCounts 叠加判断。
	if err == nil && (result == types.YunzhijiaAccountResultUpdated ||
		result == types.YunzhijiaAccountResultMigrated) {
		counters.markTransferred(employee.OpenID)
	}
	if err != nil {
		return []types.YunzhijiaSyncAnomaly{lifecycleAnomaly(persisted, err)}
	}
	return nil
}

// applyInactive 同样先看现有行：blocked 记录不 upsert、不收敛状态，直接
// 记 blocked_skipped。missing-active 收敛也走这里，因此不会改写 blocked 行。
func (s *YunzhijiaSyncService) applyInactive(
	ctx context.Context, employee yunzhijia.Employee, now time.Time,
	counters *yzjRunCounters,
) []types.YunzhijiaSyncAnomaly {
	if anomaly, skip := s.blockedBeforeUpsert(ctx, employee); skip {
		return []types.YunzhijiaSyncAnomaly{*anomaly}
	}
	row := s.employeeRow(employee, types.YunzhijiaEmployeeStatusInactive, now)
	persisted, anomaly := s.persistAndReload(ctx, row)
	if anomaly != nil {
		return []types.YunzhijiaSyncAnomaly{*anomaly}
	}
	if persisted.Blocked {
		return []types.YunzhijiaSyncAnomaly{blockedSkippedAnomaly(persisted)}
	}
	result, err := s.lifecycle.ApplyInactive(ctx, persisted)
	if err != nil {
		return []types.YunzhijiaSyncAnomaly{lifecycleAnomaly(persisted, err)}
	}
	counters.add(result)
	return nil
}

// blockedBeforeUpsert 读取现有员工行，判断是否必须在 upsert 之前整条跳过。
// 查询失败返回 provision_failed 异常；已 blocked 返回 blocked_skipped。
func (s *YunzhijiaSyncService) blockedBeforeUpsert(
	ctx context.Context, employee yunzhijia.Employee,
) (*types.YunzhijiaSyncAnomaly, bool) {
	existing, err := s.employeeRepo.GetByOpenID(ctx, employee.OpenID)
	if err != nil {
		anomaly := provisionFailedAnomaly(&types.YunzhijiaEmployee{
			OpenID: employee.OpenID,
			Name:   employee.Name,
		}, err.Error())
		return &anomaly, true
	}
	if existing != nil && existing.Blocked {
		anomaly := blockedSkippedAnomaly(existing)
		return &anomaly, true
	}
	return nil, false
}

// applyMissingActive 处理「本地 active、但本轮上游 active/inactive 两批
// 名单都没有」的员工：两批都完整抓取时，这些人按离职收敛（AC-11）。
//
// 在职列表出现重复 open_id 时不执行：去重后条数仍等于 total，但实际
// 漏了人，不能据此判定缺席者离职（INV-9）。active total=0 已由抓取阶段
// 整轮拒绝，不会误判全员。
func (s *YunzhijiaSyncService) applyMissingActive(
	ctx context.Context, fetched *yzjFetched, now time.Time,
	counters *yzjRunCounters,
) ([]types.YunzhijiaSyncAnomaly, error) {
	activeSeen := make(map[string]struct{}, len(fetched.active))
	for _, employee := range fetched.active {
		if _, dup := activeSeen[employee.OpenID]; dup {
			return nil, nil
		}
		activeSeen[employee.OpenID] = struct{}{}
	}

	fetchedSeen := make(map[string]struct{}, len(fetched.active)+len(fetched.inactive))
	for _, employee := range fetched.active {
		fetchedSeen[employee.OpenID] = struct{}{}
	}
	for _, employee := range fetched.inactive {
		fetchedSeen[employee.OpenID] = struct{}{}
	}

	rows, err := s.employeeRepo.ListByStatus(ctx, types.YunzhijiaEmployeeStatusActive)
	if err != nil {
		return nil, fmt.Errorf("yunzhijia: 查询本地在职员工失败: %w", err)
	}
	var anomalies []types.YunzhijiaSyncAnomaly
	for _, row := range rows {
		if _, seen := fetchedSeen[row.OpenID]; seen {
			continue
		}
		// blocked 行状态不变，不参与缺席收敛，也不记 local_active_missing：
		// 直接交给 applyInactive 记一条 blocked_skipped，避免每轮重复两条异常。
		if row.Blocked {
			anomalies = append(
				anomalies, s.applyInactive(ctx, yzjEmployeeFromRow(row), now, counters)...,
			)
			continue
		}
		anomalies = append(anomalies, types.YunzhijiaSyncAnomaly{
			Kind:   types.YunzhijiaAnomalyLocalActiveMissing,
			OpenID: row.OpenID,
			Name:   row.Name,
			Detail: "本地在职员工不在本轮上游名单，按离职处理",
		})
		anomalies = append(
			anomalies, s.applyInactive(ctx, yzjEmployeeFromRow(row), now, counters)...,
		)
	}
	return anomalies, nil
}

// yzjEmployeeFromRow 用本地行构造离职处理入参：本轮上游没有该员工，
// 沿用库里已有的姓名、部门与手机号，避免 upsert 清空同步字段。
func yzjEmployeeFromRow(row *types.YunzhijiaEmployee) yunzhijia.Employee {
	employee := yunzhijia.Employee{
		OpenID:     row.OpenID,
		Name:       row.Name,
		Department: row.Department,
	}
	if row.Mobile != nil {
		employee.Mobile = *row.Mobile
	}
	return employee
}

// persistAndReload 先 upsert 同步字段，再从仓储读出完整行。
// 必须用读出的行判断 blocked/user_id/disabled_by_sync，不能用上游入参。
func (s *YunzhijiaSyncService) persistAndReload(
	ctx context.Context, row *types.YunzhijiaEmployee,
) (*types.YunzhijiaEmployee, *types.YunzhijiaSyncAnomaly) {
	if err := s.employeeRepo.UpsertByOpenID(ctx, row); err != nil {
		anomaly := provisionFailedAnomaly(row, err.Error())
		return nil, &anomaly
	}
	persisted, err := s.employeeRepo.GetByOpenID(ctx, row.OpenID)
	if err != nil {
		anomaly := provisionFailedAnomaly(row, err.Error())
		return nil, &anomaly
	}
	if persisted == nil {
		anomaly := provisionFailedAnomaly(row, "upsert 后未读到员工记录")
		return nil, &anomaly
	}
	return persisted, nil
}

func blockedSkippedAnomaly(row *types.YunzhijiaEmployee) types.YunzhijiaSyncAnomaly {
	return types.YunzhijiaSyncAnomaly{
		Kind:   types.YunzhijiaAnomalyBlockedSkipped,
		OpenID: row.OpenID,
		Name:   row.Name,
		UserID: derefString(row.UserID),
		Detail: "员工已删除并禁止重建，同步跳过",
	}
}

func provisionFailedAnomaly(
	row *types.YunzhijiaEmployee, detail string,
) types.YunzhijiaSyncAnomaly {
	return types.YunzhijiaSyncAnomaly{
		Kind:   types.YunzhijiaAnomalyProvisionFailed,
		OpenID: row.OpenID,
		Name:   row.Name,
		UserID: derefString(row.UserID),
		Detail: detail,
	}
}

// lifecycleAnomaly 把生命周期返回的哨兵映射为对应异常类型。
func lifecycleAnomaly(
	row *types.YunzhijiaEmployee, err error,
) types.YunzhijiaSyncAnomaly {
	kind := types.YunzhijiaAnomalyProvisionFailed
	switch {
	case errors.Is(err, ErrYunzhijiaAccountBanned):
		kind = types.YunzhijiaAnomalyBannedSkipped
	case errors.Is(err, ErrYunzhijiaLocalUserMissing):
		kind = types.YunzhijiaAnomalyLocalUserMissing
	}
	return types.YunzhijiaSyncAnomaly{
		Kind:   kind,
		OpenID: row.OpenID,
		Name:   row.Name,
		UserID: derefString(row.UserID),
		Detail: err.Error(),
	}
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// startRun 先写入 running 记录，保证整轮失败时也留下痕迹。
func (s *YunzhijiaSyncService) startRun(
	ctx context.Context, trigger types.YunzhijiaSyncTrigger,
) (*types.YunzhijiaSyncRun, error) {
	run := &types.YunzhijiaSyncRun{Trigger: trigger, StartedAt: time.Now()}
	if err := s.runRepo.CreateRunning(ctx, run); err != nil {
		return nil, fmt.Errorf("yunzhijia: 写入同步运行记录失败: %w", err)
	}
	return run, nil
}

// finishRun 写入结束状态、计数与异常。
func (s *YunzhijiaSyncService) finishRun(
	ctx context.Context, run *types.YunzhijiaSyncRun,
) error {
	now := time.Now()
	run.FinishedAt = &now
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.runRepo.Finish(finishCtx, run); err != nil {
		return fmt.Errorf("yunzhijia: 更新同步运行记录失败: %w", err)
	}
	return nil
}

// failRun 把整轮失败写进运行记录；Finish 自身失败时与原始错误合并返回。
func (s *YunzhijiaSyncService) failRun(
	ctx context.Context, run *types.YunzhijiaSyncRun, cause error,
) (*types.YunzhijiaSyncRun, error) {
	now := time.Now()
	run.Status = types.YunzhijiaSyncStatusFailed
	run.FinishedAt = &now
	run.ErrorSummary = cause.Error()
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.runRepo.Finish(finishCtx, run); err != nil {
		return run, errors.Join(cause, fmt.Errorf("yunzhijia: 更新失败运行记录失败: %w", err))
	}
	return run, cause
}

// marshalAnomalies 把异常清单编码为运行记录的 JSON 列；
// 没有异常时保持为空，由 omitempty 省略。
func marshalAnomalies(anomalies []types.YunzhijiaSyncAnomaly) (types.JSON, error) {
	if len(anomalies) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(anomalies)
	if err != nil {
		return nil, fmt.Errorf("yunzhijia: 序列化同步异常失败: %w", err)
	}
	return types.JSON(data), nil
}

// logYunzhijiaSyncCompleted 记录一轮同步完成（AC-20）：触发方式、运行 id、
// 计数与耗时；不打印姓名、名单或 ticket。调度器与手动同步共用同一格式。
func logYunzhijiaSyncCompleted(ctx context.Context, run *types.YunzhijiaSyncRun) {
	if run == nil {
		return
	}
	logger.Infof(ctx,
		"[Yunzhijia] 同步完成（trigger=%s, run=%d）：active=%d inactive=%d created=%d "+
			"updated=%d disabled=%d migrated=%d anomalies=%d 耗时=%s",
		run.Trigger, run.ID, run.ActiveCount, run.InactiveCount, run.CreatedCount,
		run.UpdatedCount, run.DisabledCount, run.MigratedCount, run.AnomalyCount,
		yunzhijiaRunDuration(run))
}
