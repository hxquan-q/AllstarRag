# single-tenant-migrate（P4 迁移工具）

单租户合并（10001/10022 → 10024，删除其余空间）的迁移骨架。默认 dry-run；只有显式
`--apply` 才写数据。所有迁移步骤共用 `single_tenant_migration_steps` 标记表，已完成
步骤跳过，失败/中断可重跑，失败即停。**工具不会自动执行应用迁移**：`preflight` 只
校验 `schema_migrations` 是否已到预期版本（默认 139），不符就停。

## 1. 执行顺序（AC-34）

1. **快照**：DB dump、globals、MinIO/文件目录、SHA256 清单；Qdrant 环境另加快照。
2. `snapshot-check --snapshot <路径>`：校验存在、可读、非空、校验和清单格式。
3. **停写**：暂停应用写请求与同步调度；避开 03:00；确认 Qdrant 无写入。
4. `preflight`：确认 schema 版本（默认 139）、10000/10024、源空间、计数与冲突。
5. 旧镜像下执行迁移步骤（`--apply`，逐步执行，失败即停）。
6. `bootstrap-groups`：全员组 + 现有 KB/agent 与迁入 KB 绑定（T16）。
7. 部署新镜像（`enabled=true`，ACL 恒生效）。
8. 启动后 `verify`：残留 SQL=0、逐表计数、向量抽样、登录抽样；T15 迁移后另查
   可迁移模型源残留=0（内置/managed/软删单列跳过，不算残留）、目标模型数=原目标+
   迁移数、每 type 默认≤1、无悬空模型引用、10024 资源只引用 10024/10000 模型；
   T16 另查 10022 资源残留=0、KB ID/逐表计数一致、仍引用 10022 路径前缀的值=0、
   agent 依赖无悬空、全员组存在且未绑定权限组的 KB=0；T17 查 10024 唯一 active
   owner=主管理员、原 owner 为 admin、旧空间 active 成员=0、一人一空间、系统管理员角色、
   home/last_active 与审计（步骤未执行时降为 WARN）；T18 查空间只剩 10000/10024、
   无 tenant_id 子表残留、孤儿账号=显式接受数量、对象/Qdrant 前缀残留=0、
   10000/10024 行数与删除前一致（步骤未执行时降为 WARN）。
9. 只读观察窗口后再放开写。

**回滚截止点 = 快照时刻**：快照之后的写入在回滚时会丢失。回滚 = 恢复 DB/文件/向量 +
`single_tenant.enabled=false` + 回滚旧镜像；**关闭开关不会恢复已删除的数据**。

## 2. 停写 / 恢复检查清单

停写前：

- [ ] 快照已完成，`snapshot-check` 通过（记录清单路径与 SHA256 条目数）。
- [ ] 应用写请求已暂停（网关/维护页/只读模式任一）。
- [ ] 云之家同步调度已暂停；当前时间不在 03:00 前后。
- [ ] `RETRIEVE_DRIVER` 与实际向量存储一致（8084 为 `postgres`，向量在 DB）。
- [ ] 目标库 `schema_migrations` 已到预期版本（默认 139，可由
      `--expected-schema-version` 覆盖）；工具不会补跑缺失迁移。
- [ ] 执行账号只连演练/目标库，不连生产库。

恢复写入前：

- [ ] `verify` 残留全为 0，向量抽样可读。
- [ ] 新镜像已启动，登录抽样通过。
- [ ] 只读观察窗口内无异常。
- [ ] 记录本次运行的步骤标记（`single_tenant_migration_steps`）。

## 3. 快照清单

`--snapshot` 可以指向目录（自动识别）或 JSON 清单：

```json
{
  "created_at": "2026-12-10T16:00:00+08:00",
  "db_name": "weknora",
  "system_identifier": "1234567890123456789",
  "files_empty": false,
  "db_dump": "db/weknora.dump",
  "globals": "globals.sql",
  "files_dir": "minio",
  "sha256_manifest": "SHA256SUMS",
  "vector": {
    "driver": "qdrant",
    "directory": "qdrant",
    "collections": ["weknora_embeddings_1024"]
  }
}
```

