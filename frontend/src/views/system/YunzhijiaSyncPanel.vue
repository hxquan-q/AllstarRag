<template>
  <div class="yzj-sync">
    <!-- 顶部一行：左侧状态摘要，右侧操作按钮，与「操作记录」工具条同一套风格。 -->
    <div class="yzj-sync__toolbar">
      <div class="yzj-sync__summary">
        <div class="yzj-sync__status-line">
          <t-tag
            v-if="status"
            :theme="status.enabled ? 'success' : 'default'"
            variant="light"
            size="small"
          >
            {{ t(status.enabled
              ? 'system.globalSettings.yunzhijiaSync.enabled'
              : 'system.globalSettings.yunzhijiaSync.disabled') }}
          </t-tag>
          <t-loading v-if="isRunning" size="small" />
          <span v-if="latest" class="yzj-sync__muted">
            {{ t('system.globalSettings.yunzhijiaSync.latestTitle') }}：{{ formatTime(latest.started_at) }} ·
            {{ enumLabel('triggers', latest.trigger) }} · {{ enumLabel('statuses', latest.status) }} ·
            {{ formatDuration(latest.duration_ms) }}
          </span>
          <span v-else class="yzj-sync__muted">
            {{ t('system.globalSettings.yunzhijiaSync.noRuns') }}
          </span>
        </div>
        <p class="yzj-sync__muted yzj-sync__hint">
          {{ t('system.globalSettings.yunzhijiaSync.description') }}
        </p>
        <p v-if="latest?.error_summary" class="yzj-sync__error">
          {{ t('system.globalSettings.yunzhijiaSync.errorSummary') }}：{{ latest.error_summary }}
        </p>
      </div>

      <div class="yzj-sync__actions">
        <t-button variant="outline" :loading="previewing" :disabled="busy" @click="onPreview">
          {{ t('system.globalSettings.yunzhijiaSync.preview') }}
        </t-button>
        <t-button theme="primary" :loading="syncing" :disabled="busy" @click="onSync">
          {{ t('system.globalSettings.yunzhijiaSync.syncNow') }}
        </t-button>
        <t-button variant="outline" :loading="loading" :disabled="busy" @click="refreshAll">
          {{ t('system.globalSettings.yunzhijiaSync.refresh') }}
        </t-button>
      </div>
    </div>

    <p v-if="previewing" class="yzj-sync__muted yzj-sync__hint">
      {{ t('system.globalSettings.yunzhijiaSync.previewHint') }}
    </p>
    <p
      v-if="syncResult"
      class="yzj-sync__muted yzj-sync__hint"
    >
      {{ t('system.globalSettings.yunzhijiaSync.manualSyncSummary', {
        groups: syncResult.created_group_count,
        transferred: syncResult.transferred_count,
      }) }}
    </p>

    <t-alert
      v-if="status && !status.enabled"
      theme="info"
      :message="t('system.globalSettings.yunzhijiaSync.disabledHint')"
    />
    <t-alert v-if="loadError" theme="error" :message="loadError">
      <template #operation>
        <t-button size="small" @click="loadStatus">{{ t('common.retry') }}</t-button>
      </template>
    </t-alert>

    <div v-if="loading && !status" class="yzj-sync__state">
      <t-loading size="small" />
      <span>{{ t('system.globalSettings.yunzhijiaSync.loading') }}</span>
    </div>

    <template v-else-if="status">
      <!-- 最近一次同步的计数：不套卡片，数字大一号；0 淡色，异常用警示色。 -->
      <dl class="yzj-sync__stats">
        <div
          v-for="field in countFields"
          :key="field.key"
          :class="{
            'is-zero': !latest || latest[field.key] === 0,
            'is-warning': field.key === 'anomaly_count' && (latest?.anomaly_count ?? 0) > 0,
          }"
        >
          <dt>{{ t(field.labelKey) }}</dt>
          <dd>{{ latest ? latest[field.key] : '—' }}</dd>
        </div>
      </dl>

      <!-- 云之家账号明细：独立子组件做服务端分页与筛选。 -->
      <section class="yzj-sync__section">
        <h4 class="yzj-sync__section-title">
          {{ t('system.globalSettings.yunzhijiaSync.employeesTitle') }}
        </h4>
        <YunzhijiaEmployeesPanel :refresh-key="syncVersion" />
      </section>

      <YunzhijiaGroupOverview v-if="groups.length > 0" :groups="groups" />
      <p v-else-if="groupLoadFailed" class="yzj-sync__muted yzj-sync__hint">
        {{ t('system.globalSettings.yunzhijiaSync.groupsLoadFailed') }}
      </p>

      <!-- 异常 / 禁止重建 分段切换，同一时间只展示一张表。 -->
      <div class="yzj-sync__section">
        <YunzhijiaModeTabs
          v-model="tableMode"
          :anomalies="anomalies"
          :blocked="blocked"
          :user-names="userNames"
          :busy="busy"
          :unblocking-open-id="unblockingOpenId"
          @unblock="onUnblock"
        />
      </div>
    </template>

    <YunzhijiaPreviewDialog
      :visible="previewResult !== null"
      :result="previewResult"
      :single-tenant="singleTenant"
      @close="previewResult = null"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { listUsers } from '@/api/user-management'
