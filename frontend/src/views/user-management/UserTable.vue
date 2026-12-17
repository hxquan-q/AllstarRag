<template>
  <div class="user-table">
    <div v-if="loading && items.length === 0" class="user-table__state">
      <t-loading size="small" />
      <span>{{ t('userManagement.states.loading') }}</span>
    </div>

    <div v-else-if="error" class="user-table__state">
      <t-alert theme="error" :message="error">
        <template #operation>
          <t-button size="small" @click="emit('retry')">
            {{ t('userManagement.states.retry') }}
          </t-button>
        </template>
      </t-alert>
    </div>

    <div v-else-if="total === 0" class="user-table__state user-table__state--empty">
      <t-empty :description="t('userManagement.states.emptyHint')" />
    </div>

    <template v-else>
      <div ref="scrollRef" class="user-table__scroll" @scroll="onScroll">
        <t-table
          row-key="user_id"
          table-layout="fixed"
          :data="items"
          :columns="columns"
          :loading="loading"
          size="medium"
          hover
        >
          <template #account="{ row }">
            <UserAccountCell :row="row" />
          </template>
          <template #role="{ row }">
            <t-tooltip
              v-if="roleGate(row).reasonKey"
              :content="t(localizeGateKey(roleGate(row).reasonKey, singleTenant === true) ?? '')"
              placement="top"
            >
              <span class="user-table__role-text">{{ roleLabelOf(row.role) }}</span>
            </t-tooltip>
            <t-select
              v-else-if="canChangeRole(row) && row.role"
              :model-value="selectValue(row)"
              size="small"
              :options="roleOptions"
              :popup-props="{ zIndex: 6200 }"
              @change="(value: unknown) => onRoleChange(row, value)"
            />
            <span v-else class="user-table__role-text">{{ roleLabelOf(row.role) }}</span>
          </template>
          <template #memberships="{ row }">
            <UserMembershipsCell :row="row" :role-label="(role) => roleLabelOf(role)" />
          </template>
          <template #status="{ row }">
            <UserStatusCell :label="statusLabelOf(row.status)" :theme="statusTheme(row.status)" />
          </template>
          <template #created_at="{ row }">{{ formatCreatedAt(row.created_at) }}</template>
          <template #actions="{ row }">
            <UserActionsCell
              :row="row"
              :current-user-id="currentUserId"
              :is-system-admin="isSystemAdmin"
              :permissions="permissions"
              :owner-count="ownerCount"
              :can-reset-password="canResetPassword"
              :scope="scope"
              :t="t"
              :single-tenant="singleTenant"
              @ban="emit('ban', $event)"
              @unban="emit('unban', $event)"
              @purge="emit('purge', $event)"
              @transfer="emit('transfer', $event)"
              @promote-system-admin="emit('promote-system-admin', $event)"
              @revoke-system-admin="emit('revoke-system-admin', $event)"
              @reset-password="emit('reset-password', $event)"
            />
          </template>
        </t-table>
      </div>

      <div class="user-table__pager">
        <t-pagination
          v-model="currentPage"
          v-model:page-size="currentPageSize"
          :total="total"
          size="small"
          :show-jumper="false"
          show-page-number
          :show-page-size="total > PAGE_SIZE_OPTIONS[0]"
          :page-size-options="PAGE_SIZE_OPTIONS"
          @change="emit('change')"
        />
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TenantRole } from '@/api/tenant/members'
import type { UserManagementListScope } from '@/api/user-management'
import {
  gateUserAction,
  localizeGateKey,
  roleChangeOptions,
  type ActionGate,
  type UserActionPermissions,
  type UserRow,
} from './types'
import UserAccountCell from './UserAccountCell.vue'
import UserMembershipsCell from './UserMembershipsCell.vue'
import UserStatusCell from './UserStatusCell.vue'
import UserActionsCell from './UserActionsCell.vue'
import { formatDateTime, roleLabel, statusLabel, statusTheme } from './userTableLabels'

const PAGE_SIZE_OPTIONS = [10, 20, 50, 100]

/** t-table 列描述；ellipsis/宽度都可选。 */
type TableColumn = {
  colKey: string
  title: string
  ellipsis?: boolean
  minWidth?: number
  width?: number
  fixed?: 'left'
}

