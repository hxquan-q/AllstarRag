-- Migration: 000140_single_tenant_migration_steps
-- 迁移工具（cmd/single-tenant-migrate）的步骤标记表。
-- 每行是一个迁移步骤：已完成步骤跳过，失败/中断步骤可重跑；dry-run 不写本表。
-- 只记录步骤状态与计数元数据，不写业务数据、不写敏感字段。

CREATE TABLE IF NOT EXISTS single_tenant_migration_steps (
    step        VARCHAR(128) PRIMARY KEY,
    status      VARCHAR(16)  NOT NULL,
    started_at  TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    error       TEXT         NOT NULL DEFAULT '',
    metadata    TEXT         NOT NULL DEFAULT '{}',
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_single_tenant_migration_steps_status
    ON single_tenant_migration_steps (status);
