<template>
  <div class="yzj-emp">
    <div class="yzj-emp__toolbar">
      <t-input
        v-model="keyword"
        class="yzj-emp__search"
        clearable
        :placeholder="t('system.globalSettings.yunzhijiaSync.employeesSearchPlaceholder')"
      />
      <t-select
        v-model="statusFilter"
        class="yzj-emp__status"
        :options="statusOptions"
      />
      <t-button variant="outline" :loading="loading" @click="onRefresh">
        {{ t('system.globalSettings.yunzhijiaSync.refresh') }}
      </t-button>
    </div>

    <div v-if="loading && items.length === 0" class="yzj-emp__state">
      <t-loading size="small" />
      <span>{{ t('system.globalSettings.yunzhijiaSync.loading') }}</span>
    </div>
    <t-alert v-else-if="loadError" theme="error" :message="loadError">
      <template #operation>
        <t-button size="small" @click="load">{{ t('common.retry') }}</t-button>
      </template>
    </t-alert>
    <template v-else-if="items.length > 0">
      <t-table
        class="yzj-emp__table"
        row-key="open_id"
        :data="items"
        :columns="columns"
        :loading="loading"
        size="medium"
        hover
      >
        <template #name="{ row }">
          <div class="yzj-emp__person">
            <span>{{ row.name || '—' }}</span>
            <span class="yzj-emp__muted yzj-emp__open-id">{{ row.open_id }}</span>
          </div>
        </template>
        <template #department="{ row }">{{ row.department || '—' }}</template>
        <template #status="{ row }">
          <t-tag
            size="small"
            variant="light"
            :theme="row.status === 'active' ? 'success' : 'default'"
          >
            {{ statusLabel(row.status) }}
          </t-tag>
        </template>
        <template #account="{ row }">{{ accountLabel(row) }}</template>
        <template #last_synced_at="{ row }">{{ formatTime(row.last_synced_at) }}</template>
        <template #blocked="{ row }">
          <t-tag v-if="row.blocked" size="small" variant="light" theme="warning">
            {{ t('system.globalSettings.yunzhijiaSync.employees.blockedYes') }}
          </t-tag>
          <span v-else>—</span>
        </template>
      </t-table>
      <div class="yzj-emp__pager">
        <t-pagination
          v-model="page"
          v-model:page-size="pageSize"
          :total="total"
          :page-size-options="PAGE_SIZE_OPTIONS"
          :show-jumper="false"
          show-page-number
          @change="onPaginationChange"
        />
      </div>
    </template>
    <t-empty v-else :description="emptyText" />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  listYunzhijiaEmployees,
  type YunzhijiaEmployeeItem,
} from '@/api/system/yunzhijia'

const DEFAULT_PAGE_SIZE = 20
const PAGE_SIZE_OPTIONS = [10, 20, 50, 100]
const SEARCH_DEBOUNCE_MS = 300
type StatusFilter = '' | 'active' | 'inactive'

// 父级手动同步成功后递增 refreshKey，明细表按当前筛选与页码重拉一次。
const props = defineProps<{ refreshKey?: number }>()

const { t, locale } = useI18n()

const keyword = ref('')
/** 已应用的搜索词（防抖后去首尾空白）；请求用它而不是输入草稿。 */
const appliedQuery = ref('')
const statusFilter = ref<StatusFilter>('')
const page = ref(1)
const pageSize = ref(DEFAULT_PAGE_SIZE)
const items = ref<YunzhijiaEmployeeItem[]>([])
const total = ref(0)
const loading = ref(false)
const loadError = ref('')

// 只接受最后一次请求的响应：筛选/翻页/刷新/同步后重拉时旧响应直接丢弃。
let requestSeq = 0
let searchTimer: ReturnType<typeof setTimeout> | null = null

const statusOptions = computed(() => [
  { label: t('system.globalSettings.yunzhijiaSync.employeesStatusAll'), value: '' },
  { label: t('system.globalSettings.yunzhijiaSync.employees.statuses.active'), value: 'active' },
  { label: t('system.globalSettings.yunzhijiaSync.employees.statuses.inactive'), value: 'inactive' },
])

const columns = computed(() => [
  { colKey: 'name', title: t('system.globalSettings.yunzhijiaSync.employeesColumns.name'), width: 200, ellipsis: true },
  { colKey: 'department', title: t('system.globalSettings.yunzhijiaSync.employeesColumns.department'), width: 160, ellipsis: true },
  { colKey: 'status', title: t('system.globalSettings.yunzhijiaSync.employeesColumns.status'), width: 110 },
  { colKey: 'account', title: t('system.globalSettings.yunzhijiaSync.employeesColumns.account'), width: 200, ellipsis: true },
  { colKey: 'last_synced_at', title: t('system.globalSettings.yunzhijiaSync.employeesColumns.lastSyncedAt'), width: 180 },
  { colKey: 'blocked', title: t('system.globalSettings.yunzhijiaSync.employeesColumns.blocked'), width: 110 },
])

