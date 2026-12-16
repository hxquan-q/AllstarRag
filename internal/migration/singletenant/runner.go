package singletenant

import (
	"context"
	"encoding/json"
	"fmt"

	"gorm.io/gorm"
)

// StepResult 是一次步骤执行的结构化结果；Counts 会写入步骤标记表的 metadata。
type StepResult struct {
	Counts map[string]int64
	Notes  []string
}

// Step 是迁移链中的一个步骤。
//
// Run 必须遵守环境约定：env.DryRun=true 时只读、只打印计划，不写业务数据，
// 也不写步骤标记表。持久化步骤的真实实现（T15–T18）同样要保证幂等，
// 以便中断后重跑。
type Step struct {
	// Name 是稳定的步骤键，写入步骤标记表，禁止改名。
	Name string
	// Title 是给人看的标题。
	Title string
	// Transient 为 true 表示只读检查：每次都执行，不写步骤标记表。
	Transient bool
	// Deletes 为 true 表示该步骤会删除数据；执行前必须通过快照与硬保护检查。
	Deletes bool
	// Implemented 为 false 表示只有注册位，业务实现由后续票补上。
	Implemented bool
	// Preflight 是 markRunning 之前执行的只读确认（如删除清单指纹）；
	// 失败时不改变步骤状态，避免输错确认值把 completed 改成 failed。
	Preflight func(*Env) error
	// Run 执行步骤。dry-run 下必须只读；未实现时可为 nil。
	Run func(ctx context.Context, env *Env) (StepResult, error)
}

// Registry 是按执行顺序排列的步骤集合。
type Registry struct {
	Steps []*Step
}

// Find 按名字查找步骤。
func (r *Registry) Find(name string) (*Step, bool) {
	for _, step := range r.Steps {
		if step.Name == name {
			return step, true
		}
	}
	return nil, false
}

// RunOptions 控制本次运行的范围。
type RunOptions struct {
	// Only 只运行指定步骤；空表示按注册顺序运行全部。
	Only string
	// Rerun 与 Only 搭配，强制重跑已完成步骤。
	Rerun bool
	// Resume 显式接管上次中断（running）的步骤。
	Resume bool
}

// Run 按顺序执行步骤：只读检查每次执行；持久化步骤跳过已完成、重跑失败；
// running 状态必须显式 --resume 接管。任一步失败即停止（AC-20）。
func (r *Registry) Run(ctx context.Context, env *Env, opts RunOptions) error {
	if opts.Rerun && opts.Only == "" {
		return fmt.Errorf("--rerun 只能与单个步骤命令一起使用")
	}
	if !env.DryRun {
		release, err := acquireMigrationLock(env)
		if err != nil {
			return err
		}
		defer release()
		if r.selectsDeleteTenants(opts) {
			bases, probeErr := resolveDeleteLocalBases(env)
			if probeErr != nil {
				return probeErr
			}
			if probeErr := probeLocalBasesWritable(bases); probeErr != nil {
				return probeErr
			}
			if probeErr := probeDeleteMinioStoresReadOnly(ctx, env); probeErr != nil {
				return probeErr
			}
		}
		if err := env.ensureStepsTable(); err != nil {
			return err
		}
	}
	for _, step := range r.Steps {
		if opts.Only != "" && step.Name != opts.Only {
			continue
		}
		if step.Transient && opts.Rerun {
			return fmt.Errorf("步骤 %s 是只读检查，不支持 --rerun", step.Name)
		}
		if err := r.runOne(ctx, env, step, opts); err != nil {
			return err
		}
	}
	return nil
}

// selectsDeleteTenants 判断本次运行选中的步骤是否包含 delete-tenants。
func (r *Registry) selectsDeleteTenants(opts RunOptions) bool {
	if _, ok := r.Find("delete-tenants"); !ok {
		return false
	}
	return opts.Only == "" || opts.Only == "delete-tenants"
}

func (r *Registry) runOne(ctx context.Context, env *Env, step *Step, opts RunOptions) error {
	if step.Name == "snapshot-check" && env.SnapshotPath == "" {
		if env.PreMigration {
			env.Logf("[skip] %s：未提供 --snapshot，dry-run 跳过快照校验", step.Name)
			return nil
		}
		return fmt.Errorf("步骤 %s 需要 --snapshot <清单文件或目录>", step.Name)
	}
	if step.Deletes && !env.DryRun {
		if err := env.requireSnapshot(ctx, step); err != nil {
			return err
		}
		if err := env.checkDeletionGuard(); err != nil {
			return fmt.Errorf("步骤 %s 未通过删除保护检查：%w", step.Name, err)
		}
	}
	if !step.Implemented {
		return r.runNotImplemented(env, step)
	}
	if step.Transient {
		env.Logf("[check] %s：%s", step.Name, step.Title)
		_, err := step.Run(ctx, env)
		return err
	}
	return r.runPersistent(ctx, env, step, opts)
}