- 删除门禁（runner 执行 delete-tenants 前的内联 snapshot-check）使用**严格模式**：
  `created_at` 必须是 RFC3339；PG 环境 `db_name`/`system_identifier` 必须与当前连接
  一致；文件目录为空时清单必须声明 `"files_empty": true`；SHA256 清单必须覆盖快照
  目录内全部文件（不只是 dump/globals）。独立 `snapshot-check` 命令保持宽松口径，
  只做存在性/格式/校验和诊断。

- 相对路径按清单所在目录解析。
- 目录自动识别：先在根目录、再下探 `db/`；`*.dump/*.sql.gz/*.tar*/*.backup/*.sql`（排除
  `globals*`）、`globals*`、`minio|files|storage|data` 目录、
  `SHA256SUMS*/*sha256*/*.checksum*`。
- SHA256 清单会**流式重算**每个文件的哈希；DB dump 与 globals 的 basename 必须出现在
  清单里。DB dump 至少校验 PGDMP 头、tar 条目或文本 SQL 头。
- 文件目录允许为空（WARN 通过），以兼容 8084 当前 MinIO 无文件的布局。
- `RETRIEVE_DRIVER` 含 `qdrant` 时，清单必须提供 `vector.directory`（离线快照文件）；
  离线快照只校验文件完整性与清单，不做在线查询（恢复演练在 T19）。
  `postgres` 驱动的向量在 DB dump 内，不单独要求。
- `snapshot-check` 只校验快照，不做备份本身（备份由运维执行）。

## 4. 步骤标记与幂等

步骤表**不进应用主迁移序列**：只在 `--apply` 运行时用可移植 DDL
（`CREATE TABLE IF NOT EXISTS`，时间存 TEXT）创建；dry-run 与所有只读命令不建表、
不写库。表结构：

| 列 | 含义 |
|---|---|
| `step` | 步骤键，主键，禁止改名 |
| `status` | `running` / `completed` / `failed` |
| `started_at` / `finished_at` | RFC3339 时间文本 |
| `error` | 失败原因（截断 2000 字符） |
| `metadata` | 计数 JSON（只写计数，不写敏感字段） |

- `completed`：再次运行跳过。
- `failed`：按可重跑继续。
- `running`：上次中断的状态，必须加 `--resume` 显式接管，不能默认续跑。
- **dry-run 不写标记表、不建表**；只读命令（preflight/snapshot-check/verify）永远不写。
- `--rerun` 只用于强制重跑单个已完成的迁移步骤。
- 并发保护：PG 用会话级 `pg_try_advisory_lock`；SQLite 用 `<DB_PATH>.single-tenant-migrate.lock`。
- `--apply` 必须带 `--confirm-db=<连接身份>`，与实际连接不一致立即停：
  PG 身份 = `host:port/dbname@<完整 system_identifier>`；SQLite 身份 = 数据库绝对路径。
  `preflight` 会提前检查执行账号能否读取 `pg_control_system().system_identifier`
  （需要超级用户或 `pg_monitor`）。连接时打印连接描述（host/port/dbname、完整 sysid），
  不含密码，也不打印拼好的完整确认值。
- 只读命令（preflight/verify/snapshot-check/dry-run）以及**不带 `--apply` 的单步命令**
  在受限账号下仍可运行：读不到 sysid 时描述写 `sysid=<不可读>`，preflight 会把该权限
  问题报 FAIL，verify 可继续做残留检查。`--apply` 仍 fail-closed：identity 为空直接拒绝。

## 4.1 migrate-models（T15）规则

- **范围**：把 10001 与 10022 未删除的模型原地迁到 10024；`models.id` 不变，
  只更新 `tenant_id`、`name`、`is_default`、`updated_at`。整步在单事务里执行，
  任一模型影响行数不是 1 就整体回滚，可重跑。
