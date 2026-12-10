-- 回滚 000057：只删除迁移工具的步骤标记表，不动任何业务表。
DROP INDEX IF EXISTS idx_single_tenant_migration_steps_status;
DROP TABLE IF EXISTS single_tenant_migration_steps;