// requireSnapshot 是删除类步骤的硬门禁：没有通过校验的快照就拒绝执行。
func (env *Env) requireSnapshot(ctx context.Context, step *Step) error {
	if env.SnapshotPath == "" {
		return fmt.Errorf("步骤 %s 会删除数据，必须先提供 --snapshot 并通过 snapshot-check", step.Name)
	}
	// 删除门禁使用严格口径：库身份/拍摄时间/空目录声明/全量 SHA256。
	previous := env.StrictSnapshot
	env.StrictSnapshot = true
	defer func() { env.StrictSnapshot = previous }()
	if _, err := RunSnapshotCheck(ctx, env); err != nil {
		return fmt.Errorf("步骤 %s 的快照校验未通过：%w", step.Name, err)
	}
	return nil
}

// encodeStepMetadata 把本次计数序列化为步骤 metadata；空计数写 "{}"。
func encodeStepMetadata(counts map[string]int64) string {
	if len(counts) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(counts)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func (r *Registry) runNotImplemented(env *Env, step *Step) error {
	if env.DryRun {
		env.Logf("[todo] %s：%s（尚未实现，dry-run 只登记计划）", step.Name, step.Title)
		return nil
	}
	return fmt.Errorf("步骤 %s（%s）尚未实现；请等 T15–T18 补齐后再 --apply", step.Name, step.Title)
}

func (r *Registry) runPersistent(ctx context.Context, env *Env, step *Step, opts RunOptions) error {
	if env.DryRun {
		env.Logf("[plan] %s：%s（dry-run，不写步骤标记）", step.Name, step.Title)
		result, err := step.Run(ctx, env)
		if err != nil {
			return fmt.Errorf("步骤 %s 计划失败：%w", step.Name, err)
		}
		printResult(env, result)
		return nil
	}
	rec, err := env.loadStep(step.Name)
	if err != nil {
		return err
	}
	if rec != nil && rec.Status == StepStatusCompleted && !opts.Rerun {
		env.Logf("[skip] %s：已完成（finished_at=%s），跳过", step.Name, formatTime(rec.FinishedAt))
		return nil
	}
	if rec != nil && rec.Status == StepStatusRunning && !opts.Resume {
		return fmt.Errorf("步骤 %s 处于 running（可能上次中断）；"+
			"确认没有其他进程后加 --resume 接管", step.Name)
	}
	if rec != nil && rec.Status == StepStatusFailed {
		env.Logf("[resume] %s：上次失败（%s），按可重跑继续", step.Name, truncateForLog(rec.Error))
	}
	if opts.Resume && rec != nil && rec.Status == StepStatusRunning {
		env.Logf("[resume] %s：显式接管 running 步骤", step.Name)
	}
	if step.Preflight != nil {
		if err := step.Preflight(env); err != nil {
			return fmt.Errorf("步骤 %s 前置确认失败（未改变步骤状态）：%w", step.Name, err)
		}
	}
	if err := env.markRunning(step.Name); err != nil {
		return err
	}
	env.Logf("[start] %s：%s", step.Name, step.Title)
	result, err := step.Run(ctx, env)
	if err != nil {
		env.Logf("[fail] %s：%s", step.Name, truncateForLog(err.Error()))
		if markErr := env.markFailed(step.Name, err); markErr != nil {
			return fmt.Errorf("%w（同时记录失败状态出错：%v）", err, markErr)
		}
		return fmt.Errorf("步骤 %s 失败，已停止：%w", step.Name, err)
	}
	printResult(env, result)
	metadata := encodeStepMetadata(result.Counts)
	if err := env.markCompleted(step.Name, metadata); err != nil {
		return err
	}
	env.Logf("[done] %s：完成", step.Name)
	return nil
}

// checkDeletionGuard 是所有删除类步骤的统一起点：受保护空间必须存在。
// 单个目标由步骤实现再逐条调用 AssertNotProtected。
func (env *Env) checkDeletionGuard() error {
	found, err := countProtectedTenants(env.DB)
	if err != nil {
		return err
	}
	if found != int64(len(ProtectedTenantIDs)) {
		return fmt.Errorf("受保护空间缺失：应存在 10000/10024，实际找到 %d 个", found)
	}
	return nil
}

func countProtectedTenants(db *gorm.DB) (int64, error) {
	if db == nil {
		return 0, fmt.Errorf("删除保护检查需要数据库连接")
	}
	var found int64
	err := db.Table("tenants").Where("id IN ?", ProtectedTenantIDs).Count(&found).Error
	if err != nil {
		return 0, fmt.Errorf("读取受保护空间失败：%w", err)
	}
	return found, nil
}

func printResult(env *Env, result StepResult) {
	for _, note := range result.Notes {
		env.Logf("  - %s", note)
	}
	for _, key := range sortedKeys(result.Counts) {
		env.Logf("  [count] %s=%d", key, result.Counts[key])
	}
}

func formatTime(t *string) string {
	if t == nil {
		return "-"
	}
	return *t
}
