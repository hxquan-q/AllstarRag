package singletenant

import (
	"context"
	"fmt"
)

// DefaultRegistry 返回迁移链的固定顺序。
//
// 顺序对应计划 §8.1.1：快照校验通过后才做数据迁移，最后 verify。
// T15–T18 只替换对应步骤的 Run 与 Implemented，不改步骤名。
func DefaultRegistry() *Registry {
	return &Registry{Steps: []*Step{
		{
			Name:        "preflight",
			Title:       "预检：受保护/源空间、目标计数、唯一冲突",
			Transient:   true,
			Implemented: true,
			Run:         RunPreflight,
		},
		{
			Name:        "snapshot-check",
			Title:       "校验快照清单（DB dump / 文件目录 / 向量）",
			Transient:   true,
			Optional:    true,
			Implemented: true,
			Run:         RunSnapshotCheck,
		},
		{
			Name:        "migrate-models",
			Title:       "10001 的 41 个 + 10022 的 2 个模型迁到 10024（T15）",
			Implemented: false,
			Run:         stubStep("migrate-models", "T15"),
		},
		{
			Name:        "migrate-10022",
			Title:       "10022 的 KB/文档/切片/资源/agent 重归属（T16）",
			Implemented: false,
			Run:         stubStep("migrate-10022", "T16"),
		},
		{
			Name:        "bootstrap-groups",
			Title:       "创建全员组/部门组并绑定现有 KB 与 agent（T17）",
			Implemented: false,
			Run:         stubStep("bootstrap-groups", "T17"),
		},
		{
			Name:        "merge-users",
			Title:       "外部账号与 10022 成员并入 10024（T17）",
			Implemented: false,
			Run:         stubStep("merge-users", "T17"),
		},
		{
			Name:        "transfer-owner",
			Title:       "把 10024 owner 交接给 lhg，原 owner 降 admin（T17）",
			Implemented: false,
			Run:         stubStep("transfer-owner", "T17"),
		},
		{
			Name:        "delete-tenants",
			Title:       "删除除 10000/10024 外的全部空间（T18，硬保护）",
			Deletes:     true,
			Implemented: false,
			Run:         stubStep("delete-tenants", "T18"),
		},
		{
			Name:        "verify",
			Title:       "残留 SQL=0、逐表计数、向量抽样",
			Transient:   true,
			Implemented: true,
			Run:         RunVerify,
		},
	}}
}

func stubStep(stepName, ticket string) func(context.Context, *Env) (StepResult, error) {
	return func(context.Context, *Env) (StepResult, error) {
		return StepResult{}, fmt.Errorf("%w：%s 由 %s 实现", ErrNotImplemented, stepName, ticket)
	}
}
