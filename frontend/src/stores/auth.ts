import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import type { UserInfo, TenantInfo, KnowledgeBaseInfo } from '@/api/auth'
import { userInfoFromApi } from '@/api/auth'
import type { TenantInfo as TenantInfoFromAPI } from '@/api/tenant'
import i18n from '@/i18n'
import { reloadFontFromStorage } from '@/composables/useFont'
import { reloadThemeFromStorage } from '@/composables/useTheme'
import { resetMigrationLatch } from '@/composables/preferenceStorage'
import { BUILTIN_QUICK_ANSWER_ID } from '@/api/agent'
import { useChatResourcesStore } from '@/stores/chatResources'
import { useEditorResourcesStore } from '@/stores/editorResources'
import { useOrganizationStore } from '@/stores/organization'
import { createSequencedRefresh } from '@/stores/sequencedRefresh'
import { useCapabilitiesStore } from '@/stores/capabilities'

// 登录响应写入会话的公共实现放在同级小文件，避免本 store 继续膨胀；
// 这里统一导出，登录页与启动流程都从 `@/stores/auth` 引用。
export { persistLoginResponseToStore } from '@/stores/authPersistence'

// F5：引导页写入 sessionStorage 的一次性自动跳转标记，普通登出也必须清掉，
// 否则同标签页重新登录会复用旧会话的标记、失去一次自动跳转机会。
const ONBOARDING_AUTO_REDIRECT_KEY = 'weknora_onboarding_auto_settings_redirected'

/** 登出时丢弃 Pinia 内的空间级资源缓存，避免 SPA 重登复用上一账号数据。 */
function clearSessionResourceCaches() {
  useChatResourcesStore().invalidate()
  useEditorResourcesStore().invalidate()
  useOrganizationStore().clearState()
}

// Per-user UI preferences are namespaced by user id in localStorage.
// Reload them whenever the active user changes.
function reloadUserPreferences() {
  // Reset the latch so migration runs once for the new active user.
  resetMigrationLatch()
  reloadFontFromStorage()
  reloadThemeFromStorage()
}

// C3：升级后旧会话的空间选择不可信；只认服务端 memberships（后端只返回
// active 行，投影没有 status 字段）。返回 null 表示没有可用空间。
// E4：preferredTenantId 是本次服务端响应确认的默认空间（登录/C3 归一），
// 命中时优先选它，避免把唯一有效成员当成遗留选择排除；未命中再走旧逻辑。
function selectSingleTenantMembership(
  list: Array<{ tenant_id: number; tenant_name?: string }>,
  legacyTenantId: number | null | undefined,
  preferredTenantId?: number | null,
): { tenant_id: number; tenant_name?: string } | null {
  if (preferredTenantId !== null && preferredTenantId !== undefined) {
    const preferred = String(preferredTenantId)
    const preferredMatch = list.find(
      (entry) => String(entry.tenant_id) === preferred,
    )
    if (preferredMatch) return preferredMatch
  }
  const legacy = legacyTenantId === null || legacyTenantId === undefined ? '' : String(legacyTenantId)
  const match = list.find((entry) => String(entry.tenant_id) !== legacy)
  return match ?? null
}

