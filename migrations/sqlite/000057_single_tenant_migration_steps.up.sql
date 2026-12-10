-- Migration: 000057_single_tenant_migration_steps
-- SQLite 版步骤标记表，与 versioned/000140 保持同一语义：
-- 已完成步骤跳过，失败/中断步骤可重跑；dry-run 不写本表。
-- SQLite 无 TIMESTAMPTZ，时间列用 DATETIME + CURRENT_TIMESTAMP。

CREATE TABLE IF NOT EXISTS single_tenant_migration_steps (
    step        TEXT PRIMARY KEY,
    status      VARCHAR(16) NOT NULL,
    started_at  DATETIME,
    finished_at DATETIME,
    error       TEXT NOT NULL DEFAULT '',
    metadata    TEXT NOT NULL DEFAULT '{}',
    updated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_single_tenant_migration_steps_status
    ON single_tenant_migration_steps (status);
