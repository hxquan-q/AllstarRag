<template>
  <div class="yzj-mode">
    <div class="yzj-mode__tabs" role="tablist" :aria-label="t('system.globalSettings.yunzhijiaSync.title')">
      <button
        v-for="tab in tabs"
        :key="tab.value"
        type="button"
        role="tab"
        class="yzj-mode__tab"
        :class="{ 'is-active': modelValue === tab.value }"
        :aria-selected="modelValue === tab.value"
        :data-testid="`yzj-sync-mode-${tab.value}`"
        @click="$emit('update:modelValue', tab.value)"
      >
        {{ tab.label }}（{{ tab.count }}）
      </button>
    </div>

    <template v-if="modelValue === 'anomalies'">
      <div class="yzj-mode__filter">
        <t-select v-model="kindFilter" :options="kindFilterOptions" size="small" />
      </div>
      <t-table
        v-if="filteredAnomalies.length > 0"
        :key="kindFilter"
        class="yzj-mode__table"
        :data="filteredAnomalies"
        :columns="anomalyColumns"
        :pagination="anomalyPagination"
        size="medium"
        hover
      >
        <template #kind="{ row }">
          <t-tag size="small" variant="light" :theme="anomalyTagTheme(row.kind)">
            {{ enumLabel('anomalyKinds', row.kind) }}
          </t-tag>
        </template>
        <template #name="{ row }">{{ row.name || '—' }}</template>
        <template #detail="{ row }">
          <span class="yzj-mode__ellipsis" :title="row.detail || ''">{{ row.detail || '—' }}</span>
        </template>
      </t-table>
      <t-empty v-else :description="anomaliesEmptyText" />
    </template>

    <template v-else>
      <t-table
        v-if="blocked.length > 0"
        class="yzj-mode__table"
        :data="blocked"
        :columns="blockedColumns"
        row-key="open_id"
        :pagination="blockedPagination"
        size="medium"
        hover
      >
        <template #name="{ row }">
          <div class="yzj-mode__person">
            <span>{{ row.name || '—' }}</span>
            <span class="yzj-mode__muted yzj-mode__mono">{{ row.open_id }}</span>
          </div>
        </template>
        <template #department="{ row }">{{ row.department || '—' }}</template>
        <template #blocked_at="{ row }">{{ formatTime(row.blocked_at) }}</template>
        <template #blocked_by="{ row }">{{ displayUser(row.blocked_by) }}</template>
        <template #actions="{ row }">
          <t-popconfirm
            :content="t('system.globalSettings.yunzhijiaSync.unblockConfirm', { name: row.name })"
            theme="warning"
            placement="left"
            :confirm-btn="{ content: t('system.globalSettings.yunzhijiaSync.unblock'), theme: 'danger' }"
            :cancel-btn="t('common.cancel')"
            @confirm="$emit('unblock', row)"
          >
            <t-button
              variant="text"
              size="small"
              :loading="unblockingOpenId === row.open_id"
              :disabled="busy"
            >
              {{ t('system.globalSettings.yunzhijiaSync.unblock') }}
            </t-button>
          </t-popconfirm>
        </template>
      </t-table>
      <t-empty v-else :description="t('system.globalSettings.yunzhijiaSync.blockedEmpty')" />
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type {
  YunzhijiaBlockedEmployee,
  YunzhijiaSyncAnomaly,
} from '@/api/system/yunzhijia'

type Mode = 'anomalies' | 'blocked'

const props = defineProps<{
  modelValue: Mode
  anomalies: YunzhijiaSyncAnomaly[]
  blocked: YunzhijiaBlockedEmployee[]
  userNames: Record<string, string>
  busy: boolean
  unblockingOpenId: string | null
}>()

defineEmits<{
  (e: 'update:modelValue', value: Mode): void
  (e: 'unblock', employee: YunzhijiaBlockedEmployee): void
}>()

const { t, te, locale } = useI18n()
const kindFilter = ref('all')

const tabs = computed(() => [
  {
    value: 'anomalies' as const,
    label: t('system.globalSettings.yunzhijiaSync.anomaliesTitle'),
    count: props.anomalies.length,
  },
  {
    value: 'blocked' as const,
    label: t('system.globalSettings.yunzhijiaSync.blockedTitle'),
    count: props.blocked.length,
  },
])

// 异常类型筛选：至少可只看未知部门；其余类型同样可单独查看。
const ANOMALY_FILTER_KINDS = [
  'unknown_department',
  'duplicate_name',
  'duplicate_open_id',
  'provision_failed',
  'blocked_skipped',
  'banned_skipped',
  'local_user_missing',
  'local_active_missing',
] as const