- **硬保护**：源空间包含 10000、或目标空间是 10000 时直接拒绝。
  `is_builtin=true`、`managed_by` 非空或已软删的模型默认跳过；dry-run 会逐条列出
  跳过原因，并对“被跳过但仍被引用”的模型输出 `[ref]` 清单，便于人工决定迁移或
  改引用。这些跳过行**不算 verify 的源残留**，随 T18 删除空间清理；如需迁移它们，
  另开显式开关，T15 默认不做。
- **凭据**：`parameters`（含加密的 APIKey/AppSecret）不在 SELECT/UPDATE 列表里，
  不解密、不重加密、不打印、不写日志；模型行只改上述四类必要列。
- **重名**：`models` 没有 name 唯一约束，重名只影响展示。`--on-conflict=suffix`
  （默认）对与目标空间已有模型（以及本次已排入的迁移模型）同名的迁移模型加确定性
  后缀 `名称 (源空间 ID)`；因此 10001 与 10022 都有 `X`、目标没有 `X` 时，后一个
  会变成 `X (10022)`。`--on-conflict=keep` 保留原名。dry-run 会列出每一处重名与
  拟用名，不静默覆盖；后缀本身再次撞名不保证唯一（无唯一约束，按确定性规则落名）。
- **默认模型**：以目标空间现有 `is_default=true` 且 `deleted_at IS NULL` 的模型为准
  （**不筛 `status`**，以保证每个 type 至多一个默认）。
  - 目标已有该 `type` 默认 → 迁移模型一律 `is_default=false`；
  - 目标没有该 `type` 默认 → 按 `(tenant_id, id)` 稳定顺序保留一个迁移模型为默认；
  - 其余迁移模型 `is_default=false`。
  - 目标若在迁移前已有同 type 重复默认，verify 会 FAIL；这是迁移前需人工修复的
    pre-existing 问题，T15 不自动收敛目标旧数据。
- **幂等/断点**：迁移按源 `tenant_id` 取行，已迁走的模型不会再匹配；事务提交后
  若步骤标记未写成 `completed`，重跑源空间为空即视为已完成（0 迁移）。
- **步骤 metadata**：只写计数，包括源/目标数量、迁移数、跳过（builtin/managed/软删）、
  重名与改名数、默认设置/保留/清除数、重名策略标记。verify 依赖该 metadata 对账；
  缺失时严格 FAIL，只有源可迁移残留与目标模型数都为 0 才降为 WARN。
- **引用租户一致性**：verify 要求 10024 资源（KB、agent、空间默认设置、automation、
  记忆向量等已知引用面，含 T16 将迁入的）引用的模型属于 10024 或 10000，否则 FAIL。

## 4.2 migrate-10022（T16）规则

- **范围**：10022 的 1 个 KB、文档、切片、切片图片/修订、tag、resource/resource_binding、
  2 个自定义 agent 原地改归属到 10024；`knowledge_base_id` 与各业务 ID 不变。
  sessions/messages 不迁，留在 10022 随 T18 删除；10022 的内置 agent 行跳过（10024 已有）。
- **物理文件**：用现有存储抽象把 `knowledges.file_path`、`resources.physical_path`、
  `chunks.image_info`/`chunk_images` 图片、wiki 页面正文里的 10022 前缀对象流式复制到
  10024 前缀，回读校验字节数后再在**单事务**内切换 DB 路径；`resources.location_hash`
  用与生产相同的 sha256 算法按新路径重算。**旧对象不删除**，留给 T18 清理 10022 前缀，
  便于回滚。
- **幂等/断点**：复制全部成功后才开事务；中途失败 DB 不变，重跑会重新复制（可能留下
  未引用的 10024 副本，不影响一致性）。事务提交后源空间已无待迁行，重跑为 0 迁移。
- **存储后端**：不复制 `storage_backends` 配置；KB/资源统一指向 10024 的默认/System
  存储后端。KB 的 `vector_store_id` 为空时保持 env store；非空时只接受 10024 同名或
  连接配置一致的实例，10022 自有实例改归属，10000 平台实例不动，其余拒绝静默改指向。
