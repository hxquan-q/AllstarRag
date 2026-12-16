<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { MessagePlugin, NotifyPlugin } from 'tdesign-vue-next'
import ProtectedResourcePreview from '@/components/ProtectedResourcePreview.vue'
import ManualKnowledgeEditor from '@/components/manual-knowledge-editor.vue'
import UploadConfirmHost from '@/components/UploadConfirmHost.vue'
import { useAuthStore } from '@/stores/auth'
import { useCapabilitiesStore } from '@/stores/capabilities'
import { isCustomerViewer } from '@/config/customerAccess'
import { useSettingsStore } from '@/stores/settings'
import { getCurrentUser, userInfoFromApi } from '@/api/auth'
import { consumePendingTenantSwitchToast } from '@/utils/tenantSwitch'
import { useRoleLabel } from '@/composables/useRoleLabel'
import { notifyLoginSuccess } from '@/utils/loginNotify'
import { renderWorkspaceNotifyContent } from '@/utils/workspaceNotifyContent'

// TDesign locale configs
import enUSConfig from 'tdesign-vue-next/esm/locale/en_US'
import zhCNConfig from 'tdesign-vue-next/esm/locale/zh_CN'
import koKRConfig from 'tdesign-vue-next/esm/locale/ko_KR'
import jaJPConfig from 'tdesign-vue-next/esm/locale/ja_JP'
import ruRUConfig from 'tdesign-vue-next/esm/locale/ru_RU'
import zhTWConfig from 'tdesign-vue-next/esm/locale/zh_TW'

const { locale, t, tm } = useI18n()
const { formatRole, roleIcon } = useRoleLabel()
const router = useRouter()
const authStore = useAuthStore()
const capabilitiesStore = useCapabilitiesStore()
// /auth/capabilities 是 single_tenant 的权威投影；镜像到 auth store，
// 组件与路由统一消费 authStore.singleTenant（缺失 = false，兼容旧后端）。
// C9：能力尚未 loaded 时不能镜像默认 false，否则会覆盖已确认的 true。
// F-M7：/auth/me 或登录响应已显式投影 single_tenant 后，迟到的能力镜像
// （部署开关切换前发出的旧请求）不得覆盖更权威的投影。
watch(
  () => capabilitiesStore.singleTenant,
  (enabled) => {
    if (!capabilitiesStore.loaded) return
    if (authStore.singleTenantProjected) return
    authStore.setSingleTenant(enabled === true)
  },
  { immediate: true })
const settingsStore = useSettingsStore()
// 登录 → 主界面的整页过渡只给客户版（AC-27）。管理员把 css 关掉，
// Transition 只负责切换组件、不挂任何过渡类，行为与改造前一致（C6）。
const isCustomer = computed(() => isCustomerViewer(authStore))

const tdLocaleMap: Record<string, object> = {
  'en-US': enUSConfig,
  'zh-CN': zhCNConfig,
  'zh-TW': zhTWConfig,
  'ko-KR': koKRConfig,
  'ja-JP': jaJPConfig,
  'ru-RU': ruRUConfig,
}

const tdGlobalConfig = computed(() => tdLocaleMap[locale.value] || enUSConfig)

const decodeOIDCResult = (encoded: string) => {
  const normalized = encoded.replace(/-/g, '+').replace(/_/g, '/')
  const padded = normalized + '='.repeat((4 - normalized.length % 4) % 4)
  const binary = window.atob(padded)
  const bytes = Uint8Array.from(binary, char => char.charCodeAt(0))
  return JSON.parse(new TextDecoder().decode(bytes))
}

const clearOIDCCallbackState = (path = '/') => {
  window.history.replaceState({}, document.title, path)
}