import {
  getYunzhijiaSyncStatus,
  listPermissionGroups,
  previewYunzhijiaSync,
  runYunzhijiaSync,
  unblockYunzhijiaEmployee,
  type PermissionGroupSummary,
  type YunzhijiaAdminStatus,
  type YunzhijiaBlockedEmployee,
  type YunzhijiaPreviewResult,
  type YunzhijiaSyncRun,
} from '@/api/system/yunzhijia'
import YunzhijiaPreviewDialog from './YunzhijiaPreviewDialog.vue'
import YunzhijiaModeTabs from './YunzhijiaModeTabs.vue'
import YunzhijiaEmployeesPanel from './YunzhijiaEmployeesPanel.vue'

// 权限组概览只在有数据时渲染，按需加载以减小同步面板首屏体积。
// 概览是只读次要信息：分块加载失败时留空继续，不拖垮整个同步面板。
const YunzhijiaGroupOverview = defineAsyncComponent({
  loader: () => import('./YunzhijiaGroupOverview.vue'),
  errorComponent: { name: 'YunzhijiaGroupOverviewFallback', render: () => null },
})

const props = defineProps<{ tenantId?: number | null; singleTenant?: boolean }>()

const { t, te, locale } = useI18n()

const status = ref<YunzhijiaAdminStatus | null>(null)
const userNames = ref<Record<string, string>>({})
const previewResult = ref<YunzhijiaPreviewResult | null>(null)
const loading = ref(false)
const previewing = ref(false)
const syncing = ref(false)
const unblockingOpenId = ref<string | null>(null)
const loadError = ref('')
const tableMode = ref<'anomalies' | 'blocked'>('anomalies')
const groups = ref<PermissionGroupSummary[]>([])
const groupLoadFailed = ref(false)
// 只接受最后一次权限组请求的结果，刷新/同步重拉时旧响应、旧错误直接丢弃。
let groupRequestSeq = 0
const syncResult = ref<YunzhijiaSyncRun | null>(null)
// 同步、解除禁止重建或点顶部刷新后递增，驱动账号明细表按当前筛选重拉一次。
const syncVersion = ref(0)

const latest = computed(() => status.value?.latest ?? null)
const anomalies = computed(() => latest.value?.anomalies ?? [])
const blocked = computed(() => status.value?.blocked ?? [])
const busy = computed(() => loading.value || previewing.value || syncing.value)
const isRunning = computed(() => latest.value?.status === 'running')

const countFields = [
  { key: 'active_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.activeCount' },
  { key: 'inactive_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.inactiveCount' },
  { key: 'created_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.createdCount' },
  { key: 'updated_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.updatedCount' },
  { key: 'disabled_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.disabledCount' },
  { key: 'migrated_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.migratedCount' },
  { key: 'anomaly_count', labelKey: 'system.globalSettings.yunzhijiaSync.fields.anomalyCount' },
] as const

function enumLabel(group: 'triggers' | 'statuses' | 'anomalyKinds', value: string): string {
  const path = `system.globalSettings.yunzhijiaSync.${group}.${value}`
  return te(path) ? (t(path) as string) : value
}

// 操作人只回传 user_id；照「操作记录」用本空间成员列表回填邮箱/用户名，
// 查不到的显示原始 id，不回退成空。
async function loadUserNames(tenantId: number) {
  try {
    const resp = await listUsers(tenantId, { page: 1, page_size: 100 })
    const map: Record<string, string> = {}
    for (const item of resp.data?.items ?? []) {
      map[item.user_id] = item.email || item.username || item.user_id
    }
    userNames.value = map
  } catch {
    // 回填失败不影响记录本身展示。
  }
}

// 权限组概览只读展示；拉取失败不阻塞同步状态，用一行提示告知。
async function loadGroups(tenantId: number) {
  const seq = ++groupRequestSeq
  try {
    const next = await listPermissionGroups(tenantId)
    if (seq !== groupRequestSeq) return
    groups.value = next
    groupLoadFailed.value = false
  } catch {
    if (seq !== groupRequestSeq) return
    groups.value = []
    groupLoadFailed.value = true
  }
}

watch(
  () => props.tenantId,
  (tenantId) => {
    if (tenantId) {
      void loadUserNames(tenantId)
      void loadGroups(tenantId)
    }
  },
  { immediate: true },
)