- **存储核对（防误连生产）**：dry-run/apply 先打印源/目标存储 endpoint 主机与 bucket
  （不打印凭据）。`migrate-10022 --apply` 必须带
  `--confirm-storage=<目标 endpoint 的 host:port>`（local 填 `local`；minio 如 `minio:9000`）；**源 10022 与目标 10024
  的存储主机必须一致**，否则拒绝从非目标存储复制。错误信息不打印具体主机，需先用
  dry-run 核对。**导入生产副本到演练库后，先启动一次 8084 应用刷新 env 存储后端，
  再核对 `storage_backends` 全部是演练环境地址**，然后才允许 apply。
- **bootstrap agent 范围（Q4 baseline）**：`migrate-10022` 首次 apply 前会把 10024
  当时已有的 KB/agent 写入 `migrate-10022:baseline` 子步骤；`bootstrap-groups` 只绑
  这份 baseline + 本次迁入的人力 KB，迁入 agent 默认不进组。之后重跑/`--rerun` 复用
  已存 baseline，**不会**把迁移后新建的私有 KB 公开。baseline 缺失时 apply FAIL；
  dry-run 不绑 agent。确需全绑时显式传 `--bind-all-agents`。
- **会话附件（H5）**：只排除「没有任何 knowledge binding」的 message/temporary_document
  资源；同时挂 knowledge + message binding 的资源随 KB 迁移（对话保存进 KB 时共用同一
  resource）。T18 门禁会检查待删空间是否仍有这类共享资源，>0 说明需重跑 migrate-10022。
- **agent 依赖**：2 个自定义 agent 的 sandbox/MCP/skill 引用若在 10022，随 agent 一起
  重归属；10024 找不到的引用在 dry-run 列出、verify FAIL。`agent_shares` 按真实复合
  外键先暂存后重建，`source_tenant_id` 改为 10024；`tenant_disabled_shared_agents`
  同步搬运并处理主键冲突。
- **日志**：迁移期间临时静音应用存储日志并在结束后恢复原 writer，只输出计数/表名/
  对象数，不打印完整路径或凭据。

## 4.3 bootstrap-groups（T16）规则

- 幂等创建 10024 的「全员」组（`is_all_members=true`）；已存在则复用。
- 把 10024 现有 KB/自定义 agent 与本次迁入的人力 KB 绑定到全员组；只补缺失绑定，
  不写 `permission_group_members`，因此不覆盖部门组的同步成员。
- verify 输出「10024 下未绑定任何权限组的 KB 数」，迁移后必须为 0；并核对本次迁入
  的人力 KB 已绑定到全员组。10022 迁入的 2 个自定义 agent 不自动进全员组。

## 4.4 T16 verify 路径前缀检查

`verify` 会动态枚举真实 schema 中所有 path/url/文件/图片/配置正文列，并补充
`chunks.content/image_info`、`chunk_revisions.content`、`wiki_config`、
`custom_agents.config`、wiki 正文、automations 等 JSON/正文列；`messages` 没有
`tenant_id`，按 `sessions.tenant_id` 父表关联扫描正文/附件/图片 URL。

- T16 通过要求 **Retained（非源空间行）引用值 = 0**；10022 自身行的 Total 只输出，
  随 T18 删除，不作为 T16 失败条件；
- 软删 knowledge/chunk/tag/wiki 行**不迁、不计数**，留在 10022 随 T18 删除；verify 的
  源残留与目标计数都按 `deleted_at IS NULL` / 父行未软删口径（H1）。
- 向量只按 `kb_id` 对账迁移 KB 的 embeddings 数，不再比较全库总数（T18 删除其他
  空间会合法减少总数，H2）。
- 模型引用口径（Q2）：运行时只认「10024 模型」或「10000 且 `is_builtin=true`」；
  10000 的非内置模型引用会被 verify FAIL，先迁移/改引用/标记内置再重跑。