const syncOIDCUserContext = async () => {
  // F6：OIDC 回调入口先清掉上一会话遗留的 selected / X-Tenant-ID 覆盖，
  // 否则首个 /auth/me 会带着旧 header 发出去，可能先 403 或解析到旧空间。
  authStore.setSelectedTenant(null, null)
  const currentUserResponse = await getCurrentUser()
  if (!currentUserResponse.success || !currentUserResponse.data?.user) {
    throw new Error(currentUserResponse.message || 'Failed to get user information')
  }

  const { user, tenant, memberships, capabilities } = currentUserResponse.data
  authStore.setUser(userInfoFromApi(user, tenant?.id))
  if (tenant) {
    authStore.setTenant({
      id: String(tenant.id) || '',
      name: tenant.name || '',
      owner_id: tenant.owner_id || user.id || '',
      description: tenant.description,
      status: tenant.status,
      business: tenant.business,
      storage_quota: tenant.storage_quota,
      storage_used: tenant.storage_used,
      created_at: tenant.created_at || new Date().toISOString(),
      updated_at: tenant.updated_at || new Date().toISOString()
    })
  } else {
    authStore.setTenant(null)
  }
  // Refresh memberships so currentTenantRole reflects any role change
  // since the last login (e.g. an Owner demoted us to Viewer in a
  // peer tenant). Without this, memberships stay frozen at the
  // login-time snapshot and the UI silently lies about our authority.
  if (Array.isArray(memberships)) {
    authStore.setMemberships(memberships)
  }
  if (typeof capabilities?.can_create_tenant === 'boolean') {
    authStore.setCanCreateTenant(capabilities.can_create_tenant)
  }
  // C9：/auth/me 顶层 single_tenant 是本次响应的权威值（A16 后端已投影）。
  // capabilities 里没有该字段，不读不存在的回落；能力镜像由上方 watch 负责。
  const projectedSingleTenant = currentUserResponse.data.single_tenant
  if (typeof projectedSingleTenant === 'boolean') {
    authStore.markSingleTenantProjected()
    authStore.setSingleTenant(projectedSingleTenant)
  }
  authStore.setAccessRevoked(capabilities?.access_revoked === true)
  // F-M1 / P2-R10-OIDC-7D2A：复用密码登录（authPersistence）的投影守卫。
  // 只有「已确认投影且外壳关闭」（多空间）时才写 X-Tenant-ID 覆盖；单租户
  // 已确认或尚未确认投影时不写。OIDC 与密码登录同样不能在成员被移出后
  // 仍带旧默认空间 header 提前 403。旧 selected 可能被上面的成员归一写入，
  // 这里统一按守卫收口，保证最终不残留覆盖。
  const keepActiveTenantOverride =
    authStore.singleTenantProjected && !authStore.singleTenant
  const activeIdNum = tenant?.id != null ? Number(tenant.id) : NaN
  const homeIdNum = user.tenant_id != null ? Number(user.tenant_id) : NaN
  if (keepActiveTenantOverride
    && Number.isFinite(activeIdNum) && Number.isFinite(homeIdNum) && activeIdNum !== homeIdNum) {
    authStore.setSelectedTenant(activeIdNum, tenant?.name || null)
  } else {
    authStore.setSelectedTenant(null, null)
  }
}

