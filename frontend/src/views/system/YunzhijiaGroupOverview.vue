<template>
  <section class="yzj-groups">
    <h4 class="yzj-groups__title">
      {{ t('system.globalSettings.yunzhijiaSync.groupsTitle', { count: groups.length }) }}
    </h4>
    <ul class="yzj-groups__list">
      <li v-for="group in groups" :key="group.id" class="yzj-groups__item">
        <span class="yzj-groups__name">{{ group.name }}</span>
        <span class="yzj-groups__meta">
          {{ group.is_all_members
            ? t('system.globalSettings.yunzhijiaSync.groupAllMembers')
            : t('system.globalSettings.yunzhijiaSync.groupMembers', { count: group.member_count }) }}
        </span>
        <span v-if="group.department_key" class="yzj-groups__key">{{ group.department_key }}</span>
      </li>
    </ul>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { PermissionGroupSummary } from '@/api/system/yunzhijia'

defineProps<{ groups: PermissionGroupSummary[] }>()

const { t } = useI18n()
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

.yzj-groups__list {
  display: flex;
  flex-wrap: wrap;
  gap: var(--app-space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}

.yzj-groups__item {
  display: flex;
  align-items: baseline;
  gap: var(--app-space-2);
  padding: 4px 10px;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-pill);
}

.yzj-groups__name {
  font-weight: 500;
  color: var(--td-text-color-primary);
}

.yzj-groups__meta,
.yzj-groups__key {
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
}

.yzj-groups__key {
  font-family: var(--app-font-family-mono);
}
</style>
