package singletenant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrNotImplemented 表示该步骤已注册，但业务实现留给后续票（T15–T18）。
var ErrNotImplemented = errors.New("步骤尚未实现")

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
	// Optional 为 true 表示缺少必需参数时在 dry-run 链中跳过并提示。
	Optional bool
	// Deletes 为 true 表示该步骤会删除数据；执行前必须过硬保护检查。
	Deletes bool
	// Implemented 为 false 表示只有注册位，业务实现由后续票补上。
	Implemented bool
	// Run 执行步骤。dry-run 下必须只读。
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
	// From 从指定步骤开始运行（含）；空表示从头开始。
	From string
	// Rerun 与 Only 搭配，强制重跑已完成步骤。
	Rerun bool
}

// Run 按顺序执行步骤：只读检查每次执行；持久化步骤跳过已完成、重跑失败/中断。
// 任一步失败即停止（AC-20）。
func (r *Registry) Run(ctx context.Context, env *Env, opts RunOptions) error {
	if opts.Rerun && opts.Only == "" {
		return fmt.Errorf("--rerun 只能与单个步骤命令一起使用")
	}
	started := opts.From == ""
	for _, step := range r.Steps {
		if opts.Only != "" && step.Name != opts.Only {
			continue
		}
		if !started {
			started = step.Name == opts.From
			if !started {
				continue
			}
		}
		if step.Transient && opts.Rerun {
			return fmt.Errorf("步骤 %s 是只读检查，不支持 --rerun", step.Name)
		}
		if err := r.runOne(ctx, env, step, opts); err != nil {
			return err
		}
	}
	if !started {
		return fmt.Errorf("找不到起始步骤 %q", opts.From)
	}
	return nil
}

func (r *Registry) runOne(ctx context.Context, env *Env, step *Step, opts RunOptions) error {
	if step.Optional && env.SnapshotPath == "" {
		env.Logf("[skip] %s：未提供 --snapshot，本次跳过快照校验", step.Name)
		return nil
	}
	if step.Deletes && !env.DryRun {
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
	if !env.StepsTableExists() {
		return fmt.Errorf("步骤标记表 %s 不存在；请先执行数据库迁移（或去掉 --skip-migrations）",
			StepsTable)
	}
	rec, err := env.loadStep(step.Name)
	if err != nil {
		return err
	}
	if rec != nil && rec.Status == StepStatusCompleted && !opts.Rerun {
		env.Logf("[skip] %s：已完成（finished_at=%s），跳过", step.Name, formatTime(rec.FinishedAt))
		return nil
	}
	if rec != nil && rec.Status != StepStatusCompleted {
		env.Logf("[resume] %s：上次状态 %s（%s），按可重跑继续",
			step.Name, rec.Status, truncateForLog(rec.Error))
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
	metadata := "{}"
	if len(result.Counts) > 0 {
		if raw, marshalErr := json.Marshal(result.Counts); marshalErr == nil {
			metadata = string(raw)
		}
	}
	if err := env.markCompleted(step.Name, metadata); err != nil {
		return err
	}
	env.Logf("[done] %s：完成", step.Name)
	return nil
}

// checkDeletionGuard 是所有删除类步骤的统一起点：受保护空间必须存在，
// 且不得出现在本次删除目标里。单个目标由步骤实现再逐条调用 AssertNotProtected。
func (env *Env) checkDeletionGuard() error {
	if env.DB == nil {
		return nil
	}
	var found int64
	err := env.DB.Table("tenants").Where("id IN ?", ProtectedTenantIDs).Count(&found).Error
	if err != nil {
		return fmt.Errorf("读取受保护空间失败：%w", err)
	}
	if found != int64(len(ProtectedTenantIDs)) {
		return fmt.Errorf("受保护空间缺失：应存在 10000/10024，实际找到 %d 个", found)
	}
	return nil
}

func printResult(env *Env, result StepResult) {
	for _, note := range result.Notes {
		env.Logf("  - %s", note)
	}
	for _, key := range sortedKeys(result.Counts) {
		env.Logf("  [count] %s=%d", key, result.Counts[key])
	}
}

func formatTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}