const persistOIDCLoginResponse = async (response: any) => {
  if (!response.token) {
    throw new Error(response.message || 'OIDC login failed')
  }

  authStore.setToken(response.token)
  if (response.refresh_token) {
    authStore.setRefreshToken(response.refresh_token)
  }

  await syncOIDCUserContext()

  // OIDC 跳转前暂存的邀请 token：拿到会话后兑换并进入对应空间。
  const pendingInviteToken = sessionStorage.getItem('weknora_pending_invite_token')
  if (pendingInviteToken) {
    const result = await authStore.acceptInvitationByTokenAndRefresh(pendingInviteToken)
    await nextTick()
    if (result.ok) {
      // 只有兑换成功才移除暂存 token。
      sessionStorage.removeItem('weknora_pending_invite_token')
      MessagePlugin.success(t('inviteRegister.joined'))
    } else {
      // F11：失败时按原因提示。已属其他空间/成员变化说明链接仍有效，保留 token
      // 供换账号或刷新后重试；只有确认链接失效（invitation_invalid）才清除。
      // 网络/5xx 同样保留，避免把仍可用的链接丢掉。
      if (result.reason === 'invitation_invalid') {
        sessionStorage.removeItem('weknora_pending_invite_token')
      }
      if (result.reason === 'already_in_space') {
        MessagePlugin.warning(t('inviteRegister.alreadyInSpace'))
      } else if (result.reason === 'membership_changed') {
        MessagePlugin.warning(t('inviteRegister.membershipChanged'))
      } else if (result.reason === 'error') {
        // 网络/5xx 不是链接失效：用专用提示，token 已按上方规则保留。
        MessagePlugin.warning(t('inviteRegister.networkError'))
      } else {
        MessagePlugin.warning(t('inviteRegister.invalidBody'))
      }
    }
    // 会话已有效，无论 token 是否兑换成功都进入应用。
    router.replace('/platform/knowledge-bases')
    return
  }

  await nextTick()
  router.replace(authStore.hasValidTenant ? '/platform/knowledge-bases' : '/onboarding/workspace')
}

const handleGlobalOIDCCallback = async () => {
  const hash = window.location.hash.startsWith('#') ? window.location.hash.slice(1) : ''
  if (!hash) return

  const params = new URLSearchParams(hash)
  const oidcError = params.get('oidc_error')
  const oidcErrorDescription = params.get('oidc_error_description')
  const oidcResult = params.get('oidc_result')

  if (!oidcError && !oidcResult) return

  if (oidcError) {
    clearOIDCCallbackState('/login')
    await router.replace('/login')
    MessagePlugin.error(oidcErrorDescription || 'OIDC login failed')
    return
  }

  try {
    if (!oidcResult) {
      clearOIDCCallbackState('/login')
      await router.replace('/login')
      MessagePlugin.error('OIDC login failed')
      return
    }

    const response = decodeOIDCResult(oidcResult)
    if (response.success) {
      clearOIDCCallbackState('/')
      await persistOIDCLoginResponse(response)
      notifyLoginSuccess(response, t, tm, formatRole, roleIcon)
      return
    }

    clearOIDCCallbackState('/login')
    await router.replace('/login')
    MessagePlugin.error(response.message || 'OIDC login failed')
  } catch (error: any) {
    console.error('Global OIDC callback handling failed:', error)
    authStore.logout()
    clearOIDCCallbackState('/login')
    await router.replace('/login')
    MessagePlugin.error(error.message || 'OIDC login failed')
  }
}

let updateCheckTimer: ReturnType<typeof setInterval> | null = null

// Pending invitations poll: fires once on mount (logged-in case) and
// then every 2 minutes. Light enough to keep the avatar-row badge
// near-live without slamming the API, and avoids the cost of a
// dedicated SSE/WebSocket connection. Stopped on logout via the
// computed below.
let invitationPollTimer: ReturnType<typeof setInterval> | null = null
const INVITATION_POLL_INTERVAL_MS = 2 * 60 * 1000

const startInvitationPolling = () => {
  if (invitationPollTimer || !authStore.isLoggedIn) return
  // Immediate fetch so the badge is correct before the first tick.
  authStore.fetchPendingInvitationCount()
  invitationPollTimer = setInterval(() => {
    if (!authStore.isLoggedIn) return
    authStore.fetchPendingInvitationCount()
  }, INVITATION_POLL_INTERVAL_MS)
}

const stopInvitationPolling = () => {
  if (invitationPollTimer) {
    clearInterval(invitationPollTimer)
    invitationPollTimer = null
  }
}

// React to login/logout via the store's isLoggedIn computed. Watching
// here (rather than only on first mount) handles the OIDC callback
// flow where the user logs in well after App.vue has already mounted.
watch(
  () => authStore.isLoggedIn,
  (logged) => {
    if (logged) startInvitationPolling()
    else stopInvitationPolling()
  },
  { immediate: true },
)

