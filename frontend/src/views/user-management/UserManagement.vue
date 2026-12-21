<template>
  <div ref="rootRef" class="user-management" :class="{ 'user-management--narrow': narrow }">
    <div v-if="capabilitiesPending" class="user-management__state">
      <t-loading size="small" />
      <span>{{ t('userManagement.states.loading') }}</span>
    </div>

    <!-- 无权限时不渲染页面内容，也不显示空表；真正权限仍由后端校验（C4）。 -->
    <t-alert
      v-else-if="!canView"
      theme="warning"
      :message="singleTenant
        ? t('singleTenant.userManagement.noPermission')
        : t('userManagement.states.noPermission')"
    />

    <template v-else>
      <!-- 顶部一行：Tab 在左，搜索与「新增账号」在右，尽量把首行数据往上提。 -->
      <div class="user-management__topbar">
        <t-tabs v-model="activeTab" class="user-management__tabs">
          <t-tab-panel value="members" :label="t('userManagement.invites.tabMembers')" />
          <t-tab-panel v-if="canSeeInvites" value="invites" :label="t('userManagement.invites.tabInvites')" />
          <t-tab-panel v-if="canSeeOperations" value="operations" :label="t('userManagement.operations.tab')" />
          <!-- 云之家同步：仅系统管理员可见，不新增菜单（C6 例外）；后端逐接口校验（C4）。 -->
          <t-tab-panel
            v-if="isSystemAdmin"
            value="sync"
            :label="t('system.globalSettings.yunzhijiaSync.title')"
          />
          <!-- 权限组：仅系统管理员可见；后端逐接口校验（C4）。 -->
          <t-tab-panel
            v-if="isSystemAdmin"
            value="permission-groups"
            :label="t('userManagement.permissionGroups.tab')"
          />
        </t-tabs>

        <div v-show="activeTab === 'members'" class="user-management__toolbar">
          <t-input
            v-model="searchQuery"
            class="user-management__search"
            :placeholder="t('userManagement.searchPlaceholder')"
            clearable
          >
            <template #prefix-icon><t-icon name="search" size="16px" /></template>
          </t-input>

          <!-- Q38：只保留一个「新增账号」入口；普通管理员与超管专属操作都在弹窗内。 -->
          <t-button v-if="canAddUser || isSystemAdmin" theme="primary" @click="addUserVisible = true">
            {{ t('userManagement.actions.addUser') }}
          </t-button>
        </div>
      </div>

      <div v-show="activeTab === 'members'" class="user-management__body">
      <RoleDirectory
        :title="t('userManagement.directory.title')"
        :entries="directoryEntries"
        :selected="selectedRole"
        :show-scope-filter="isSystemAdmin && !singleTenant"
        :scope="scope"
        @select="selectRole"
        @scope-change="selectScope"
      />

      <section class="user-management__content">
        <UserTable
          ref="userTableRef"
          v-model:page="page"
          v-model:page-size="pageSize"
          :items="rows"
          :total="total"
          :loading="loading"
          :error="error"
          :permissions="permissions"
          :current-user-id="currentUserId"
          :is-system-admin="isSystemAdmin"
          :owner-count="ownerCount"
          :scope="scope"
          :can-reset-password="canResetPassword"
          :single-tenant="singleTenant"
          :list-key="acceptedListKey"
          @change="onPageChange"
          @retry="load"
          @change-role="onChangeRole"
          @ban="openSimpleAction('ban', $event)"
          @unban="openSimpleAction('unban', $event)"
          @purge="openSimpleAction('purge', $event)"
          @transfer="openTransfer"
          @promote-system-admin="onPromoteSystemAdmin"
          @revoke-system-admin="onRevokeSystemAdmin"
          @reset-password="resetTarget = $event"
        />
      </section>
      </div>

      <!-- 邀请管理 Tab：KeepAlive 保留搜索/筛选/分页等状态，切走再切回不丢失。 -->
      <KeepAlive>
        <InviteManagement
          v-if="canSeeInvites && activeTab === 'invites'"
          :tenant-id="tenantId"
          :single-tenant="singleTenant"
        />
      </KeepAlive>

      <!-- 操作记录 Tab：只读本空间审计（后端按 tenant_id 过滤，C4）。 -->
      <KeepAlive>
        <OperationLog
          v-if="canSeeOperations && activeTab === 'operations'"
          :tenant-id="tenantId"
          :single-tenant="singleTenant"
          class="user-management__operations"
        />
      </KeepAlive>

      <!-- 云之家同步 Tab：每次进入重新拉状态，避免夜间同步后切回看到旧数据。 -->
      <YunzhijiaSyncPanel
        v-if="isSystemAdmin && activeTab === 'sync'"
        :tenant-id="tenantId"
        :single-tenant="singleTenant"
        class="user-management__sync"
      />

      <!-- 权限组 Tab：仅系统管理员；每次进入重新拉取列表，变更后由面板自行刷新。 -->
      <PermissionGroupsTab
        v-if="isSystemAdmin && activeTab === 'permission-groups'"
        :tenant-id="tenantId"
        class="user-management__permission-groups"
      />
    </template>

    <UserActionDialogs
      :tenant-id="tenantId"
      :target="actionTarget"
      :mode="actionMode"
      :candidates="transferCandidates"
      :use-platform-api="platformAccountActions"
      :single-tenant="singleTenant"
      @close="closeAction"
      @completed="onActionCompleted"
    />

    <AddUserDialog
      v-model:visible="addUserVisible"
      :tenant-id="tenantId"
      :actor-role="actorRole"
      :is-system-admin="isSystemAdmin"
      :can-create="canCreateUser"
      :can-invite="canInviteUser"
      :single-tenant="singleTenant"
      @completed="reload"
    />

    <ResetPasswordDialog
      :target="resetTarget"
      :tenant-id="tenantId"
      :use-platform-api="usePlatformResetApi"
      @close="resetTarget = null"
      @completed="reload"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, KeepAlive, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { updateMemberRole, type TenantRole } from '@/api/tenant/members'
