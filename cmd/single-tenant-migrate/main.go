// single-tenant-migrate 是单租户 P4 的迁移工具骨架。
//
// 默认是 dry-run：只打印计划与计数，不写业务数据、不写步骤标记表。
// 只有显式 --apply 才会写；迁移类步骤按步骤标记表断点续跑。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	singletenant "github.com/Tencent/WeKnora/internal/migration/singletenant"
)

const usage = `用法：single-tenant-migrate <命令> [参数]

命令：
  preflight         预检 10000/10024、源空间、目标计数与唯一冲突（只读）
  snapshot-check    校验快照清单/目录（--snapshot 必填，只读）
  dry-run           按顺序打印全部迁移计划（不写任何数据）
  verify            残留 SQL=0、逐表计数、向量抽样（只读）
  migrate-models    10001+10022 模型 → 10024（T15）
  migrate-10022     10022 资源/KB/agent/物理文件重归属（T16）
  bootstrap-groups  全员组与 KB/agent 绑定（T16）
  merge-users       外部账号与 10022 成员并入 10024（T17）
  transfer-owner    owner 交接给主管理员（--lhg-user），原 owner 降 admin（T17）
  delete-tenants    删除 10000/10024 之外的空间（T18，快照+硬保护）

参数：
  --apply             实际写入；缺省为 dry-run（单步命令也按只读处理）
  --dry-run           显式 dry-run（与 --apply 互斥）
  --snapshot <path>   快照清单 JSON 或备份目录
  --rerun             强制重跑已完成的单个迁移步骤
  --resume            显式接管上次中断（running）的步骤
  --confirm-db <id>   --apply 必填；PG 为 host:port/dbname@<完整 system_identifier>，
                      SQLite 为数据库绝对路径
  --confirm-storage <host:port>
                      migrate-10022 / delete-tenants --apply 必填；目标存储
                      endpoint 的 host:port（例 minio:9000；local 存储填 local），
                      以 dry-run 打印的 host= 为准，防止误连生产 MinIO/S3
  --expected-schema-version <n>
                      preflight 要求的 schema_migrations 版本；
                      PG 未传时默认 139，SQLite 必须显式传
  --on-conflict <keep|suffix>
                      migrate-models 重名策略：默认 suffix 加「(源空间)」后缀，
                      keep 保留原名（models 无 name 唯一约束）
  --bind-all-agents   bootstrap-groups 显式把 10024 全部 KB/自定义 agent（含迁入）
                      绑入全员组；默认只绑迁移前 baseline + 迁入人力 KB
  --lhg-user <id|email>
                      transfer-owner 必填；UUID 按 users.id 精确匹配，否则按邮箱
                      大小写不敏感精确匹配（0/多个匹配即失败）
  --confirm-tenants <count:sha12>
                      delete-tenants --apply 必填；dry-run 打印的删除清单指纹
                      （数量:排序后 ID 列表 sha256 前 12 位），不匹配即拒绝
  --accept-orphan-users <n>
                      显式接受 n 个孤儿账号（被 T17 跳过、home 仍落在待删空间）；
                      n 必须等于实际统计数量，否则 delete-tenants 拒绝执行

所有 --apply 命令都会先自动跑一次只读 preflight；preflight 失败即停止。

工具不会自动执行应用迁移；preflight 发现版本不符会停下并提示。

环境变量（不打印密码）：
  DB_DRIVER=postgres|sqlite，DB_HOST/DB_PORT/DB_USER/DB_PASSWORD/DB_NAME，
  DB_PATH（sqlite），RETRIEVE_DRIVER，QDRANT_HOST/QDRANT_PORT/QDRANT_API_KEY，
  MINIO_ENDPOINT/MINIO_ACCESS_KEY_ID/MINIO_SECRET_ACCESS_KEY/MINIO_BUCKET_NAME，
  STORAGE_TYPE=local|minio，LOCAL_STORAGE_BASE_DIR（local 存储根目录，默认 /data/files）。

执行顺序：快照 → snapshot-check → 停写 → 迁移 → bootstrap → 新镜像 → verify。
回滚截止点 = 快照时刻，之后的写入会丢失；关开关不恢复已删数据。
`

type options struct {
	apply                 bool
	dryRun                bool
	snapshot              string
	rerun                 bool
	resume                bool
	confirmDB             string
	expectedSchemaVersion int64
	onConflict            string
	confirmStorage        string
	bindAllAgents         bool
	lhgUser               string
	confirmTenants        string
	acceptOrphanUsers     int64
	preflightFirst        bool
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintf(os.Stderr, "错误：%v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return fmt.Errorf("缺少命令；请指定 preflight/dry-run/migrate-*/verify 等")
	}
	command := args[0]
	if command == "help" || command == "-h" || command == "--help" {
		printUsage()
		return nil
	}
	opts, err := parseOptions(command, args[1:])
	if err != nil {
		return err
	}
	if opts.apply && opts.dryRun {
		return fmt.Errorf("--apply 与 --dry-run 不能同时使用")
	}
	// apply 前强制 preflight（单步 apply 也一样），避免跳过 schema/唯一冲突检查。
	opts.preflightFirst = opts.apply && command != "preflight"
	registry := singletenant.DefaultRegistry()
	if err := rejectUnknownOrUnimplemented(registry, command); err != nil {
		return err
	}
	env := newEnv(opts, command)
	if command == "snapshot-check" {
		_, err := singletenant.RunSnapshotCheck(context.Background(), env)
		return err
	}
	return runWithDB(registry, command, opts, env)
}

