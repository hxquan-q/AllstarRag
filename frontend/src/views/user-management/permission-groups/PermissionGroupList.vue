<template>
  <div class="pg-list">
    <t-table
      :data="groups"
      :columns="columns"
      row-key="id"
      size="medium"
      hover
      :row-class-name="rowClassName"
    >
      <template #name="{ row }">
        <button type="button" class="pg-list__name" @click="$emit('select', row)">
          {{ row.name }}
        </button>
      </template>
      <template #type="{ row }">
        <t-tag size="small" variant="light" :theme="row.is_all_members ? 'primary' : 'default'">
          {{ typeLabel(row) }}
        </t-tag>
      </template>
      <template #departmentKey="{ row }">
        <span class="pg-list__mono">{{ row.is_all_members ? '—' : (row.department_key || '—') }}</span>
      </template>
      <template #members="{ row }">
        {{ row.is_all_members ? t('userManagement.permissionGroups.allMembersDynamic') : row.member_count }}
      </template>
      <template #agents="{ row }">{{ row.agent_ids?.length ?? 0 }}</template>
      <template #knowledgeBases="{ row }">{{ row.knowledge_base_ids?.length ?? 0 }}</template>
      <template #actions="{ row }">
        <div class="pg-list__actions">
          <t-button variant="text" size="small" @click="$emit('select', row)">
            {{ t('userManagement.permissionGroups.actions.edit') }}
          </t-button>
          <!-- 全员组只能编辑 agent/KB 绑定，不提供改名入口（D54 / A1）。 -->
          <t-button v-if="!row.is_all_members" variant="text" size="small" @click="$emit('rename', row)">
            {{ t('userManagement.permissionGroups.actions.rename') }}
          </t-button>
          <!-- 全员组不提供删除入口：成员动态展开，后端也会拒绝（D54）。 -->
          <t-popconfirm
            v-if="!row.is_all_members"
            theme="warning"
            placement="left"
            :content="t('userManagement.permissionGroups.deleteConfirm', { name: row.name })"
            :confirm-btn="{ content: t('userManagement.permissionGroups.deleteConfirmButton'), theme: 'danger' }"
            :cancel-btn="t('userManagement.permissionGroups.createDialog.cancel')"
            @confirm="$emit('delete', row)"
          >
            <t-button variant="text" size="small" theme="danger">
              {{ t('userManagement.permissionGroups.actions.delete') }}
            </t-button>
          </t-popconfirm>
        </div>
      </template>
    </t-table>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { PermissionGroupDetail } from '@/api/system/permissionGroups'

const props = defineProps<{
  groups: PermissionGroupDetail[]
  selectedId: string | null
}>()

defineEmits<{
  select: [group: PermissionGroupDetail]
  rename: [group: PermissionGroupDetail]
  delete: [group: PermissionGroupDetail]
}>()

const { t } = useI18n()

const columns = computed(() => [
  { colKey: 'name', title: t('userManagement.permissionGroups.columns.name'), width: 200, ellipsis: true },
  { colKey: 'type', title: t('userManagement.permissionGroups.columns.type'), width: 110 },
  { colKey: 'departmentKey', title: t('userManagement.permissionGroups.columns.departmentKey'), width: 170, ellipsis: true },
  { colKey: 'members', title: t('userManagement.permissionGroups.columns.members'), width: 100 },
  { colKey: 'agents', title: t('userManagement.permissionGroups.columns.agents'), width: 90 },
  { colKey: 'knowledgeBases', title: t('userManagement.permissionGroups.columns.knowledgeBases'), width: 100 },
  { colKey: 'actions', title: t('userManagement.permissionGroups.columns.actions'), width: 210 },
])

function typeLabel(group: PermissionGroupDetail): string {
  return group.is_all_members
    ? (t('userManagement.permissionGroups.types.allMembers') as string)
    : (t('userManagement.permissionGroups.types.department') as string)
}

function rowClassName({ row }: { row: PermissionGroupDetail }): string {
  return props.selectedId === row.id ? 'pg-list__row--active' : ''
}
</script>

<style scoped lang="less">
.pg-list {
  min-width: 0;
  overflow-x: auto;
}

.pg-list__name {
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--td-brand-color);
  font: inherit;
  cursor: pointer;
}

.pg-list__mono {
  font-family: var(--app-font-family-mono);
}

.pg-list__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
}

:deep(.pg-list__row--active) {
  background: var(--td-brand-color-light);
}
</style>