const props = withDefaults(
  defineProps<{
    items: UserRow[]
    total: number
    page: number
    pageSize: number
    loading: boolean
    error: string
    permissions: UserActionPermissions
    /** 当前登录用户 ID；用于禁用“操作自己”。 */
    currentUserId: string
    isSystemAdmin: boolean
    /** 当前空间 owner 总数；仅作门控上下文，owner 行的角色下拉已一律禁用。 */
    ownerCount: number
    /** 空间筛选（Q34）：other/all 时显示「所属空间」列。 */
    scope?: UserManagementListScope
    /** 是否显示「重置密码」行操作（owner/系统管理员）；后端仍逐接口校验（C4）。 */
    canResetPassword?: boolean
    /** 单租户外壳：owner 角色显示「拥有者」；由页面壳按能力投影传入。 */
    singleTenant?: boolean
    /**
     * 最近一次已接受列表的键（租户/目录/视图/页码/每页条数/搜索词）。
     * 键变化后滚回顶部；不变（同键重载）则保留用户当前滚动位置。
     */
    listKey?: string
  }>(),
  { scope: 'current', canResetPassword: false, singleTenant: false, listKey: '' },
)

const emit = defineEmits<{
  'update:page': [page: number]
  'update:pageSize': [pageSize: number]
  change: []
  retry: []
  'change-role': [row: UserRow, role: TenantRole]
  ban: [row: UserRow]
  unban: [row: UserRow]
  purge: [row: UserRow]
  transfer: [row: UserRow]
  'promote-system-admin': [row: UserRow]
  'revoke-system-admin': [row: UserRow]
  'reset-password': [row: UserRow]
}>()

const { t, locale } = useI18n()
const roleLabelOf = (role: string) => roleLabel(role, t, props.singleTenant === true)
const statusLabelOf = (status: UserRow['status']) => statusLabel(status, t)
const formatCreatedAt = (value: string) => formatDateTime(value, locale.value)

const currentPage = computed({
  get: () => props.page,
  set: (value: number) => emit('update:page', value),
})

const currentPageSize = computed({
  get: () => props.pageSize,
  set: (value: number) => emit('update:pageSize', value),
})

const scrollRef = ref<HTMLElement | null>(null)
// 记录最后一次滚动位置及所属列表键：错误分支会卸载滚动容器，
// 同键重试重建容器时恢复位置；新键或显式回顶才清零。
let lastScrollTop = 0
let savedListKey = props.listKey

function onScroll() {
  if (scrollRef.value) lastScrollTop = scrollRef.value.scrollTop
}

// 只有父层记录的新列表键变化（已接受响应）才回顶；失败响应、旧序号响应
// 与同键重载不会更新 listKey，因此不会误复位。
watch(
  () => props.listKey,
  (key) => {
    savedListKey = key
    lastScrollTop = 0
    void nextTick(() => {
      if (scrollRef.value) scrollRef.value.scrollTop = 0
    })
  },
)

// 滚动容器卸载前保存位置，重建时若仍是同一列表键则恢复。
watch(
  scrollRef,
  (el, oldEl) => {
    if (oldEl) lastScrollTop = oldEl.scrollTop
    if (el && props.listKey === savedListKey) el.scrollTop = lastScrollTop
  },
  { flush: 'post' },
)

/** 供父层切回成员 Tab 时调用：当前容器归零并清掉记录的位置。 */
function resetScroll() {
  lastScrollTop = 0
  if (scrollRef.value) scrollRef.value.scrollTop = 0
}

defineExpose({ resetScroll })

// 角色下拉的展示值：admin 与后端角色一一对应；迁移残留的 contributor 行
// 已按普通管理员归并显示，选值统一落到 admin。走到这里的角色只会是
// viewer/admin（owner 行显示 tooltip，system_admin 行显示文本）。
function selectValue(row: UserRow): TenantRole {
  if (row.role === 'viewer') return 'viewer'
  return 'admin'
}

