-- 回滚 000056：删除单租户权限组 5 张新表。
-- 均为本 feature 新增，无既有表被改动；回滚会丢失权限组、成员、绑定与个人例外。

DROP TABLE IF EXISTS permission_user_grants;
DROP TABLE IF EXISTS permission_group_knowledge_bases;
DROP TABLE IF EXISTS permission_group_agents;
DROP TABLE IF EXISTS permission_group_members;
DROP TABLE IF EXISTS permission_groups;
