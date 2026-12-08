<template>
  <main class="workspace-onboarding">
    <section class="workspace-card">
      <div class="workspace-mark" aria-hidden="true">
        <t-icon name="system-sum" size="30px" />
      </div>

      <template v-if="surfaces.showAccessRevoked">
        <div class="access-revoked-notice" role="alert">
          <t-icon name="error-circle" size="20px" aria-hidden="true" />
          <span>{{ $t('auth.workspaceOnboarding.accessRevoked') }}</span>
        </div>
        <p class="workspace-help">
          {{ $t('auth.workspaceOnboarding.accessRevokedRejoin') }}
        </p>
        <div class="workspace-actions workspace-actions--single">
          <t-button v-if="surfaces.showInvitations" theme="primary" variant="base" size="large" @click="invitationsVisible = true">
            <template #icon><t-icon name="mail" /></template>
            {{ $t('auth.workspaceOnboarding.invitations') }}
            <template v-if="authStore.pendingInvitationCount > 0">
              ({{ authStore.pendingInvitationCount }})
            </template>
          </t-button>
        </div>
      </template>

      <template v-else>
        <h1 v-if="authStore.singleTenant">{{ $t('auth.workspaceOnboarding.singleTenantTitle') }}</h1>
        <h1 v-else-if="surfaces.showCreate">{{ $t('auth.workspaceOnboarding.title') }}</h1>
        <h1 v-else>{{ $t('auth.workspaceOnboarding.inviteOnlyTitle') }}</h1>
        <p v-if="authStore.singleTenant" class="workspace-description">
          {{ $t('auth.workspaceOnboarding.singleTenantDescription') }}
        </p>
        <p v-if="authStore.singleTenant" class="workspace-help workspace-help--relogin">
          {{ $t('auth.workspaceOnboarding.singleTenantReloginHint') }}
        </p>
        <p v-else-if="surfaces.showCreate" class="workspace-description">
          {{ $t('auth.workspaceOnboarding.description') }}
        </p>
        <p v-else class="workspace-description">
          {{ $t('auth.workspaceOnboarding.inviteOnlyDescription') }}
        </p>

        <div v-if="policyLoading" class="policy-loading">
          <t-loading size="small" />
          <span>{{ authStore.singleTenant
            ? $t('auth.workspaceOnboarding.singleTenantLoading')
            : $t('auth.workspaceOnboarding.loadingPolicy') }}</span>
        </div>
        <div v-else-if="policyLoadFailed" class="policy-error" role="alert">
          <t-icon name="error-circle" size="20px" aria-hidden="true" />
          <span>{{ authStore.singleTenant
            ? $t('singleTenant.workspaceOnboarding.policyLoadFailed')
            : $t('auth.workspaceOnboarding.policyLoadFailed') }}</span>
          <t-button size="small" variant="text" @click="loadPolicy">
            {{ $t('auth.workspaceOnboarding.retry') }}
          </t-button>
          <!-- F-M9-4：/auth/me 失败时也要保留「查看邀请」入口，否则受限用户
               看到提示却没有任何可点的恢复路径。用原生 button 以便同一节点
               同时暴露文案与点击行为。F3：模式未知（尚未投影）不能当作已确认
               多空间，失败分支同样保留入口。 -->
          <button
            v-if="authStore.singleTenant || !authStore.singleTenantProjected"
            type="button"
            class="policy-error-action"
            @click="invitationsVisible = true"
          >
            {{ $t('auth.workspaceOnboarding.invitations') }}
          </button>
        </div>

        <template v-else>
          <div v-if="!surfaces.showCreate && !authStore.singleTenant" class="invite-only-notice">
            <t-icon name="lock-on" size="20px" aria-hidden="true" />
            <span>{{ $t('auth.workspaceOnboarding.inviteOnlyNotice') }}</span>
          </div>

          <div v-if="surfaces.showCreate || surfaces.showInvitations" class="workspace-actions" :class="{ 'workspace-actions--single': !surfaces.showCreate }">
            <t-button v-if="surfaces.showCreate" theme="primary" size="large" @click="createVisible = true">
              <template #icon><t-icon name="add" /></template>
              {{ $t('auth.workspaceOnboarding.create') }}
            </t-button>
            <t-button
              v-if="surfaces.showInvitations"
              :theme="surfaces.showCreate ? 'default' : 'primary'"
              :variant="surfaces.showCreate ? 'outline' : 'base'"
              size="large"
              @click="invitationsVisible = true"
            >
              <template #icon><t-icon name="mail" /></template>
              {{ $t('auth.workspaceOnboarding.invitations') }}
              <template v-if="authStore.pendingInvitationCount > 0">
                ({{ authStore.pendingInvitationCount }})
              </template>
            </t-button>
          </div>
        </template>

        <p v-if="!policyLoading && !policyLoadFailed && surfaces.showCreate" class="workspace-help">
          {{ $t('auth.workspaceOnboarding.help') }}
        </p>
        <p v-else-if="!policyLoading && !policyLoadFailed && !authStore.singleTenant" class="workspace-help">
          {{ $t('auth.workspaceOnboarding.inviteOnlyHelp') }}
        </p>

        <!-- F-M9-3：自动跳转用掉后（同一会话只跳一次），仍保留手动进入系统设置
             的入口，避免管理员被锁在引导页。 -->
        <button
          v-if="manualSettingsPath"
          type="button"
          class="workspace-help settings-entry"
          @click="openSystemSettings"
        >
          {{ $t('auth.workspaceOnboarding.openSystemSettings') }}
        </button>
      </template>

      <button class="logout-link" type="button" @click="handleLogout">
        {{ $t('auth.logout') }}
      </button>
    </section>

    <CreateTenantDialog v-if="!surfaces.showAccessRevoked && !authStore.singleTenant" v-model:visible="createVisible" @created="onTenantCreated" />
    <!-- 收件箱弹窗两种状态都挂载:撤销态的「查看邀请」恢复入口与正常态共用。 -->
    <MyInvitationsDialog v-model:visible="invitationsVisible" />
  </main>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import CreateTenantDialog from '@/components/CreateTenantDialog.vue'
