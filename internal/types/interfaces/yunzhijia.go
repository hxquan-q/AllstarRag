package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// YunzhijiaEmployeeRepository 持久化云之家员工目录（open_id 与本地账号的映射）。
//
// 查询“不存在”返回 (nil, nil)，由服务层决定是“账号开通中”还是其它口径；
// 写操作找不到目标行时返回 repository.ErrYunzhijiaEmployeeNotFound。
type YunzhijiaEmployeeRepository interface {
	// UpsertByOpenID 按 open_id 插入或更新同步字段。
	// 不覆盖本地状态：user_id、disabled_by_sync、blocked、blocked_at、
	// blocked_by 由本地流程维护。
	UpsertByOpenID(ctx context.Context, employee *types.YunzhijiaEmployee) error

	// GetByOpenID 按云之家 open_id 查询；不存在返回 (nil, nil)。
	GetByOpenID(ctx context.Context, openID string) (*types.YunzhijiaEmployee, error)

	// GetByUserID 按本地 users.id 查询；不存在返回 (nil, nil)。
	GetByUserID(ctx context.Context, userID string) (*types.YunzhijiaEmployee, error)

	// SetUserID 在本地账号创建成功后回填 employee.user_id。
	// 目标行不存在时返回 repository.ErrYunzhijiaEmployeeNotFound。
	SetUserID(ctx context.Context, openID, userID string) error

	// FindActiveByName 返回所有 status=active 的同名记录（含 blocked），
	// 供登录时区分 0 条 / 1 条 / 多条 / blocked。按 id 升序。
	FindActiveByName(ctx context.Context, name string) ([]*types.YunzhijiaEmployee, error)

	// ListByStatus 返回指定状态的员工记录，按 id 升序。
	ListByStatus(ctx context.Context, status types.YunzhijiaEmployeeStatus) ([]*types.YunzhijiaEmployee, error)

	// ListBlocked 返回 blocked=true 的记录，按 blocked_at 倒序。
	ListBlocked(ctx context.Context) ([]*types.YunzhijiaEmployee, error)

	// ListPage 按筛选与分页条件返回员工明细，排序 status ASC, last_synced_at DESC, id DESC。
	// 同时返回筛选后的总数 total，与当页记录使用同一套筛选条件。
	ListPage(
		ctx context.Context, filter types.YunzhijiaEmployeeListFilter,
	) ([]*types.YunzhijiaEmployee, int64, error)

	// MarkBlocked 把指定 open_id 置为禁止重建：blocked=true、
	// 写入 blocked_at/blocked_by，保留 user_id 供审计；解除
	// 禁止重建（Unblock）时再清空 user_id。
	MarkBlocked(ctx context.Context, openID, blockedBy string) error

	// Unblock 解除禁止重建：blocked=false、清空 blocked_at/blocked_by/user_id，
	// 下一轮同步可重建账号。重复调用（已解除）返回
	// repository.ErrYunzhijiaEmployeeNotFound，管理端按 404 处理。
	Unblock(ctx context.Context, openID string) error

	// SetDisabledBySync 设置 disabled_by_sync 标记（不修改 status）。
	SetDisabledBySync(ctx context.Context, openID string, disabled bool) error
}

// YunzhijiaAccountLifecycle 承接一轮同步后的账号动作。
//
// T05 只定义窄接口并用测试替身驱动同步编排；真实的开号/停用/恢复/
// 调岗实现由 T06 提供。实现方拿到的 employee 必须是 upsert 之后从
// 仓储重新读出的行，其中 user_id / disabled_by_sync / blocked 等本地
// 字段不能被上游入参覆盖。
type YunzhijiaAccountLifecycle interface {
	// ApplyEmployee 处理上游在职员工：首次开号、再入职恢复或调岗。
	// 返回本轮实际动作（created/updated/migrated/none），供 Run 计数。
	// 账号被封禁时返回哨兵 ErrYunzhijiaAccountBanned；
	// 关联本地用户缺失时返回 ErrYunzhijiaLocalUserMissing。
	ApplyEmployee(
		ctx context.Context, employee *types.YunzhijiaEmployee,
	) (types.YunzhijiaAccountResult, error)
	// ApplyInactive 处理上游离职员工：停用账号并作废会话。
	// 只有真正停用账号时返回 disabled，其余情况返回 none。
	ApplyInactive(
		ctx context.Context, employee *types.YunzhijiaEmployee,
	) (types.YunzhijiaAccountResult, error)
}

// YunzhijiaEmployeeState 由管理端账号动作反向标记员工目录（T06）。
//
// 封禁 / 人工停用后必须把 disabled_by_sync 置 false，避免下一轮同步把
// 账号当成「同步停用」自动恢复；删除授权通过后必须先标 blocked，再执行
// 墓碑化，防止同步重建账号。实现为空依赖时调用方保持旧行为。
type YunzhijiaEmployeeState interface {
	// MarkAdminDisabled 清除员工的 disabled_by_sync 标记，并返回清除前的
	// 值；员工目录没有对应用户时按未标记处理。返回值供封禁失败时补偿，
	// 避免留下「已同步停用但标记已清」的不可恢复态。
	MarkAdminDisabled(ctx context.Context, userID string) (wasDisabled bool, err error)
	// RestoreAdminDisabled 把 disabled_by_sync 恢复为封禁前的值。仅在
	// 封禁事务失败时用于补偿；wasDisabled=false 时为空操作。
	RestoreAdminDisabled(ctx context.Context, userID string, wasDisabled bool) error
	// MarkBlockedAfterPurge 在墓碑化之前把员工置为禁止重建。
	MarkBlockedAfterPurge(ctx context.Context, userID, actorID string) error
}

// YunzhijiaLoginService 处理云之家 ticket 免登录。
//
// 业务拒绝（无效 ticket、同名、离职/封禁、配置不可用等）通过返回
// Success=false 的 LoginResponse 表达，error 为 nil；只有未预期的
// 内部错误才返回 error。
type YunzhijiaLoginService interface {
	Login(ctx context.Context, ticket string) (*types.LoginResponse, error)
}

// YunzhijiaSyncRunRepository 持久化同步运行记录，供管理端状态页读取。
// 首版只增不删，Latest/ListRecent 按 started_at 倒序取最近记录。
type YunzhijiaSyncRunRepository interface {
	// CreateRunning 写入一条 running 记录并把自增 id 回填到 run。
	CreateRunning(ctx context.Context, run *types.YunzhijiaSyncRun) error

	// Finish 按 run.ID 更新结束状态、计数、异常与错误摘要。
	// 目标记录不存在时返回 repository.ErrYunzhijiaSyncRunNotFound。
	Finish(ctx context.Context, run *types.YunzhijiaSyncRun) error

	// Latest 返回最近一条运行记录；没有记录时返回 (nil, nil)。
	Latest(ctx context.Context) (*types.YunzhijiaSyncRun, error)

	// ListRecent 返回最近 limit 条记录（limit<=0 时按 20 条）；
	// 按 started_at 倒序、同时间按 id 倒序。
	ListRecent(ctx context.Context, limit int) ([]*types.YunzhijiaSyncRun, error)
}
