package singletenant

// DefaultRegistry 返回迁移链的固定顺序。
//
// 顺序对应计划 §8.1.1：快照校验通过后才做数据迁移，最后 verify。
// T15–T18 只替换对应步骤的 Run 与 Implemented，不改步骤名。
func DefaultRegistry() *Registry {
	return &Registry{Steps: []*Step{
		{
			Name:        "preflight",
			Title:       "预检：schema 版本、受保护/源空间、目标计数、唯一冲突",
			Transient:   true,
			Implemented: true,
			Run:         RunPreflight,
		},
		{
			Name:        "snapshot-check",
			Title:       "校验快照清单（DB dump / 文件目录 / 向量）",
			Transient:   true,
			Implemented: true,
			Run:         RunSnapshotCheck,
		},
		{
			Name:        "migrate-models",
			Title:       "10001 的 41 个 + 10022 的 2 个模型迁到 10024（T15）",
			Implemented: true,
			Run:         RunMigrateModels,
		},
		{
			Name:        "migrate-10022",
			Title:       "10022 的 KB/文档/切片/资源/agent 重归属（T16）",
			Implemented: true,
			Run:         RunMigrate10022,
		},
		{
			Name:        "bootstrap-groups",
			Title:       "创建全员组并绑定现有 KB 与 agent（T16）",
			Implemented: true,
			Run:         RunBootstrapGroups,
		},
		{
			Name:        "merge-users",
			Title:       "外部账号与 10022 成员并入 10024（T17）",
			Implemented: true,
			Run:         RunMergeUsers,
		},
		{
			Name:        "transfer-owner",
			Title:       "把 10024 owner 交接给主管理员，原 owner 降 admin（T17）",
			Implemented: true,
			Run:         RunTransferOwner,
		},
		{
			Name:        "delete-tenants",
			Title:       "删除除 10000/10024 外的全部空间（T18，快照+硬保护）",
			Deletes:     true,
			Implemented: true,
			Preflight:   preflightDeleteTenantsManifest,
			Run:         RunDeleteTenants,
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