const emptyText = computed(() =>
  appliedQuery.value !== '' || statusFilter.value !== ''
    ? t('system.globalSettings.yunzhijiaSync.employeesEmptyFiltered')
    : t('system.globalSettings.yunzhijiaSync.employeesEmpty'),
)

function statusLabel(status: YunzhijiaEmployeeItem['status']): string {
  return status === 'active'
    ? (t('system.globalSettings.yunzhijiaSync.employees.statuses.active') as string)
    : (t('system.globalSettings.yunzhijiaSync.employees.statuses.inactive') as string)
}

// 已开号显示邮箱或用户名，两者都空显示占位横线；未开号显示未开号文案。
function accountLabel(row: YunzhijiaEmployeeItem): string {
  if (!row.has_local_account) {
    return t('system.globalSettings.yunzhijiaSync.employees.accountNotOpened') as string
  }
  return row.email || row.username || '—'
}

function formatTime(value?: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString(locale.value)
}

function resolveError(error: unknown): string {
  const statusCode = (error as { status?: number } | null)?.status
  if (statusCode === 403) return t('system.globalSettings.yunzhijiaSync.messages.forbidden') as string
  return t('system.globalSettings.yunzhijiaSync.employeesLoadFailed') as string
}

function clearSearchTimer() {
  if (searchTimer) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
}

async function load() {
  const seq = ++requestSeq
  loading.value = true
  loadError.value = ''
  try {
    const response = await listYunzhijiaEmployees({
      q: appliedQuery.value || undefined,
      status: statusFilter.value || undefined,
      page: page.value,
      page_size: pageSize.value,
    })
    if (seq !== requestSeq) return
    items.value = response.items
    total.value = response.total
  } catch (error) {
    if (seq !== requestSeq) return
    items.value = []
    total.value = 0
    loadError.value = resolveError(error)
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

watch(keyword, () => {
  clearSearchTimer()
  // 关键词一变就立刻作废在途请求，防止旧响应/旧错误在防抖窗口内写回；
  // 旧请求的 finally 因序号不匹配不再清 loading，这里先复位。
  requestSeq += 1
  loading.value = false
  searchTimer = setTimeout(() => {
    searchTimer = null
    appliedQuery.value = keyword.value.trim()
    page.value = 1
    void load()
  }, SEARCH_DEBOUNCE_MS)
})

watch(statusFilter, () => {
  clearSearchTimer()
  // 状态筛选立刻应用当前输入词，避免草稿丢失；同时回到第 1 页。
  appliedQuery.value = keyword.value.trim()
  page.value = 1
  void load()
})

watch(() => props.refreshKey, () => {
  void load()
})

function onRefresh() {
  clearSearchTimer()
  appliedQuery.value = keyword.value.trim()
  page.value = 1
  void load()
}

// 翻页或改每页条数：以分页事件回报的当前页/条数为准再请求。
function onPaginationChange(info: { current: number; pageSize: number }) {
  page.value = info.current
  pageSize.value = info.pageSize
  void load()
}

onMounted(() => {
  void load()
})

onBeforeUnmount(() => {
  clearSearchTimer()
  requestSeq += 1
})
</script>

<style scoped lang="less">
.yzj-emp {
  display: flex;
  flex-direction: column;
  gap: var(--app-space-3);
  min-width: 0;
}

.yzj-emp__toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--app-space-2);
}

.yzj-emp__search {
  flex: 1 1 220px;
  min-width: 0;
  max-width: 320px;
}

.yzj-emp__status {
  width: 160px;
  max-width: 100%;
}

.yzj-emp__state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: var(--app-space-2);
  padding: var(--app-space-6) 0;
  color: var(--td-text-color-secondary);
}

.yzj-emp__table {
  min-width: 0;
}

.yzj-emp__table :deep(.t-table__content) {
  overflow-x: auto;
}

.yzj-emp__person {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.yzj-emp__muted {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.yzj-emp__open-id {
  overflow: hidden;
  font-family: var(--app-font-family);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.yzj-emp__pager {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  min-width: 0;
  overflow-x: auto;

  // TDesign 内层分页默认 nowrap + flex-end；窄屏允许折行并从左排，避免开头控件被裁。
  :deep(.t-pagination) {
    flex-wrap: wrap;
    justify-content: flex-start;
    row-gap: 4px;
    min-width: 0;
    white-space: normal;
  }

  :deep(.t-pagination__total) {
    flex: 1 1 auto;
    min-width: 0;
  }

  :deep(.t-pagination__select) {
    flex-shrink: 1;
    min-width: 0;
    max-width: 100%;
  }

  :deep(.t-pagination__select .t-input__wrap),
  :deep(.t-pagination__select .t-input) {
    max-width: 100%;
  }

  :deep(.t-pagination__pager) {
    flex-shrink: 1;
    flex-wrap: wrap;
    min-width: 0;
    row-gap: 2px;
  }
}
</style>