- 同一函数也供 T18 删除 10022 前缀对象前复用：先删 DB 行，再删前缀对象，
  并要求 Retained=0；
- 软删行不参与路径/残留统计。

## 4.5 merge-users（T17）规则

- **范围**：所有在非 10000/10024 空间拥有 active 成员关系的账号。同一用户只处理一次；
  10022 成员优先于外部账号，系统管理员优先按 admin，admin 优先于 viewer。
- **角色矩阵**：10022 的 active 成员 → 10024 `admin`；其他外部 active 账号 →
  `viewer`；`users.is_system_admin=true` → `admin`。已是 10024 成员时不降级已有
  owner/admin；10024 viewer/contributor 若属于 10022 或系统管理员，按条件更新为
  `admin`。系统管理员在 10024 不会是 viewer/contributor（D56/H-B1）。
- **一人一空间**：同一事务内先软删非 10000/10024 的 active 成员行，再写入 10024
  行；旧空间行只软删，随 T18 删除空间清理。
- **skip**：用户软删、`is_active=false`、或 10024 成员行处于 suspended/invited/
  已软删时跳过并列出：不复活、不强制加入，也不移除其旧空间成员行（P2 受限会话
  口径：被管理员移出 10024 的人不自动加回）。
- **home 指针**：10024 active 成员的 `users.tenant_id` 与 `preferences.last_active_tenant_id`
  若指向待删空间，同事务内收敛到 10024；10000/10024 不动。
- **会话**：被并入账号的旧 token 置 `is_revoked=true`，强制重新登录。
- **审计**：逐条写 `rbac.member_removed` / `rbac.member_added` /
  `rbac.member_role_changed`，actor=`system`。
- **幂等**：重跑时已无旧空间 active 行，0 写入；跳过账号仍只列清单。

## 4.6 transfer-owner（T17）规则

- **主管理员识别**：`--lhg-user` 必填（apply）。UUID 形式按 `users.id` 精确匹配，否则按
  `users.email` 大小写不敏感精确匹配；0 个或多于 1 个匹配即失败。dry-run 只打印
  脱敏标识（邮箱 `l***@domain`、ID 前 8 位），不打印完整邮箱/手机号。
- **交接来源以执行时实际 owner 为准**：读取 10024 `role='owner' AND deleted_at IS NULL`
  的行（部分唯一索引口径）。
  - 无 owner：主管理员成为唯一 owner；若主管理员无成员行，先移除其他空间 active 成员行，
    再加入并提升为 owner；无降级。
  - active owner 已是主管理员：no-op；仅清理主管理员其他空间 active 行（逐行写
    `rbac.member_removed`，tenant_id 用原空间）。
  - owner 是其他人：**同一事务内先降原 owner 为 admin，再提升/加入主管理员为 owner**，
    避免撞 `idx_tenant_members_tenant_owner_unique`；原 owner 降级后仍可登录。
  -主管理员在 10024 的成员行是 suspended/invited → **FAIL 交人工**，不自动改成 active。
   主管理员只有已软删成员行时按**行 id** 恢复为 owner（避免多条软删行撞唯一索引）；
    多条软删行则 FAIL 交人工。
- **D56/H-B1**：撤销系统管理员不自动回收 owner；本步骤按实际 owner 行显式交接，
  系统管理员自己的 owner 行按本规则降为 admin。
- **home/会话/审计**：主管理员与原 owner 的 home 指针同步到 10024，吊销旧 token；写
  `rbac.owner_transferred`（details 含脱敏 from/to）以及必要的 member_added /
  member_role_changed / member_removed，actor=`system`。
- **幂等**：active owner 已是主管理员且无旧空间 active 行时重跑 0 变更。
- **Q1 例外说明**：主管理员在 10024 只有已软删成员行时，按行 id 恢复为 owner 是**指定
 主管理员**的显式例外；普通软删成员（非主管理员）仍跳过、不复活。两者不要混为一谈。