import { promoteUserToSystemAdmin, revokeSystemAdmin } from '@/api/system'
import { resolveUserManagementError } from '@/api/user-management'
import RoleDirectory from './RoleDirectory.vue'
import UserTable from './UserTable.vue'
import UserActionDialogs from './UserActionDialogs.vue'
import AddUserDialog from './AddUserDialog.vue'
import ResetPasswordDialog from './ResetPasswordDialog.vue'
import InviteManagement from './InviteManagement.vue'
import OperationLog from './OperationLog.vue'
import YunzhijiaSyncPanel from '@/views/system/YunzhijiaSyncPanel.vue'
import PermissionGroupsTab from './permission-groups/PermissionGroupsTab.vue'
import { useUserManagement } from './useUserManagement'
import {
  usesPlatformAccountActions,
  type UserActionMode,
  type UserActionPermissions,
  type UserRow,
} from './types'

const { t } = useI18n()

const {
  can,
  canView,
  capabilitiesPending,
  currentUserId,
  isSystemAdmin,
  singleTenant,
  actorRole,
  ownerCount,
  directoryEntries,
  selectedRole,
  scope,
  selectScope,
  searchQuery,
  rows,
  total,
  page,
  pageSize,
  loading,
  error,
  tenantId,
  acceptedListKey,
  load,
  reload,
  loadTransferCandidates,
  selectRole,
  onPageChange,
} = useUserManagement()

const permissions = computed<UserActionPermissions>(() => ({
  changeRole: can('user.role.change'),
  ban: can('user.ban'),
  unban: can('user.unban'),
  purge: can('user.purge'),
  transfer: can('space.transfer'),
}))

// 多空间视图（scope=other/all）的封禁/解封/注销走 T35 平台接口，不再传当前 tenantId。
const platformAccountActions = computed(() => usesPlatformAccountActions(scope.value))

const canCreateUser = computed(() => can('user.create'))
const canInviteUser = computed(() => can('user.invite'))
const canAddUser = computed(() => canCreateUser.value || canInviteUser.value)

// 邀请管理 Tab 对有邀请能力的角色可见（owner/普通管理员/系统管理员，
// T02 后能力矩阵）；前端只做入口门控，接口本身仍由后端逐项校验（C4）。
const canSeeInvites = computed(() => can('user.invite'))
// 操作记录 Tab 与用户管理同门槛（user.view 能力）；数据仍由后端按空间过滤。
const canSeeOperations = computed(() => can('user.view'))
type ManagementTab = 'members' | 'invites' | 'operations' | 'sync' | 'permission-groups'
const activeTab = ref<ManagementTab>('members')

// 切回成员 Tab 时让成员表回到顶部：v-show 隐藏期间响应到达设置的
// scrollTop=0 在 display:none 下不生效，需要等显示后再归零。
const userTableRef = ref<{
  resetScroll: () => void
} | null>(null)
watch(activeTab, (tab) => {
  if (tab !== 'members') return
  void nextTick(() => userTableRef.value?.resetScroll())
})

// 窄布局按页面容器自身宽度判定（设置弹窗内的面板可能远窄于视口）。
const rootRef = ref<HTMLElement | null>(null)
const narrow = ref(false)
let resizeObserver: ResizeObserver | null = null

onMounted(() => {
  if (typeof ResizeObserver === 'undefined' || !rootRef.value) return
  resizeObserver = new ResizeObserver((entries) => {
    const width = entries[0]?.contentRect.width ?? 0
    narrow.value = width > 0 && width <= 700
  })
  resizeObserver.observe(rootRef.value)
})

onBeforeUnmount(() => {
  resizeObserver?.disconnect()
  resizeObserver = null
})

const actionMode = ref<UserActionMode | null>(null)
const actionTarget = ref<UserRow | null>(null)
const transferCandidates = ref<UserRow[]>([])