// 切换空间后会 hard reload；切换前 stash 的 toast 这里 consume 并弹出，
// 这样 toast 显示在新页面上，duration 才真正生效。
const showPendingTenantSwitchToast = () => {
  const pending = consumePendingTenantSwitchToast()
  if (!pending) return
  const templateKey = pending.role
    ? 'tenant.switchSuccessContentWithRole'
    : 'tenant.switchSuccessContent'
  // Use tm() not t() — vue-i18n v11's `t()` replaces unspecified named
  // placeholders with empty strings, which would strip {name}/{role}
  // before the chip renderer can split on them. tm() returns the raw
  // message verbatim.
  const rawTemplate = tm(templateKey)
  const template = typeof rawTemplate === 'string' ? rawTemplate : ''
  NotifyPlugin.success({
    title: t('tenant.switchSuccessTitle'),
    content: renderWorkspaceNotifyContent({
      template,
      name: pending.name,
      roleLabel: pending.role,
      roleEnum: pending.roleEnum,
      roleIconName: pending.roleEnum ? roleIcon(pending.roleEnum) : undefined,
    }),
    duration: 6000,
    closeBtn: true,
  })
}

onMounted(() => {
  handleGlobalOIDCCallback()
  showPendingTenantSwitchToast()

  // Auto check for updates on startup
  setTimeout(() => {
    if (settingsStore.isAutoCheckUpdateEnabled) {
      // @ts-ignore
      if (window.go && window.go.main && window.go.main.App && window.go.main.App.AutoCheckForUpdates) {
        // @ts-ignore
        window.go.main.App.AutoCheckForUpdates()
      }
    }
  }, 2000)

  // Periodically check for updates (every 4 hours)
  updateCheckTimer = setInterval(() => {
    if (settingsStore.isAutoCheckUpdateEnabled) {
      // @ts-ignore
      if (window.go && window.go.main && window.go.main.App && window.go.main.App.AutoCheckForUpdates) {
        // @ts-ignore
        window.go.main.App.AutoCheckForUpdates()
      }
    }
  }, 4 * 60 * 60 * 1000)
})

onUnmounted(() => {
  if (updateCheckTimer) {
    clearInterval(updateCheckTimer)
  }
  stopInvitationPolling()
})

</script>
<template>
  <t-config-provider :globalConfig="tdGlobalConfig">
    <div id="app">
      <!-- 客户版整页切换（登录 → 主界面）用 customer-motion.css 里的 customer-page 过渡；
           管理员 :css 为 false，不产生任何动画，且不启用 out-in 的等待。
           Vue Router 4 要求用 v-slot 把组件交给 Transition。 -->
      <RouterView v-slot="{ Component }">
        <Transition :name="isCustomer ? 'customer-page' : 'app-noop'" :css="isCustomer"
          :mode="isCustomer ? 'out-in' : undefined">
          <component :is="Component" />
        </Transition>
      </RouterView>
      <ManualKnowledgeEditor />
      <ProtectedResourcePreview />
      <UploadConfirmHost />
    </div>
  </t-config-provider>
</template>
<style>
html {
  /* 提示 UA 使用对应配色绘制滚动条等，减少主题切换时的额外重绘 */
  color-scheme: light dark;
}

body,
html,
#app {
  width: 100%;
  height: 100%;
  margin: 0;
  padding: 0;
  font-size: 14px;
  font-family: var(--app-font-family);
  -webkit-font-smoothing: antialiased;
  -moz-osx-font-smoothing: grayscale;
  background: var(--td-bg-color-page);
  color: var(--td-text-color-primary);
}

#app {
  /* 独立合成层，减轻 WebKit 全量重绘时整窗与内容的撕裂感（桌面 WebView 尤其明显） */
  isolation: isolate;
  transform: translateZ(0);
  backface-visibility: hidden;
}
</style>