export const useAuthStore = defineStore('auth', () => {
  // 状态
  const user = ref<UserInfo | null>(null)
  const tenant = ref<TenantInfo | null>(null)
  const token = ref<string>('')
  const refreshToken = ref<string>('')
  const knowledgeBases = ref<KnowledgeBaseInfo[]>([])
  const currentKnowledgeBase = ref<KnowledgeBaseInfo | null>(null)
  const selectedTenantId = ref<number | null>(null)
  const selectedTenantName = ref<string | null>(null)
  const allTenants = ref<TenantInfoFromAPI[]>([])
  // memberships lists every tenant the user can authenticate into,
  // along with their role in each. Populated from /auth/login response.
  // v1 deployments will typically have length 1; the field is wired now
  // so PR 3 can render a tenant-switcher UI without a store migration.
  const memberships = ref<Array<{ tenant_id: number; tenant_name?: string; role: string }>>([])
  const isLiteMode = ref(false)
  // pendingInvitationCount is the number of pending tenant invitations
  // addressed to the current user. Renders as a badge next to the
  // avatar; updated by fetchPendingInvitationCount, which runs after
  // login, after tenant switch, and on a polling interval. Polling
  // (vs SSE) is fine — the count is checked rarely and a 1-2 minute
  // staleness window is acceptable for an inbox indicator.
  const pendingInvitationCount = ref<number>(0)
  // Authoritative deployment capability returned by /auth/me. Defaults to
  // false (fail-closed): we hide the "create workspace" affordance until
  // /auth/me confirms the deployment allows it, so an invitation-only
  // deployment never briefly flashes a create action the backend would
  // then reject with 403/2005.
  const canCreateTenant = ref(false)
  // accessRevoked 镜像 /auth/me(以及登录响应)的 capabilities.access_revoked。
  // 为 true 表示用户已被移出所有空间:引导页隐藏创建/邀请入口,后端拒绝
  // POST /tenants。仅用于 UI;真实权限以服务端为准(与 canCreateTenant 同)。
  const accessRevoked = ref(false)
  // 单租户外壳开关。权威值来自 /auth/me 顶层 single_tenant（A16 后端已投影）；
  // App.vue 再把 /auth/capabilities 的镜像值写回这里。缺省 false =
  // 旧后端/测试保持多空间现状。
  const singleTenant = ref(false)
  // F-M7：singleTenant 是否已被「显式投影」（/auth/me 顶层或登录响应能力）确认。
  // capabilities 镜像只在尚未显式投影时写回，避免迟到的旧能力值覆盖更权威的
  // /auth/me 投影；登出/清会话时复位。
  const singleTenantProjected = ref(false)
  // 单租户旧会话归一是否已完成（本浏览器配置只迁移一次，登出后重置）。
  // 用 localStorage 标记跨刷新记忆：否则归一写入的 selectedTenantId 会在
  // 下次刷新被当成「遗留选择」再次排除，导致正常用户被清空空间。
  const SINGLE_TENANT_NORMALIZED_KEY = 'weknora_single_tenant_normalized'
  let singleTenantMembershipNormalized = false
  // F7：邀请计数的请求代次。并发时只接受最新一次请求的响应，旧响应迟到
  // 不得把计数改回旧值。
  let pendingInvitationCountSeq = 0

  const autoAcceptInvitation = ref(false)

  // 计算属性
  const isLoggedIn = computed(() => {
    return !!token.value && !!user.value
  })

  const hasValidTenant = computed(() => {
    return !!tenant.value && !!tenant.value.id
  })

  const currentTenantId = computed(() => {
    return tenant.value?.id || ''
  })

  // currentTenantName resolves the active tenant's display name across the
  // app (sidebar, breadcrumbs, headers). It MUST follow the same active-
  // tenant rule as currentTenantRole / effectiveTenantId: the user's
  // selected override takes precedence over their home tenant. Reading
  // tenant.value.name alone would render the home tenant's name even after
  // the user switched, which is the bug TenantSelector already worked
  // around inline; this computed centralises that fallback ladder.
  const currentTenantName = computed(() => {
    const tid =
      selectedTenantId.value !== null && selectedTenantId.value !== undefined
        ? String(selectedTenantId.value)
        : tenant.value?.id
        ? String(tenant.value.id)
        : ''
    if (!tid) return ''
    if (selectedTenantId.value && selectedTenantName.value) {
      return selectedTenantName.value
    }
    const fromMembership = memberships.value.find((m) => String(m.tenant_id) === tid)
    if (fromMembership?.tenant_name) return fromMembership.tenant_name
    if (tenant.value && String(tenant.value.id) === tid) return tenant.value.name || ''
    return ''
  })

  const currentUserId = computed(() => {
    return user.value?.id || ''
  })

  const canAccessAllTenants = computed(() => {
    return user.value?.can_access_all_tenants || false
  })

  // isSystemAdmin reflects the platform-wide system-administrator flag
  // (User.IsSystemAdmin on the server). It is independent of per-tenant
  // Owner/Admin/Contributor/Viewer roles — a system admin can manage
  // global settings, built-in models, and other system admins regardless
  // of which tenant they're currently scoped into.
  //
  // SECURITY: same caveat as currentTenantRole — this value is hydrated
  // from localStorage on reload and is therefore tamper-prone client-side.
  // Use it ONLY to gate UI visibility (menu entries, route guards). All
  // real authorisation lives in the server-side RequireSystemAdmin
  // middleware (see internal/middleware/rbac.go). A user who flips this
  // bit in DevTools will get a 403 the moment they hit a guarded endpoint.
  const isSystemAdmin = computed(() => {
    return user.value?.is_system_admin === true
  })

  // currentTenantRole returns the user's role in the active tenant
  // (defaulting to '' when memberships have not been loaded). Used by
  // role-aware UI gating; PR 2 wires backend enforcement, PR 3 uses
  // this for menu/button visibility.
  //
  // It MUST read effectiveTenantId, not tenant.value.id. tenant.value is
  // the user's home tenant (set once on login from /auth/me's tenant
  // field); selectedTenantId is the active override applied by the
  // tenant switcher. Reading the wrong field used to leak Owner-level
  // UI to a Viewer who switched into a tenant where they were a Viewer
  // — every gate above (`hasRole(...)`) returned the home-tenant role.
  //
  // SECURITY: This value is read from localStorage (`weknora_memberships`)
  // and therefore MUST be treated as UI-rendering-only — any user can
  // tamper with localStorage and grant themselves "owner" here. All real
  // authorisation decisions live on the server (auth middleware resolves
  // the role from tenant_members on every request). Never branch
  // security-sensitive logic on this value alone.
  const currentTenantRole = computed(() => {
    const tid =
      selectedTenantId.value !== null && selectedTenantId.value !== undefined
        ? String(selectedTenantId.value)
        : tenant.value?.id
        ? String(tenant.value.id)
        : ''
    if (!tid) return ''
    const match = memberships.value.find((m) => String(m.tenant_id) === tid)
    if (match?.role) return match.role
    // Cross-tenant superuser visiting a tenant they're not a member of:
    // backend auth.go resolveTenantRole step2 grants a temporary Admin
    // role without writing tenant_members. Mirror that here so mutation
    // UIs aren't hidden in tenants the superuser switched into. Never
    // surface Owner — the backend caps the temporary grant at Admin too
    // (Owner-only ops like tenant deletion stay reserved for a real
    // Owner inside the target tenant).
    // 与后端 step2 两分支对齐：is_system_admin 无条件给临时 Admin；
    // can_access_all_tenants 需 crossTenantSwitch 场景。两个标志任一
    // 命中都按 Admin 渲染（8084 演练实证 is_system_admin-only 超管切换
    // 后曾因漏认此分支导致设置分区全部隐藏）。
    if (canAccessAllTenants.value || isSystemAdmin.value) return 'admin'
    return ''
  })

  // hasRole answers "is the current tenant role at least <min>?", used by
  // role-aware UI gating across KB / Agent / settings views. The numeric
  // ordering (viewer < contributor < admin < owner) mirrors the server-side
  // matrix in middleware/rbac.go so a v-if here lines up with the 403 the
  // backend would return.
  //
  // SECURITY: shares the same caveat as currentTenantRole — derived from
  // localStorage, MUST be treated as UI-rendering-only. Never rely on
  // hasRole() for security decisions; the server is the source of truth.
  const ROLE_LEVEL: Record<string, number> = {
    viewer: 10,
    contributor: 20,
    admin: 30,
    owner: 40,
  }
  const hasRole = (min: 'viewer' | 'contributor' | 'admin' | 'owner'): boolean => {
    return (ROLE_LEVEL[currentTenantRole.value] ?? 0) >= ROLE_LEVEL[min]
  }

  const effectiveTenantId = computed(() => {
    // 如果选择了其他空间，使用选择的空间ID，否则使用用户默认空间ID
    return selectedTenantId.value || (tenant.value?.id ? Number(tenant.value.id) : null)
  })

  // 操作方法
  const setUser = (userData: UserInfo) => {
    const previousId = user.value?.id
    user.value = userData
    // 保存到localStorage
    localStorage.setItem('weknora_user', JSON.stringify(userData))
    if (previousId !== userData.id) {
      reloadUserPreferences()
    }
  }

  const setTenant = (tenantData: TenantInfo | null) => {
    tenant.value = tenantData
    if (tenantData) {
      localStorage.setItem('weknora_tenant', JSON.stringify(tenantData))
    } else {
      localStorage.removeItem('weknora_tenant')
      setSelectedTenant(null, null)
    }
  }

  const setToken = (tokenValue: string) => {
    token.value = tokenValue
    localStorage.setItem('weknora_token', tokenValue)
  }

  const setRefreshToken = (refreshTokenValue: string) => {
    refreshToken.value = refreshTokenValue
    localStorage.setItem('weknora_refresh_token', refreshTokenValue)
  }

  const setKnowledgeBases = (kbList: KnowledgeBaseInfo[]) => {
    // 确保输入是数组
    knowledgeBases.value = Array.isArray(kbList) ? kbList : []
    localStorage.setItem('weknora_knowledge_bases', JSON.stringify(knowledgeBases.value))
  }

  const setCurrentKnowledgeBase = (kb: KnowledgeBaseInfo | null) => {
    currentKnowledgeBase.value = kb
    if (kb) {
      localStorage.setItem('weknora_current_kb', JSON.stringify(kb))
    } else {
      localStorage.removeItem('weknora_current_kb')
    }
  }

  // Wipe chat / KB selections that were saved under the previous tenant.
  // These keys are NOT tenant-scoped in storage; after a tenant switch they
  // would otherwise be reloaded verbatim and the chat input would post under
  // the new tenant with an Agent / model id that only existed in the old
  // tenant — backend 403s or "model not found". Called from setSelectedTenant
  // only on an actual tenant change, so logout / init paths are not touched.
  const clearTenantScopedClientState = () => {
    try {
      localStorage.removeItem('weknora_last_chat_model_id')
      localStorage.removeItem('weknora_current_kb')
      const raw = localStorage.getItem('WeKnora_settings')
      if (raw) {
        const parsed = JSON.parse(raw)
        if (parsed && typeof parsed === 'object') {
          parsed.selectedAgentId = BUILTIN_QUICK_ANSWER_ID
          parsed.selectedAgentSourceTenantId = null
          parsed.isAgentEnabled = false
          if (parsed.conversationModels && typeof parsed.conversationModels === 'object') {
            parsed.conversationModels.summaryModelId = ''
            parsed.conversationModels.rerankModelId = ''
            parsed.conversationModels.selectedChatModelId = ''
          }
          parsed.selectedKnowledgeBases = []
          parsed.selectedFiles = []
          parsed.selectedFileKbMap = {}
          parsed.knowledgeBaseId = ''
          localStorage.setItem('WeKnora_settings', JSON.stringify(parsed))
        }
      }
    } catch (e) {
      // localStorage may be disabled or contain malformed JSON — best effort.
      console.warn('[auth] failed to clear tenant-scoped client state', e)
    }
  }

  const setSelectedTenant = (tenantId: number | null, tenantName: string | null = null) => {
    const previousTenantId = selectedTenantId.value
    const tenantChanged = previousTenantId !== tenantId
    selectedTenantId.value = tenantId
    selectedTenantName.value = tenantName
    if (tenantId !== null) {
      localStorage.setItem('weknora_selected_tenant_id', String(tenantId))
      if (tenantName) {
        localStorage.setItem('weknora_selected_tenant_name', tenantName)
      }
    } else {
      localStorage.removeItem('weknora_selected_tenant_id')
      localStorage.removeItem('weknora_selected_tenant_name')
    }
    if (tenantChanged) {
      clearTenantScopedClientState()
    }
  }

  const setAllTenants = (tenants: TenantInfoFromAPI[]) => {
    allTenants.value = tenants
  }

  // M3：开关关闭、清会话、接受旧空间邀请时都要复位归一锁存，允许重新归一。
  const resetSingleTenantNormalization = () => {
    singleTenantMembershipNormalized = false
    localStorage.removeItem(SINGLE_TENANT_NORMALIZED_KEY)
  }

  const normalizeSingleTenantMemberships = (
    preferredTenantId?: number | null,
    persistOverride = true,
  ) => {
    if (singleTenantMembershipNormalized) return
    if (memberships.value.length === 0) {
      // 还没有服务端成员数据（登录前 / 受限会话）：只清掉遗留空间，不标记
      // 为已迁移，等真正的 memberships 到达后再归一。
      setTenant(null)
      return
    }
    singleTenantMembershipNormalized = true
    localStorage.setItem(SINGLE_TENANT_NORMALIZED_KEY, 'true')
    // F-M1-a：比较必须用「替换快照前」的生效空间；下面重建 tenant 后
    // effectiveTenantId 已经指向候选空间，再用它比较会把真实变化误判为未变。
    const previousEffectiveId =
      selectedTenantId.value ?? (tenant.value?.id != null ? Number(tenant.value.id) : null)
    const candidate = selectSingleTenantMembership(
      memberships.value,
      selectedTenantId.value,
      preferredTenantId,
    )
    if (!candidate) {
      // 没有服务端确认的默认空间 active 成员：清空旧空间进入受限引导。
      setTenant(null)
      return
    }
    const candidateId = Number(candidate.tenant_id)
    const currentTenant = tenant.value
    let effectiveTenant = currentTenant
    if (!currentTenant || Number(currentTenant.id) !== candidateId) {
      // 旧空间详情不可复用；用成员列表里的最小信息重建（其余字段留空，
      // 后续 /auth/me 会带回完整快照）。id 使用成员投影的数值形态。
      effectiveTenant = {
        id: candidateId,
        name: candidate.tenant_name || '',
        owner_id: user.value?.id || '',
        created_at: '',
        updated_at: '',
      } as unknown as TenantInfo
      setTenant(effectiveTenant)
    }
    // M2：只在生效空间真的变化时写 selected。当前空间已经等于候选空间且
    // selected 为 null 时不写，避免 null→默认空间被当成切换而清掉本地偏好；
    // 不写 X-Tenant-ID 时 JWT 仍指向默认空间，成员被移出后也走得到受限引导。
    // F9：tenant 快照未知（/auth/me 返回 tenant:null）时不算切换，persistOverride
    // 为 false，不持久化冗余覆盖头。
    if (persistOverride && previousEffectiveId !== candidateId) {
      setSelectedTenant(candidateId, candidate.tenant_name ?? null)
    }
  }

  const setMemberships = (
    list: Array<{ tenant_id: number; tenant_name?: string; role: string }>,
    preferredTenantId?: number | null,
    persistOverride = true,
  ) => {
    memberships.value = Array.isArray(list) ? list : []
    localStorage.setItem('weknora_memberships', JSON.stringify(memberships.value))
    if (singleTenant.value) {
      normalizeSingleTenantMemberships(preferredTenantId, persistOverride)
    }
  }

  // setPendingInvitationCount is the explicit setter used by the
  // polling composable below. Keeping the mutation behind a setter
  // matches the pattern of every other piece of auth state and lets
  // future devtools / strict-mode checks intercept the write.
  const setPendingInvitationCount = (n: number) => {
    // F7b：本地扣减（接受/拒绝成功）也必须递增代次，让此前在途的计数请求
    // 失效；否则旧轮询晚到会把角标改回旧值、复活已处理邀请。
    pendingInvitationCountSeq += 1
    pendingInvitationCount.value = Number.isFinite(n) && n >= 0 ? Math.floor(n) : 0
  }

  const setCanCreateTenant = (allowed: boolean) => {
    canCreateTenant.value = allowed
  }

  const setAccessRevoked = (revoked: boolean) => {
    accessRevoked.value = revoked === true
  }

  const markSingleTenantProjected = () => {
    singleTenantProjected.value = true
  }

  const setSingleTenant = (enabled: boolean) => {
    const next = enabled === true
    if (!next) resetSingleTenantNormalization()
    // M3：外壳关闭时清归一锁存；再次开启后必须能重新归一到默认空间。
    singleTenant.value = next
  }

  const setAutoAcceptInvitation = (enabled: boolean) => {
    autoAcceptInvitation.value = enabled
  }

  // fetchPendingInvitationCount hits the dedicated /me/invitations/
  // pending-count endpoint and updates the store. Errors are
  // swallowed — the badge degrades to its last-known value instead
  // of nagging the user with a toast. The caller can choose to fire
  // and forget (login flow) or await (manual refresh button).
  // 返回值表示本次计数是否成功（F-M9）：引导页只有在「成功且为 0」时才
  // 自动跳转，失败不能把待处理邀请藏起来。
  const fetchPendingInvitationCount = async (): Promise<boolean> => {
    // F7：按请求代次只接受最新响应，旧响应迟到不得覆盖新值。
    const requestSeq = ++pendingInvitationCountSeq
    // Import lazily to avoid circular module ordering between auth
    // store, axios interceptor, and i18n bootstrapping. The store is
    // imported by very early modules in main.ts; a top-level api
    // import would tighten that graph unnecessarily.
    try {
      const { getMyPendingInvitationCount } = await import('@/api/tenant/invitations')
      const resp = await getMyPendingInvitationCount()
      if (requestSeq !== pendingInvitationCountSeq) return false
      if (resp.success && resp.data) {
        setPendingInvitationCount(resp.data.pending_count)
        return true
      }
      return false
    } catch {
      // best-effort; keep last known value
      return false
    }
  }

  // Reconcile user / home tenant / memberships with GET /api/v1/auth/me.
  // Login only populated memberships once; SPA navigations skip
  // hydrateSessionFromToken when isLoggedIn is already true — so inviting
  // flows or revokes would leave the sidebar switcher stale until reload.
  //
  // 请求排序：refreshFromAuthMe 是「刷新」，结果必须来自本次调用之后发出的请求
  // （接受邀请 / 建空间 / 改空间信息之后调用，不能吃到侧栏悬停早先发出的那次响应）；
  // ensureAuthMe 是「首屏共用」，有请求在飞行就直接复用。登出会作废飞行中的请求，
  // 迟到的响应不再把会话写回来。
  // 本次会话是否已经用 /auth/me 校准过。登录响应 / 自动初始化只写入登录时的快照，
  // 之后第一次进入平台布局仍需校准一次；此后由写操作显式 refresh。
  let authMeSynced = false

  const authMeRequest = createSequencedRefresh<boolean>(async (isCurrent) => {
    try {
      const { getCurrentUser } = await import('@/api/auth')
      const response = await getCurrentUser()
      if (!isCurrent()) return false
      return applyAuthMeResponse(response)
    } catch {
      return false
    }
  })

  const refreshFromAuthMe = (): Promise<boolean> => authMeRequest.refresh()

  /** 会话内已校准过就直接返回，否则复用飞行中的 /auth/me，没有就拉一次。 */
  const ensureAuthMe = (): Promise<boolean> => {
    if (authMeSynced) return Promise.resolve(true)
    return authMeRequest.share()
  }

  type AuthMeResponse = Awaited<ReturnType<typeof import('@/api/auth')['getCurrentUser']>>
  const applyAuthMeResponse = (response: AuthMeResponse): boolean => {
    const u = response.data?.user
    if (!response.success || !u) return false

    setUser(userInfoFromApi(u, response.data?.tenant?.id))

    const tenantSnapshot = response.data?.tenant
    const list = response.data?.memberships
    // A16：/auth/me 顶层 single_tenant 是权威投影（后端 capabilities 里没有
    // 该字段，只有顶层）。缺失时保持 store 原值，不读不存在的回落。
    const projectedSingleTenant = response.data?.single_tenant
    if (typeof projectedSingleTenant === 'boolean') {
      setSingleTenant(projectedSingleTenant)
      // F-M7：本次响应是显式投影，留下标记供能力镜像判断先后。
      singleTenantProjected.value = true
    }
    // A12 双保险：单租户受限会话（memberships 为空）即使 /auth/me 带回了
    // home tenant，也不能当作有效空间；否则 onboarding 会立即跳平台页，
    // 邀请入口不可达。后端契约（tenant=null）修复后这里行为不变。
    const restrictedSingleTenant =
      singleTenant.value && (!Array.isArray(list) || list.length === 0)
    if (tenantSnapshot && !restrictedSingleTenant) {
      setTenant({
        id: String(tenantSnapshot.id) || '',
        name: tenantSnapshot.name || '',
        owner_id: tenantSnapshot.owner_id || u.id || '',
        description: tenantSnapshot.description,
        status: tenantSnapshot.status,
        business: tenantSnapshot.business,
        storage_quota: tenantSnapshot.storage_quota,
        storage_used: tenantSnapshot.storage_used,
        created_at: tenantSnapshot.created_at || new Date().toISOString(),
        updated_at: tenantSnapshot.updated_at || new Date().toISOString(),
      })
    } else {
      setTenant(null)
    }

    if (Array.isArray(list)) {
      // E4：本次 /auth/me 的 tenantSnapshot 即服务端确认的默认空间；受限会话
      // （无 memberships）不传 preferred，保持清空空间的原行为。
      const preferredTenantId = tenantSnapshot ? Number(tenantSnapshot.id) : undefined
      // F9：tenant 快照为 null 只表示查询失败，不能把成员归一当成「null→默认」
      // 的切换去持久化 X-Tenant-ID。
      setMemberships(
        list,
        restrictedSingleTenant ? undefined : preferredTenantId,
        tenantSnapshot != null,
      )
    }

    // B1：确认多空间后按 /auth/me 的 active 空间对账一次 selected 覆盖。
    // 冷启动模式未知时登录不写覆盖；这里用权威响应补上，避免刷新令牌轮换后
    // 请求按服务端 last-active 漂到别的空间而界面仍显示原空间。active 与 home
    // 相同时 JWT 已指向 home，不写冗余覆盖。
    // M2：只在用户还没手动选择空间（selected 为 null）时对账；迟到/过期的
    // /auth/me 不得覆盖用户已经手动切换的空间。
    // B1：多空间模式下没有 home（tenant_id=0）但 /auth/me 确认了有效 active
    // 时也要补写覆盖，否则刷新令牌轮换会按服务端 last-active 漂到别的空间。
    if (tenantSnapshot && singleTenantProjected.value && !singleTenant.value
      && selectedTenantId.value === null) {
      const activeId = Number(tenantSnapshot.id)
      const homeId = Number(user.value?.tenant_id)
      const noHome = !Number.isFinite(homeId) || homeId <= 0
      if (Number.isFinite(activeId) && activeId > 0 && (noHome || activeId !== homeId)) {
        setSelectedTenant(activeId, tenantSnapshot.name ?? null)
      }
    }

    const createCapability = response.data?.capabilities?.can_create_tenant
    if (typeof createCapability === 'boolean') {
      setCanCreateTenant(createCapability)
    }

    setAccessRevoked(response.data?.capabilities?.access_revoked === true)

    setAutoAcceptInvitation(response.data?.capabilities?.auto_accept_invitation === true)

    authMeSynced = true
    // 能力投影属于当前会话 + 当前空间：登录、切换空间、接受邀请后都会走
    // refreshFromAuthMe，这里顺带刷新。失败由 store 内部吞掉并保留上次值，
    // 不能影响登录主流程。
    void useCapabilitiesStore().refresh()
    return true
  }

  // 用 token 加入空间并刷新成员关系、切到新空间。失败时返回 ok:false 与机器
  // 可读的 reason（F11），提示与跳转交给调用方（store 不碰 router）：
  // - already_in_space：409 且 error.code 2400（账号已属其他空间）；
  // - membership_changed：其他 409（成员关系并发变化，刷新重试）；
  // - invitation_invalid：400/404/410（链接/角色失效）；
  // - error：网络错误或 5xx 等其余失败。
  const acceptInvitationByTokenAndRefresh = async (
    token: string,
  ): Promise<{
    ok: boolean
    reason?: 'already_in_space' | 'membership_changed' | 'invitation_invalid' | 'error'
    status?: number
    tenantId?: number
    tenantName?: string
  }> => {
    try {
      const { acceptInvitationByToken } = await import('@/api/tenant/invitations')
      const resp = await acceptInvitationByToken(token)
      if (!resp.success || !resp.data?.membership) {
        return { ok: false, reason: 'error' }
      }
      const tenantId = resp.data.membership.tenant_id
      const tenantName = resp.data.tenant_name
      // H-F1：单租户下先复位归一锁存，让随后的 /auth/me 用它带回的 preferred
      // 默认空间重新归一；接受前 selected 已是默认空间时，旧的「排除 selected」
      // 归一会把唯一成员关系也排除掉并 setTenant(null)，把成功会话清空。
      if (singleTenant.value) resetSingleTenantNormalization()
      // 刷新成员关系，并切到刚加入的空间。
      const refreshed = await refreshFromAuthMe()
      if (singleTenant.value) {
        // H-F1-2：/auth/me 失败时接受仍算成功，但归一保持 pending（不写 latch，
        // 也不按接受前的旧成员缓存归一）；成功时 applyAuthMe 已按 preferred 收敛。
        // F8：失败后再复位一次——接受与刷新之间可能已有更早的 /auth/me 落地并
        // 按接受前快照重新写回 latch，必须让下一次成功的 /auth/me 还能归一。
        if (!refreshed) resetSingleTenantNormalization()
        return { ok: true, tenantId, tenantName }
      }
      setSelectedTenant(tenantId, tenantName ?? null)
      return { ok: true, tenantId, tenantName }
    } catch (err) {
      // request.ts 的拒绝体形如 { status, error: { code, message } }；
      // 网络错误只有 message、没有 status。
      const failure = err as { status?: unknown; error?: { code?: unknown } } | null
      const status = typeof failure?.status === 'number' ? failure.status : undefined
      const code = typeof failure?.error?.code === 'number' ? failure.error.code : undefined
      if (status === 409) {
        return {
          ok: false,
          reason: code === 2400 ? 'already_in_space' : 'membership_changed',
          status,
        }
      }
      if (status === 400 || status === 404 || status === 410) {
        return { ok: false, reason: 'invitation_invalid', status }
      }
      return { ok: false, reason: 'error', status }
    }
  }

  const getSelectedTenant = () => {
    return selectedTenantId.value
  }

  const setLiteMode = (value: boolean) => {
    isLiteMode.value = value
    if (value) {
      localStorage.setItem('weknora_lite_mode', 'true')
    } else {
      localStorage.removeItem('weknora_lite_mode')
    }
  }

  const logout = () => {
    // 清空状态
    user.value = null
    tenant.value = null
    token.value = ''
    refreshToken.value = ''
    knowledgeBases.value = []
    currentKnowledgeBase.value = null
    selectedTenantId.value = null
    selectedTenantName.value = null
    allTenants.value = []
    memberships.value = []
    // L1：复用 setter 递增计数代次，让登出前发出的在途计数请求失效，
    // 旧轮询晚到不得把角标复活到已登出会话。
    setPendingInvitationCount(0)
    canCreateTenant.value = false
    accessRevoked.value = false
    singleTenant.value = false
    singleTenantProjected.value = false
    singleTenantMembershipNormalized = false
    autoAcceptInvitation.value = false
    authMeSynced = false
    // 飞行中的 /auth/me 作废：登出之后才返回的响应不能再 setUser / setTenant。
    authMeRequest.invalidate()
    // 能力缓存同样属于上一个会话，清空并作废飞行中的 /auth/capabilities。
    useCapabilitiesStore().reset()
    clearSessionResourceCaches()

    // 清空localStorage
    localStorage.removeItem('weknora_user')
    localStorage.removeItem('weknora_tenant')
    localStorage.removeItem('weknora_token')
    localStorage.removeItem('weknora_refresh_token')
    localStorage.removeItem('weknora_knowledge_bases')
    localStorage.removeItem('weknora_current_kb')
    localStorage.removeItem('weknora_selected_tenant_id')
    localStorage.removeItem('weknora_selected_tenant_name')
    localStorage.removeItem('weknora_memberships')
    localStorage.removeItem(SINGLE_TENANT_NORMALIZED_KEY)
    localStorage.removeItem('weknora_lite_mode')
    isLiteMode.value = false
    try {
      sessionStorage.removeItem('weknora_lite_last_path')
      // F5：一次性自动跳转标记属于当前会话，普通登出也要清，下一次登录才能
      // 重新获得一次跳转机会。
      sessionStorage.removeItem(ONBOARDING_AUTO_REDIRECT_KEY)
    } catch {
      /* ignore */
    }
    reloadUserPreferences()
  }

  const initFromStorage = () => {
    // 从localStorage恢复状态
    const storedUser = localStorage.getItem('weknora_user')
    const storedTenant = localStorage.getItem('weknora_tenant')
    const storedToken = localStorage.getItem('weknora_token')
    const storedRefreshToken = localStorage.getItem('weknora_refresh_token')
    const storedKnowledgeBases = localStorage.getItem('weknora_knowledge_bases')
    const storedCurrentKb = localStorage.getItem('weknora_current_kb')
    const storedSelectedTenantId = localStorage.getItem('weknora_selected_tenant_id')
    const storedSelectedTenantName = localStorage.getItem('weknora_selected_tenant_name')

    if (storedUser) {
      try {
        // 走 userInfoFromApi 把老 localStorage（可能缺新字段，如
        // is_system_admin）规范化一遍，避免「我新加了字段、但老登录态
        // 没经过登录响应处理过、字段就永远是 undefined」的死角。
        // 这是「漏拷 4 处」之外的第 5 个隐藏入口，专门给页面刷新走的。
        user.value = userInfoFromApi(JSON.parse(storedUser))
      } catch (e) {
        console.error(i18n.global.t('authStore.errors.parseUserFailed'), e)
      }
    }

    if (storedTenant) {
      try {
        tenant.value = JSON.parse(storedTenant)
      } catch (e) {
        console.error(i18n.global.t('authStore.errors.parseTenantFailed'), e)
      }
    }

    if (storedToken) {
      token.value = storedToken
    }

    if (storedRefreshToken) {
      refreshToken.value = storedRefreshToken
    }

    if (storedKnowledgeBases) {
      try {
        const parsed = JSON.parse(storedKnowledgeBases)
        knowledgeBases.value = Array.isArray(parsed) ? parsed : []
      } catch (e) {
        console.error(i18n.global.t('authStore.errors.parseKnowledgeBasesFailed'), e)
        knowledgeBases.value = []
      }
    }

    if (storedCurrentKb) {
      try {
        currentKnowledgeBase.value = JSON.parse(storedCurrentKb)
      } catch (e) {
        console.error(i18n.global.t('authStore.errors.parseCurrentKnowledgeBaseFailed'), e)
      }
    }

    if (storedSelectedTenantId) {
      try {
        selectedTenantId.value = Number(storedSelectedTenantId)
        if (storedSelectedTenantName) {
          selectedTenantName.value = storedSelectedTenantName
        }
      } catch (e) {
        console.error('Failed to parse selected tenant ID', e)
        selectedTenantId.value = null
        selectedTenantName.value = null
      }
    }

    const storedMemberships = localStorage.getItem('weknora_memberships')
    if (storedMemberships) {
      try {
        const parsed = JSON.parse(storedMemberships)
        memberships.value = Array.isArray(parsed) ? parsed : []
      } catch (e) {
        console.error('Failed to parse memberships', e)
        memberships.value = []
      }
    }

    isLiteMode.value = localStorage.getItem('weknora_lite_mode') === 'true'
    singleTenantMembershipNormalized =
      localStorage.getItem(SINGLE_TENANT_NORMALIZED_KEY) === 'true'
  }

  // 初始化时从localStorage恢复状态
  initFromStorage()

  return {
    // 状态
    user,
    tenant,
    token,
    refreshToken,
    knowledgeBases,
    currentKnowledgeBase,
    selectedTenantId,
    selectedTenantName,
    allTenants,
    memberships,
    pendingInvitationCount,
    canCreateTenant,
    accessRevoked,
    singleTenant,
    singleTenantProjected,
    autoAcceptInvitation,

    // 计算属性
    isLoggedIn,
    hasValidTenant,
    currentTenantId,
    currentTenantName,
    currentUserId,
    canAccessAllTenants,
    isSystemAdmin,
    currentTenantRole,
    hasRole,
    effectiveTenantId,
    isLiteMode,

    // 方法
    setUser,
    setTenant,
    setToken,
    setRefreshToken,
    setKnowledgeBases,
    setCurrentKnowledgeBase,
    setSelectedTenant,
    setAllTenants,
    setMemberships,
    setPendingInvitationCount,
    setCanCreateTenant,
    setAccessRevoked,
    setSingleTenant,
    markSingleTenantProjected,
    resetSingleTenantNormalization,
    setAutoAcceptInvitation,
    fetchPendingInvitationCount,
    refreshFromAuthMe,
    ensureAuthMe,
    acceptInvitationByTokenAndRefresh,
    getSelectedTenant,
    setLiteMode,
    logout,
    initFromStorage
  }
})