// 时间格式与「操作记录」一致，避免同一页出现两种时间样式。
function formatTime(value?: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString(locale.value)
}

function formatDuration(ms?: number): string {
  if (ms == null || ms < 0) return '—'
  return t('system.globalSettings.yunzhijiaSync.durationValue', {
    seconds: (ms / 1000).toFixed(1),
  }) as string
}

function resolveError(error: unknown, fallbackKey: string): string {
  const statusCode = (error as { status?: number } | null)?.status
  if (statusCode === 409) return t('system.globalSettings.yunzhijiaSync.messages.running') as string
  if (statusCode === 403) return t('system.globalSettings.yunzhijiaSync.messages.forbidden') as string
  return t(fallbackKey) as string
}

async function loadStatus() {
  loading.value = true
  loadError.value = ''
  try {
    status.value = await getYunzhijiaSyncStatus()
  } catch (error) {
    loadError.value = resolveError(error, 'system.globalSettings.yunzhijiaSync.loadFailed')
  } finally {
    loading.value = false
  }
}

async function onPreview() {
  previewing.value = true
  previewResult.value = null
  try {
    previewResult.value = await previewYunzhijiaSync()
  } catch (error) {
    MessagePlugin.error(resolveError(error, 'system.globalSettings.yunzhijiaSync.messages.previewFailed'))
  } finally {
    previewing.value = false
  }
}

// 同时刷新状态、权限组概览与账号明细：三者并发发起，互不等待。
// loadStatus 自己维护 loading/loadError，loadGroups 吞错自己记 groupLoadFailed。
function refreshAll() {
  void loadStatus()
  if (props.tenantId) void loadGroups(props.tenantId)
  syncVersion.value += 1
}

async function onSync() {
  syncing.value = true
  syncResult.value = null
  try {
    const run = await runYunzhijiaSync()
    // 新建组数/调岗数只在本次响应里有值，后端字段没有 omitempty，直接展示。
    syncResult.value = run
    MessagePlugin.success(t('system.globalSettings.yunzhijiaSync.messages.syncSuccess'))
  } catch (error) {
    MessagePlugin.error(resolveError(error, 'system.globalSettings.yunzhijiaSync.messages.syncFailed'))
  } finally {
    syncing.value = false
    // 成功、失败、超时、409 都刷新一次状态、概览与明细：后端同步可能已在后台完成
    // 或新建部门组，刷新后如实显示，而不是停在上一轮。
    refreshAll()
  }
}

async function onUnblock(row: YunzhijiaBlockedEmployee) {
  unblockingOpenId.value = row.open_id
  try {
    await unblockYunzhijiaEmployee(row.open_id)
    MessagePlugin.success(t('system.globalSettings.yunzhijiaSync.messages.unblockSuccess'))
    // 解除后状态与明细都变了：同时刷新状态与明细（禁止重建标记/本地账号），不等状态返回。
    syncVersion.value += 1
    void loadStatus()
  } catch (error) {
    MessagePlugin.error(resolveError(error, 'system.globalSettings.yunzhijiaSync.messages.unblockFailed'))
  } finally {
    unblockingOpenId.value = null
  }
}

onMounted(loadStatus)
</script>

<style scoped lang="less">
.yzj-sync {
  display: flex;
  flex-direction: column;
  gap: var(--app-space-4);
  min-width: 0;
}

.yzj-sync__toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--app-space-3);
}

.yzj-sync__summary {
  display: flex;
  flex-direction: column;
  gap: var(--app-space-1);
  min-width: 0;
}

.yzj-sync__status-line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--app-space-2);
}

.yzj-sync__muted {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.yzj-sync__hint {
  margin: 0;
}

.yzj-sync__error {
  margin: 0;
  font-size: var(--app-text-sm);
  color: var(--td-error-color);
  overflow-wrap: anywhere;
}

.yzj-sync__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: var(--app-space-2);
}

.yzj-sync__state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: var(--app-space-2);
  padding: var(--app-space-6) 0;
  color: var(--td-text-color-secondary);
}

.yzj-sync__stats {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(96px, 1fr));
  gap: var(--app-space-4);
  margin: 0;

  div {
    min-width: 0;
  }

  dt {
    font-size: var(--app-text-sm);
    color: var(--td-text-color-secondary);
  }

  dd {
    margin: 2px 0 0;
    font-size: var(--app-text-xl);
    font-weight: 600;
    color: var(--td-text-color-primary);
  }

  .is-zero dd {
    font-weight: 500;
    color: var(--td-text-color-placeholder);
  }

  .is-warning dd {
    color: var(--td-warning-color);
  }
}

.yzj-sync__section {
  display: flex;
  flex-direction: column;
  gap: var(--app-space-3);
  min-width: 0;
}

.yzj-sync__section-title {
  margin: 0;
  font-size: var(--app-text-md);
  font-weight: 600;
}
</style>