const filteredAnomalies = computed(() =>
  kindFilter.value === 'all'
    ? props.anomalies
    : props.anomalies.filter((item) => item.kind === kindFilter.value),
)
// 筛选后 0 条与「本轮无异常」语义不同：前者只表示当前筛选无匹配。
const anomaliesEmptyText = computed(() =>
  kindFilter.value === 'all'
    ? t('system.globalSettings.yunzhijiaSync.anomaliesEmpty')
    : t('system.globalSettings.yunzhijiaSync.anomaliesEmptyFiltered'),
)
const kindFilterOptions = computed(() => [
  { label: t('system.globalSettings.yunzhijiaSync.filterAll'), value: 'all' },
  ...ANOMALY_FILTER_KINDS.map((kind) => ({
    label: enumLabel('anomalyKinds', kind),
    value: kind,
  })),
])

const anomalyPagination = computed(() => ({
  defaultCurrent: 1,
  defaultPageSize: 10,
  total: filteredAnomalies.value.length,
}))
const blockedPagination = computed(() => ({
  defaultCurrent: 1,
  defaultPageSize: 10,
  total: props.blocked.length,
}))

const anomalyColumns = computed(() => [
  { colKey: 'kind', title: t('system.globalSettings.yunzhijiaSync.anomalyColumns.kind'), width: 140 },
  { colKey: 'name', title: t('system.globalSettings.yunzhijiaSync.anomalyColumns.name'), width: 160, ellipsis: true },
  { colKey: 'detail', title: t('system.globalSettings.yunzhijiaSync.anomalyColumns.detail'), ellipsis: true },
])
const blockedColumns = computed(() => [
  { colKey: 'name', title: t('system.globalSettings.yunzhijiaSync.blockedColumns.name'), width: 200, ellipsis: true },
  { colKey: 'department', title: t('system.globalSettings.yunzhijiaSync.blockedColumns.department'), width: 160, ellipsis: true },
  { colKey: 'blocked_at', title: t('system.globalSettings.yunzhijiaSync.blockedColumns.blockedAt'), width: 180 },
  { colKey: 'blocked_by', title: t('system.globalSettings.yunzhijiaSync.blockedColumns.blockedBy'), width: 160, ellipsis: true },
  { colKey: 'actions', title: t('system.globalSettings.yunzhijiaSync.blockedColumns.actions'), width: 90 },
])

function anomalyTagTheme(kind: string): 'warning' | 'default' {
  return kind === 'duplicate_name' || kind === 'provision_failed' ? 'warning' : 'default'
}

function enumLabel(group: 'anomalyKinds', value: string): string {
  const path = `system.globalSettings.yunzhijiaSync.${group}.${value}`
  return te(path) ? (t(path) as string) : value
}

function formatTime(value?: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString(locale.value)
}

function displayUser(userId?: string): string {
  if (!userId) return '—'
  return props.userNames[userId] || userId
}
</script>

<style scoped>
/* 与成员列表的 Tab 一致：文字 + 蓝色下划线，不用填充胶囊/白底方块。 */
.yzj-mode {
  display: flex;
  flex-direction: column;
  gap: var(--app-space-3);
  min-width: 0;
}

.yzj-mode__tabs {
  display: flex;
  align-items: center;
  gap: 24px;
  border-bottom: 1px solid var(--td-component-stroke);
}

.yzj-mode__tab {
  appearance: none;
  margin: 0 0 -1px;
  padding: 8px 0 10px;
  border: 0;
  border-bottom: 2px solid transparent;
  background: transparent;
  font: inherit;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
  cursor: pointer;
  transition: color 0.2s, border-color 0.2s;
}

.yzj-mode__tab:hover {
  color: var(--td-text-color-primary);
}

.yzj-mode__tab.is-active {
  color: var(--td-brand-color);
  border-bottom-color: var(--td-brand-color);
  font-weight: 500;
}

.yzj-mode__tab:focus-visible {
  outline: 2px solid var(--td-brand-color);
  outline-offset: 2px;
}

.yzj-mode__filter {
  display: flex;
  justify-content: flex-end;
}

.yzj-mode__table {
  min-width: 0;
}

.yzj-mode__table :deep(.t-table__content) {
  overflow-x: auto;
}

.yzj-mode__ellipsis {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.yzj-mode__person {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.yzj-mode__muted {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.yzj-mode__mono {
  overflow: hidden;
  font-family: var(--app-font-family-mono);
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