const addUserVisible = ref(false)
// 重置密码：owner/系统管理员可见（后端 reset-password 为 Admin+/系统管理员，C4）。
const canResetPassword = computed(() => can('user.view'))
const resetTarget = ref<UserRow | null>(null)
// 纯系统管理员在本空间视图重置 owner 密码时，空间成员接口会 403；
// 目标为 owner 时改走系统级 resetUserPassword（按邮箱）。
const usePlatformResetApi = computed(
  () =>
    isSystemAdmin.value &&
    (scope.value !== 'current' || resetTarget.value?.role === 'owner'),
)

function openSimpleAction(mode: UserActionMode, row: UserRow) {
  actionTarget.value = row
  actionMode.value = mode
}

async function openTransfer(row: UserRow) {
  try {
    transferCandidates.value = await loadTransferCandidates()
    openSimpleAction('transfer', row)
  } catch (loadError) {
    MessagePlugin.error(resolveUserManagementError(loadError))
  }
}

function closeAction() {
  actionMode.value = null
  actionTarget.value = null
}

function onActionCompleted() {
  void reload()
}

async function onChangeRole(row: UserRow, role: TenantRole) {
  if (tenantId.value == null) return
  // owner 行的角色下拉在 UserTable 已禁用（后端要求先交接）；
  // 这里不再“先提示再发请求”，避免必然 403 的无效调用。
  try {
    const response = await updateMemberRole(tenantId.value, row.user_id, role)
    if (!response.success) {
      throw new Error(response.message || 'role change failed')
    }
    MessagePlugin.success(t('userManagement.toasts.roleChanged'))
    await reload()
  } catch (changeError) {
    MessagePlugin.error(resolveUserManagementError(changeError))
  }
}

async function onPromoteSystemAdmin(row: UserRow) {
  try {
    await promoteUserToSystemAdmin({ user_id: row.user_id })
    MessagePlugin.success(t('userManagement.toasts.systemAdminPromoted'))
    await reload()
  } catch (promoteError) {
    MessagePlugin.error(resolveUserManagementError(promoteError))
  }
}

async function onRevokeSystemAdmin(row: UserRow) {
  try {
    await revokeSystemAdmin(row.user_id)
    MessagePlugin.success(t('userManagement.toasts.systemAdminRevoked'))
    await reload()
  } catch (revokeError) {
    MessagePlugin.error(resolveUserManagementError(revokeError))
  }
}
</script>

<style scoped lang="less">
.user-management {
  display: flex;
  flex-direction: column;
  box-sizing: border-box;
  gap: 12px;
  height: 100%;
  min-height: 0;
  padding: 16px 20px;
  // 高度链由设置弹窗的 .section 给定；页面自身不再整页滚动，
  // 滚动只发生在成员表 .user-table__scroll 或各 Tab 面板内部。
  overflow: hidden;
  background: var(--td-bg-color-container);
}

.user-management__topbar {
  display: flex;
  flex: 0 0 auto;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px 16px;
  min-width: 0;
}

.user-management__toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  min-width: 0;
  max-width: 100%;
  margin-left: auto;
}

.user-management__search {
  width: 260px;
  max-width: 100%;
}

.user-management__state {
  display: flex;
  flex: 1;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--td-text-color-secondary);
}

.user-management__body {
  display: flex;
  flex: 1;
  gap: 16px;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

.user-management__content {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 12px;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

// 操作记录面板自己占满剩余高度并在内部纵向滚动。
.user-management__operations {
  flex: 1;
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
}

// 同步面板占满剩余高度，内部自然高度超出时自行滚动。
.user-management__sync {
  flex: 1;
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
  padding-bottom: 8px;
}

// 权限组面板自身根规则是 flex: 0 0 auto，这里用更高优先级让它在
// 用户管理剩余高度内滚动（面板内部布局与逻辑不变）。
.user-management .user-management__permission-groups.pg-tab {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
}

// 窄布局以容器宽度（ResizeObserver 加 .user-management--narrow）为准；
// @media 保留兼容视口本身很窄的场景。窄布局目录不限高、不滚动，
// 目录项紧凑折行横向排列，避免与表格形成第二条纵向滚动条。
.narrow-layout() {
  .user-management__body {
    flex-direction: column;
  }

  .user-management__body :deep(.role-directory) {
    box-sizing: border-box;
    flex: 0 0 auto;
    width: 100%;
    max-height: none;
    overflow: visible;
  }

  .user-management__body :deep(.role-directory__list) {
    flex-direction: row;
    flex-wrap: wrap;
  }

  .user-management__body :deep(.role-directory__item) {
    width: auto;
    max-width: 100%;
  }
}

.user-management--narrow {
  padding: 12px;

  .narrow-layout();
}

@media (max-width: 720px) {
  .user-management {
    padding: 12px;
  }

  .narrow-layout();
}

.user-management__tabs {
  flex: 1;
  min-width: 0;

  // 面板内容都挂在 tabs 之外自管显隐，隐藏 TDesign 的空内容区。
  :deep(.t-tabs__content) {
    display: none;
  }
}
</style>
