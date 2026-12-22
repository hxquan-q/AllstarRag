<template>
  <section class="yzj-groups">
    <h4 class="yzj-groups__title">
      {{ t('system.globalSettings.yunzhijiaSync.groupsTitle', { count: groups.length }) }}
    </h4>
    <div class="yzj-groups__scroll">
      <table class="yzj-groups__table">
        <thead>
          <tr>
            <th>{{ t('system.globalSettings.yunzhijiaSync.groupColumns.name') }}</th>
            <th>{{ t('system.globalSettings.yunzhijiaSync.groupColumns.type') }}</th>
            <th>{{ t('system.globalSettings.yunzhijiaSync.groupColumns.departmentKey') }}</th>
            <th>{{ t('system.globalSettings.yunzhijiaSync.groupColumns.members') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="group in groups" :key="group.id">
            <td>
              <span class="yzj-groups__name">{{ group.name }}</span>
            </td>
            <td>{{ groupTypeLabel(group) }}</td>
            <td>
              <span class="yzj-groups__key">{{ groupDepartmentKey(group) }}</span>
            </td>
            <td>{{ groupMembersLabel(group) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { PermissionGroupSummary } from '@/api/system/yunzhijia'

defineProps<{ groups: PermissionGroupSummary[] }>()

const { t } = useI18n()

// 类型文案与「权限组」Tab 一致，复用同一组 locale 键。
function groupTypeLabel(group: PermissionGroupSummary): string {
  return group.is_all_members
    ? (t('userManagement.permissionGroups.types.allMembers') as string)
    : (t('userManagement.permissionGroups.types.department') as string)
}

// 全员组没有部门键；部门组缺失部门键时同样显示占位横线。
function groupDepartmentKey(group: PermissionGroupSummary): string {
  if (group.is_all_members) return '—'
  return group.department_key || '—'
}

// 全员组成员动态展开，沿用权限组 Tab 的动态口径；部门组显示成员数。
function groupMembersLabel(group: PermissionGroupSummary): string {
  return group.is_all_members
    ? (t('userManagement.permissionGroups.allMembersDynamic') as string)
    : (t('system.globalSettings.yunzhijiaSync.groupMembers', { count: group.member_count }) as string)
}
</script>

<style scoped lang="less">
.yzj-groups {
  display: flex;
  flex-direction: column;
  gap: var(--app-space-2);
  min-width: 0;
}

.yzj-groups__title {
  margin: 0;
  font-size: var(--app-text-md);
  font-weight: 600;
}

.yzj-groups__scroll {
  min-width: 0;
  overflow-x: auto;
}

.yzj-groups__table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--app-text-sm);

  th,
  td {
    padding: 6px 8px;
    border-bottom: 1px solid var(--td-component-stroke);
    text-align: left;
    vertical-align: top;
  }

  th {
    font-weight: 500;
    color: var(--td-text-color-secondary);
    white-space: nowrap;
  }

  td {
    color: var(--td-text-color-primary);
    overflow-wrap: anywhere;
  }
}

.yzj-groups__name {
  font-weight: 500;
  color: var(--td-text-color-primary);
}

.yzj-groups__key {
  font-family: var(--app-font-family);
  color: var(--td-text-color-secondary);
  overflow-wrap: anywhere;
}
</style>
