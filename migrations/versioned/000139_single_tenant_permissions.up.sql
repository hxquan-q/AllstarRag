-- Migration: 000139_single_tenant_permissions
-- 单租户权限组：5 张新表，不改现有表、不回填数据。
-- 组成员唯一事实源 = permission_group_members；全员组 is_all_members=true，
-- 成员动态展开，不写成员行。个人例外只支持 allow，无 effect/deny 列（M4）。

DO $$ BEGIN RAISE NOTICE '[Migration 000139] Creating single-tenant permission tables'; END $$;

-- 权限组：部门键唯一（仅非空）与每租户唯一全员组都用部分唯一索引。
CREATE TABLE IF NOT EXISTS permission_groups (
    id              TEXT PRIMARY KEY,
    tenant_id       BIGINT NOT NULL,
    name            VARCHAR(255) NOT NULL,
    department_key  VARCHAR(500) NOT NULL DEFAULT '',
    is_all_members  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_permission_groups_dept
    ON permission_groups (tenant_id, department_key)
    WHERE department_key <> '';

CREATE UNIQUE INDEX IF NOT EXISTS uq_permission_groups_all
    ON permission_groups (tenant_id)
    WHERE is_all_members;

-- 显式成员（全员组不写行，动态展开）。
CREATE TABLE IF NOT EXISTS permission_group_members (
    group_id   TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    tenant_id  BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (group_id, user_id)
);

-- 有效集合按 (tenant_id, user_id) 反查用户所属组，补一条覆盖索引。
CREATE INDEX IF NOT EXISTS idx_permission_group_members_tenant_user
    ON permission_group_members (tenant_id, user_id);

-- 组 ↔ agent / 知识库绑定。
CREATE TABLE IF NOT EXISTS permission_group_agents (
    group_id  TEXT NOT NULL,
    agent_id  TEXT NOT NULL,
    tenant_id BIGINT NOT NULL,
    PRIMARY KEY (group_id, agent_id)
);

CREATE TABLE IF NOT EXISTS permission_group_knowledge_bases (
    group_id  TEXT NOT NULL,
    kb_id     TEXT NOT NULL,
    tenant_id BIGINT NOT NULL,
    PRIMARY KEY (group_id, kb_id)
);

-- 个人例外：只做 allow，不做 deny，避免 effect 列被写成 fail-open。
CREATE TABLE IF NOT EXISTS permission_user_grants (
    user_id       TEXT NOT NULL,
    tenant_id     BIGINT NOT NULL,
    resource_type VARCHAR(16) NOT NULL,
    resource_id   TEXT NOT NULL,
    -- 租户必须在主键内：不同租户可以给同一用户授权同一资源，
    -- 主键缺 tenant_id 会让后写入的租户被唯一约束吞掉。
    PRIMARY KEY (tenant_id, user_id, resource_type, resource_id)
);