import MyInvitationsDialog from '@/components/MyInvitationsDialog.vue'
import { logout as logoutApi } from '@/api/auth'
import type { TenantInfo } from '@/api/tenant'
import { useAuthStore } from '@/stores/auth'
import { resolveOnboardingSurfaces } from './workspaceOnboarding'

const router = useRouter()
const authStore = useAuthStore()
const createVisible = ref(false)
const invitationsVisible = ref(false)
const policyLoading = ref(true)
const policyLoadFailed = ref(false)

// 被移出所有空间时保留退出登录与「查看邀请」恢复入口;正常用户的创建/邀请分支与之前完全一致。
// 单租户（A11）：受限会话（invited 未接受）被送到这里，必须保留邀请入口，
// 只锁死「创建空间」；收件箱由同一页挂载并可接受邀请。
// B5-5：已无访问权限的账号（accessRevoked）单租户下同样要看到撤销提示与
// 邀请入口，不能显示「正在开通」。
const surfaces = computed(() =>
  authStore.singleTenant
    ? { showCreate: false, showInvitations: true, showAccessRevoked: authStore.accessRevoked }
    : resolveOnboardingSurfaces(authStore.canCreateTenant, authStore.accessRevoked)
)

// C10-2：系统管理员（平台级）没有普通成员记录时，不能停在邀请引导页；
// 单人租户下落到系统设置页，保留平台维护能力。普通受限用户不受影响。
// M1F：有待接受邀请时必须留在引导页，否则「查看邀请」入口不可达；同一会话
// 的自动跳转最多一次，从设置页返回后不再弹走，保证退出登录/查看邀请可点。
const AUTO_SETTINGS_REDIRECT_KEY = 'weknora_onboarding_auto_settings_redirected'

function systemAdminSettingsPath(): string | null {
  if (!authStore.singleTenant) return null
  // L2：与 manualSettingsPath 对齐——只有系统管理员能进入 system-global 分区；
  // 仅 canAccessAllTenants 的普通管理员自动跳过去会 403。
  if (!authStore.isSystemAdmin) return null
  if (authStore.hasValidTenant) return null
  if ((authStore.memberships ?? []).length > 0) return null
  if (authStore.pendingInvitationCount > 0) return null
  return '/platform/settings?section=system-global'
}

// F-M9-3：自动跳转是否已用掉不影响手动入口；只要当前管理员仍然符合
// 「单租户 + 无有效空间成员」的落点条件，就允许手动进入系统设置。
const manualSettingsPath = computed(() => {
  if (!authStore.singleTenant) return null
  // F4：Settings 的 system-global 分区只认系统管理员；仅有 canAccessAllTenants
  // 的用户点进手动入口也会 403，不提供该入口。
  if (!authStore.isSystemAdmin) return null
  if (authStore.hasValidTenant) return null
  if ((authStore.memberships ?? []).length > 0) return null
  return '/platform/settings?section=system-global'
})

async function openSystemSettings() {
  const path = manualSettingsPath.value
  if (!path) return
  await router.replace(path)
}

function autoSettingsRedirectedThisSession(): boolean {
  return sessionStorage.getItem(AUTO_SETTINGS_REDIRECT_KEY) === 'true'
}

// 返回本次邀请计数是否成功：false 表示请求/解析失败，此时不能把管理员
// 自动跳走（会把待处理邀请藏起来）。
async function loadPolicy(): Promise<boolean> {
  policyLoading.value = true
  policyLoadFailed.value = false
  try {
    const refreshed = await authStore.refreshFromAuthMe()
    if (!refreshed) {
      policyLoadFailed.value = true
      return false
    }
    return await authStore.fetchPendingInvitationCount()
  } finally {
    policyLoading.value = false
  }
}