func parseOptions(command string, args []string) (*options, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	opts := &options{}
	fs.BoolVar(&opts.apply, "apply", false, "实际写入（缺省 dry-run）")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "显式 dry-run，不写任何数据")
	fs.StringVar(&opts.snapshot, "snapshot", "", "快照清单 JSON 或备份目录")
	fs.BoolVar(&opts.rerun, "rerun", false, "强制重跑已完成的单个迁移步骤")
	fs.BoolVar(&opts.resume, "resume", false, "显式接管上次中断（running）的步骤")
	fs.StringVar(&opts.confirmDB, "confirm-db", "",
		"--apply 必填；PG 为 host:port/dbname@<完整 system_identifier>，SQLite 为绝对路径")
	fs.Int64Var(&opts.expectedSchemaVersion, "expected-schema-version", 0,
		"preflight 要求的 schema_migrations 版本（PG 默认 139；SQLite 必填）")
	fs.StringVar(&opts.onConflict, "on-conflict", "",
		"migrate-models 重名策略：keep 或 suffix（默认 suffix）")
	fs.StringVar(&opts.confirmStorage, "confirm-storage", "",
		"migrate-10022 / delete-tenants --apply 必填：目标存储 endpoint 的 host:port"+
			"（例 minio:9000；local 填 local）")
	fs.BoolVar(&opts.bindAllAgents, "bind-all-agents", false,
		"bootstrap-groups 显式绑定全部 10024 自定义 agent（含迁入），默认关闭")
	fs.StringVar(&opts.lhgUser, "lhg-user", "",
		"transfer-owner 必填：主管理员的用户 ID（UUID）或邮箱")
	fs.StringVar(&opts.confirmTenants, "confirm-tenants", "",
		"delete-tenants --apply 必填：dry-run 打印的删除清单指纹 <count:sha12>")
	fs.Int64Var(&opts.acceptOrphanUsers, "accept-orphan-users", 0,
		"delete-tenants 显式接受的孤儿账号数量；必须等于实际统计数量")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("命令 %s 不接受多余参数：%v", command, fs.Args())
	}
	return opts, nil
}

func rejectUnknownOrUnimplemented(registry *singletenant.Registry, command string) error {
	if command == "dry-run" {
		return nil
	}
	step, ok := registry.Find(command)
	if !ok {
		printUsage()
		return fmt.Errorf("未知命令 %q", command)
	}
	if !step.Implemented {
		return fmt.Errorf("命令 %s 尚未实现（%s），本轮只登记执行位", command, step.Title)
	}
	return nil
}

func newEnv(opts *options, command string) *singletenant.Env {
	return &singletenant.Env{
		Out:                   os.Stdout,
		DryRun:                isReadOnly(command) || !opts.apply,
		PreMigration:          command == "dry-run",
		SnapshotPath:          opts.snapshot,
		TargetTenantID:        singletenant.ProtectedTenantIDMain,
		SourceModelTenantID:   singletenant.DefaultSourceModelTenantID,
		SourceSpaceTenantID:   singletenant.DefaultSourceSpaceTenantID,
		ExpectedSchemaVersion: opts.expectedSchemaVersion,
		OnConflict:            opts.onConflict,
		ConfirmStorage:        opts.confirmStorage,
		BindAllAgents:         opts.bindAllAgents,
		LhgUser:               opts.lhgUser,
		ConfirmTenants:        opts.confirmTenants,
		AcceptOrphanUsers:     opts.acceptOrphanUsers,
		// 整链 dry-run 提前用严格快照口径（生产 PG），避免到停写窗口才暴露
		// SHA256 布局/库身份问题；SQLite 仍自动退回诊断口径。
		StrictSnapshot: command == "dry-run",
	}
}

func runWithDB(registry *singletenant.Registry, command string, opts *options, env *singletenant.Env) error {
	// 单步迁移不带 --apply 时按 dry-run/只读处理：只读连接、容忍 sysid 不可读。
	readOnly := isReadOnly(command) || !opts.apply
	db, dialect, err := singletenant.OpenDB(readOnly)
	if err != nil {
		return err
	}
	env.DB, env.Dialect = db, dialect
	description, identity, err := singletenant.ConnectionInfo(db, dialect, readOnly)
	if err != nil {
		return err
	}
	env.Logf("[db] %s", description)
	if opts.apply && !readOnly {
		if identity == "" {
			return fmt.Errorf("--apply 拒绝执行：当前连接读不到 system_identifier"+
				"（执行账号需要超级用户或 pg_monitor）；当前连接：%s", description)
		}
		if opts.confirmDB != identity {
			return fmt.Errorf("--apply 必须带 --confirm-db，且值与当前连接身份一致；当前连接：%s",
				description)
		}
	}
	runOpts := singletenant.RunOptions{}
	if command != "dry-run" {
		runOpts.Only = command
		runOpts.Rerun = opts.rerun
		runOpts.Resume = opts.resume
	}
	if opts.preflightFirst {
		probe := *env
		probe.DryRun = true
		probe.PreflightForDelete = command == "delete-tenants"
		if _, err := singletenant.RunPreflight(context.Background(), &probe); err != nil {
			return fmt.Errorf("apply 前 preflight 未通过：%w", err)
		}
	}
	return registry.Run(context.Background(), env, runOpts)
}

func isReadOnly(command string) bool {
	switch command {
	case "preflight", "snapshot-check", "verify", "dry-run":
		return true
	default:
		return false
	}
}

func printUsage() {
	fmt.Fprint(os.Stderr, usage)
}