- **verify**：只有 `transfer-owner` / `merge-users` 步骤 completed 后才严格校验；
  未执行时输出 WARN，兼容 T14–T16 的 verify 场景。transfer 已完成后 **verify 必须
  带 `--lhg-user`**，否则 FAIL；10022 来的成员按 user_id 逐人核对必须是 10024
  owner/admin。另查 owner 唯一、一人一空间、旧空间 active 残留、home/last_active、
  系统管理员角色与审计。

## 4.7 delete-tenants（T18）规则

- **删除清单显式化**：dry-run 读取 `tenants` 中除 10000/10024 外的全部空间，打印
  ID、名称、主要表行数、对象前缀与存储描述，并输出删除清单指纹
  `<数量>:<排序后 ID 列表 sha256 前 12 位>`。apply 必须带 `--confirm-tenants=<指纹>`；
  数量或 ID 变化即拒绝，保证只删 dry-run 看过的那一批。
- **门禁顺序**（全部通过才删）：所有 `--apply` 命令先自动跑只读 preflight →
  前置迁移步骤 `migrate-models`、`migrate-10022`、`bootstrap-groups`、`merge-users`、
  `transfer-owner` 必须全部 completed → 真实 schema 必需表/列齐全（缺表/列显式 FAIL，
  不静默跳过）→ `--snapshot` + 严格 snapshot-check（manifest 记录 `created_at`/
  `db_name`/`system_identifier`；空文件目录声明 `files_empty`；SHA256 覆盖全部文件）→
  `--confirm-db`（CLI 强制）→ 存储 provider 只允许 local/minio →
  `--confirm-storage`（host:port；所有待删空间与 10024/环境存储 host:port 必须一致；T16 取 DB endpoint，T18 取 env `MINIO_ENDPOINT`）→ T16 路径前缀
  `Retained=0` → 孤儿账号数量必须等于 `--accept-orphan-users` → 清单内孤儿 home
  与待置空数量在删除前核对（M5）→ `is_builtin` 的 mcp_services/models 为 0（M11）→
  KB 级 cos/storage_provider/独立 vector_store 已清理（M10）→ 无共享附件资源遗留（H5）→
  10024 只引用 10024/10000 内置模型与 10024 KB、待删空间共享资源不被 10000/10024
  组织消费、10024 会话/IM/数据源/收藏/置顶不引用待删 KB → 10000/10024 active 成员按用户唯一。
- **保护空间计数基线**：首次 apply 写入 `delete-tenants:protected-baseline` 子步骤，
  重跑复用；已完成的逐空间子步骤计数会并回整体 metadata，避免重跑后 verify 空洞 PASS（M6）。
- **孤儿账号**：home 为空或不在 10000/10024、未软删、且没有 10000/10024 active
  成员关系的账号。>0 时 apply 必须显式传 `--accept-orphan-users=<数量>`，数量
  不一致即拒绝；删除前把清单（ID/状态/原 home）写入审计与 metadata。verify 按
  NULL/非保护 home 口径要求 `删除前 == 接受 == 删除后`。
- **停写与执行顺序**（逐空间，幂等并计数）：停写（吊销 `tenant_api_keys`、
  禁用 `im_channels`、暂停 `data_sources`、取消 `sync_logs` 运行中同步）→
  Qdrant 按删除前收集的 KB ID 删点 → 对象前缀清理 → DB 子表/主表删除 →
  写审计 → **最后删 `tenants` 行**。KB ID 与对象前缀写入子步骤 metadata；
  失败/重跑时把已存在的子步骤并回清单，0 目标且无 running/failed 子步骤才允许完成。
- **DB 删除顺序**：先按父表删无 tenant_id 子表（embeddings 跟 knowledges、
  messages/message_artifacts 跟 sessions、knowledge_tag_relations、
  knowledge_processing_spans、resource_access_grants、沙箱分配、浏览器任务中断等），
  再按子表→父表删 tenant_id 表（KB/切片/wiki/会话/权限组/资源/agent/MCP/
  模型/存储/成员/API Key/IM/数据源/自动化/记忆/技能等），最后删 `tenants` 行。
  `audit_logs` **始终保留**（原 tenant_id 语义）；`users` 不删（home 指针单独核对）；
  未在清单中的 tenant_id 表动态补删。跨租户共享按 `source_tenant_id` 清理，
  owner 归属待删空间的组织连同成员/申请/共享一起删除。