onMounted(async () => {
  const countOk = await loadPolicy()
  const adminPath = systemAdminSettingsPath()
  if (countOk !== false && adminPath && !autoSettingsRedirectedThisSession()) {
    sessionStorage.setItem(AUTO_SETTINGS_REDIRECT_KEY, 'true')
    await router.replace(adminPath)
  }
})

watch(
  () => authStore.hasValidTenant,
  (ready) => {
    if (ready) router.replace('/platform/knowledge-bases')
  },
)

async function onTenantCreated(tenant: TenantInfo) {
  await authStore.refreshFromAuthMe()
  authStore.setSelectedTenant(tenant.id, tenant.name)
  await router.replace('/platform/knowledge-bases')
}

async function handleLogout() {
  await logoutApi()
  authStore.logout()
  // 新会话重新拥有一次自动跳转机会。
  sessionStorage.removeItem(AUTO_SETTINGS_REDIRECT_KEY)
  await router.replace('/login')
}
</script>

<style scoped lang="less">
.workspace-onboarding {
  min-height: 100vh;
  display: grid;
  place-items: center;
  padding: 32px 20px;
  background:
    radial-gradient(circle at 20% 10%, color-mix(in srgb, var(--td-brand-color) 12%, transparent), transparent 38%),
    var(--td-bg-color-page);
}

.workspace-card {
  width: min(520px, 100%);
  padding: 44px;
  border: 1px solid var(--td-component-stroke);
  border-radius: 20px;
  background: var(--td-bg-color-container);
  box-shadow: var(--td-shadow-2);
  text-align: center;
}

.workspace-mark {
  width: 64px;
  height: 64px;
  margin: 0 auto 22px;
  display: grid;
  place-items: center;
  border-radius: 18px;
  color: var(--td-brand-color);
  background: var(--td-brand-color-light);
}

h1 {
  margin: 0;
  color: var(--td-text-color-primary);
  font-size: 26px;
  line-height: 1.3;
}

.workspace-description,
.workspace-help {
  color: var(--td-text-color-secondary);
  line-height: 1.7;
}

.workspace-description {
  margin: 14px 0 28px;
}

.workspace-actions {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.workspace-actions--single {
  grid-template-columns: minmax(220px, 1fr);
}

.policy-loading,
.invite-only-notice,
.policy-error {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  min-height: 52px;
  margin-bottom: 18px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-base);
}

.policy-error {
  flex-wrap: wrap;
  padding: 12px 16px;
  border-radius: var(--app-radius-lg);
  color: var(--td-error-color);
  background: var(--td-error-color-light);
}

.policy-error-action,
.settings-entry {
  border: 0;
  padding: 4px 8px;
  color: var(--td-brand-color);
  background: transparent;
  font: inherit;
  cursor: pointer;
}

.policy-error-action:hover,
.settings-entry:hover {
  text-decoration: underline;
}

.settings-entry {
  margin: 8px auto 0;
  display: block;
}

.invite-only-notice {
  padding: 12px 16px;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-lg);
  color: var(--td-text-color-primary);
  background: var(--td-bg-color-secondarycontainer);
  line-height: 1.5;
}

.invite-only-notice :deep(.t-icon) {
  flex: 0 0 auto;
  color: var(--td-text-color-secondary);
}

/* 被移除空间的提示:复用现有错误提示配色,不引入动效。 */
.access-revoked-notice {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  margin-bottom: 18px;
  padding: 12px 16px;
  border-radius: var(--app-radius-lg);
  color: var(--td-error-color);
  background: var(--td-error-color-light);
  line-height: 1.5;
}

.access-revoked-notice :deep(.t-icon) {
  flex: 0 0 auto;
}

.workspace-help {
  margin: 24px 0 8px;
  font-size: var(--app-text-md);
}

.logout-link {
  border: 0;
  padding: 6px 10px;
  color: var(--td-text-color-secondary);
  background: transparent;
  cursor: pointer;
}

.logout-link:hover {
  color: var(--td-brand-color);
}

@media (max-width: 560px) {
  .workspace-card {
    padding: 32px 22px;
  }

  .workspace-actions {
    grid-template-columns: 1fr;
  }
}

/* 320px 极窄屏补漏：卡片再收紧一档，长标题/描述/工作区名允许断行，
   两个操作按钮保持单列且触控高度 ≥44px。 */
@media (max-width: 360px) {
  .workspace-onboarding {
    padding: 20px 12px;
  }

  .workspace-card {
    padding: 24px 16px;
  }

  h1 {
    font-size: var(--app-text-2xl);
    overflow-wrap: anywhere;
  }

  .workspace-description,
  .workspace-help,
  .invite-only-notice span {
    overflow-wrap: anywhere;
  }

  .workspace-actions,
  .workspace-actions--single {
    grid-template-columns: 1fr;
  }

  .workspace-actions :deep(.t-button) {
    min-height: 44px;
  }
}
</style>