const columns = computed<TableColumn[]>(() => {
  const list: TableColumn[] = [
    {
      colKey: 'account',
      title: t('userManagement.columns.account'),
      ellipsis: true,
      width: 200,
      fixed: 'left',
    },
  ]
  // 多空间视图才展示「所属空间」；current 视图就是本空间，不重复（AC-26）。
  if (props.scope !== 'current') {
    list.push({
      colKey: 'memberships',
      title: t('userManagement.spaceFilter.spaces'),
      width: 180,
    })
  }
  list.push(
    { colKey: 'role', title: t('userManagement.columns.role'), width: 110 },
    { colKey: 'status', title: t('userManagement.columns.status'), width: 90 },
    {
      colKey: 'created_at',
      title: t('userManagement.columns.createdAt'),
      width: 120,
    },
    {
      colKey: 'actions',
      title: t('userManagement.columns.actions'),
      // 多空间视图多一个「切换到该空间」按钮，操作列加宽。
      width: props.scope === 'current' ? 120 : 200,
    },
  )
  return list
})

const roleOptions = computed(() =>
  roleChangeOptions(props.isSystemAdmin).map((role) => ({
    label: roleLabelOf(role),
    value: role,
  })),
)

function gate(kind: 'changeRole', row: UserRow): ActionGate {
  return gateUserAction(
    kind,
    row,
    props.currentUserId,
    props.permissions,
    props.isSystemAdmin,
    props.ownerCount,
  )
}

function roleGate(row: UserRow): ActionGate {
  if (row.role === 'system_admin') return { allowed: false }
  // 多空间视图不能直接改角色：先切到账号所在空间再操作（Q44）。
  if (props.scope !== 'current') {
    return { allowed: false, reasonKey: 'userManagement.tooltips.switchSpaceRequired' }
  }
  return gate('changeRole', row)
}

function canChangeRole(row: UserRow): boolean {
  // 多空间视图里所属空间列已经展示角色；改角色只在本空间视图做，避免看错空间。
  return props.scope === 'current' && roleGate(row).allowed
}

function onRoleChange(row: UserRow, value: unknown) {
  emit('change-role', row, value as TenantRole)
}
</script>

<style scoped lang="less">
.user-table {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
  min-height: 0;
  gap: 12px;
}

.user-table__state {
  display: flex;
  flex: 1;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
  min-height: 180px;
  color: var(--td-text-color-secondary);
}

.user-table__scroll {
  flex: 1;
  min-width: 0;
  min-height: 0;
  overflow-x: auto;
  overflow-y: auto;

  // 表头吸顶：表头与表体在卡片内同一滚动区，表头在滚动时保持可见。
  :deep(.t-table thead th) {
    position: sticky;
    top: 0;
    z-index: 2;
    background: var(--td-bg-color-container);
  }

  // TDesign 内部内容区默认自带 overflow:auto，会与外层形成嵌套滚动；
  // 统一由外层 .user-table__scroll 承担滚动。
  :deep(.t-table__content) {
    overflow: visible;
  }
}

.user-table__state--empty {
  color: var(--td-text-color-secondary);
}

.user-table__role-text {
  color: var(--td-text-color-primary);
}

// 分页条不参与收缩，固定在卡片底部始终可见。
.user-table__pager {
  display: flex;
  flex: 0 0 auto;
  flex-shrink: 0;
  flex-wrap: wrap;
  justify-content: flex-end;
  row-gap: 8px;
  min-width: 0;
  overflow-x: auto;

  // TDesign 内层分页默认 nowrap + flex-end，外层折行对它不生效；
  // 窄卡片里要让内层自己折行并从左排，开头控件才不会被裁到左侧。
  :deep(.t-pagination) {
    flex-wrap: wrap;
    justify-content: flex-start;
    row-gap: 4px;
    min-width: 0;
    white-space: normal;
  }

  // 总条数默认 flex:1（基准宽 0）会被挤到几乎不可见；保留自适应但按内容占位。
  :deep(.t-pagination__total) {
    flex: 1 1 auto;
    min-width: 0;
  }

  // 每页条数选择器默认不收缩；窄到放不下时允许收进容器内。
  :deep(.t-pagination__select) {
    flex-shrink: 1;
    min-width: 0;
    max-width: 100%;
  }

  // 选择器内层是 fit-content 自适应宽，父级被压缩时不让它溢出。
  :deep(.t-pagination__select .t-input__wrap),
  :deep(.t-pagination__select .t-input) {
    max-width: 100%;
  }

  // 页码组默认整体不折行；窄时允许页码按钮换行。
  :deep(.t-pagination__pager) {
    flex-shrink: 1;
    flex-wrap: wrap;
    min-width: 0;
    row-gap: 2px;
  }
}
</style>