- **同租户重复成员**：先确认 10000/10024 的 active 成员按用户唯一；apply 删除
  10024 中与 active 行重复的软删成员行（保留 active 行）。
- **对象与向量**：对象只删 `<tenantID>/` 完整路径段前缀；local 删目录（根目录必须
  存在）、MinIO 按前缀分批删并复检残留=0；**不再使用 GovernanceBypass**，遇对象锁/
  治理保留直接 FAIL 交人工。其它 provider 在门禁阶段直接拒绝（先用厂商工具清理）。
  Qdrant 只按「删除前收集的目标 KB ID 列表」删点，禁止用「不属于保护 KB」的宽
  过滤；PG 向量随 knowledges 删除。删除前再次拒绝含 10000/10024 路径段的 key。
  verify 另报告 10024 前缀下未被 DB 引用的对象数（WARN，不自动删除）。
- **幂等/断点**：每个空间写 `delete-tenants:<tenantID>` 子步骤标记；已完成空间
  重跑跳过，失败即停。整体步骤 metadata 汇总每空间删除计数、对象/向量残留、
  孤儿账号与 10000/10024 逐表计数，供 verify 对账。
- **不可逆**：回滚只能靠快照恢复 DB/文件/向量；关闭 `single_tenant` 开关不会
  恢复已删数据。**生产环境的删除动作单独请示用户（AC-24），不随常规迁移演练自动执行。**

## 5. 10000/10024 硬保护

- `delete-tenants` 执行前强制要求 `--snapshot` 并通过内联 `snapshot-check`；
  未通过快照校验或受保护空间缺失都拒绝执行。
- 任何删除目标都要再过 `AssertNotProtected`；命中 10000/10024 直接报错。
- 对象前缀删除前再次拒绝含 10000/10024 完整路径段的 key。
- 删除保护不看 `single_tenant.enabled` 开关。

## 6. 常用命令

```bash
# dry-run（全部步骤，只读）
./single-tenant-migrate dry-run --snapshot /backups/.../8084-2026-12-10

# 快照校验（不连库）
./single-tenant-migrate snapshot-check --snapshot /backups/.../8084-2026-12-10

# 预检 / 验证（只读，需要 DB_DRIVER 等环境变量）
./single-tenant-migrate preflight
./single-tenant-migrate verify

# 实际执行某一步（可重复执行，按标记表断点续跑）
./single-tenant-migrate migrate-models --apply \
  --confirm-db '<host:port/dbname@完整 system_identifier>'

# 账号并入与 owner 交接（T17）
./single-tenant-migrate merge-users --apply \
  --confirm-db '<host:port/dbname@完整 system_identifier>'
./single-tenant-migrate transfer-owner --apply --lhg-user 'owner@example.com' \
  --confirm-db '<host:port/dbname@完整 system_identifier>'

# 交接后 verify 可带同一主管理员标识核对 owner 身份
./single-tenant-migrate verify --lhg-user 'owner@example.com'

# 删除其余空间（先 dry-run 拿到 <count:sha12> 与孤儿账号数）
./single-tenant-migrate delete-tenants --snapshot /backups/.../8084-2026-12-10
./single-tenant-migrate delete-tenants --apply \
  --snapshot /backups/.../8084-2026-12-10 \
  --confirm-db '<host:port/dbname@完整 system_identifier>' \
  --confirm-storage '<目标存储 endpoint host:port，如 minio:9000；local 填 local>' \
  --confirm-tenants '<count:sha12>' \
  --accept-orphan-users '<数量>'
```

工具不再依赖 `migrations/` 目录，也不再自动跑迁移；schema 版本由 `preflight` 把关。
