import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  listSystemAdmins,
  listUsers,
  resolveUserManagementError,
  type UserManagementListParams,
  type UserManagementListResponse,
  type UserManagementListScope,
  type WorkspaceRoleCounts,
} from '@/api/user-management'
import type { TenantRole } from '@/api/tenant/members'
import { useAuthStore } from '@/stores/auth'
import { useCapabilitiesStore } from '@/stores/capabilities'
import {
  systemAdminToUserRow,
  toUserRow,
  type DirectoryEntry,
  type DirectoryRole,
  type UserRow,
} from './types'

const DEFAULT_PAGE_SIZE = 20
const SEARCH_DEBOUNCE_MS = 300
/** 超管列表接口单次最多返回 200 条；计数与过滤需要完整列表。 */
const SYSTEM_ADMIN_PAGE_SIZE = 200

const EMPTY_ROLE_COUNTS: WorkspaceRoleCounts = {
  viewer: 0,
  contributor: 0,
  admin: 0,
  owner: 0,
}

/**
 * 用户管理页的状态与数据加载。
 *
 * 权限只读 capabilities store 的投影（C4：前端只做界面门控）；
 * 真正的放行仍由后端逐接口校验。
 */
export function useUserManagement() {
  const { t } = useI18n()
  const auth = useAuthStore()
  const capabilities = useCapabilitiesStore()

  const selectedRole = ref<DirectoryRole>('owner')
  /** 空间筛选（Q34）：current 默认；other/all 仅系统管理员界面可见，后端放行。 */
  const scope = ref<UserManagementListScope>('current')
  const searchQuery = ref('')
  /** 已应用的搜索词（去首尾空白）：请求、列表键与翻页判定都用它，不直接用输入草稿。 */
  const appliedQuery = ref('')
  const page = ref(1)
  const pageSize = ref(DEFAULT_PAGE_SIZE)
  const rows = ref<UserRow[]>([])
  const total = ref(0)
  const roleCounts = ref<WorkspaceRoleCounts>({ ...EMPTY_ROLE_COUNTS })
  const systemAdminCount = ref(0)
  /** 「无空间」目录徽标计数；仅 scope=all 响应携带该键。 */
  const noMembershipCount = ref(0)
  const loading = ref(false)
  const error = ref('')
  const initialized = ref(false)
  /**
   * 最近一次「已接受成功响应」的列表键：租户/目录/空间视图/页码/每页条数/搜索词。
   * 旧响应与错误响应不更新它，同键重载键不变；UserTable 据此决定是否回顶。
   */
  const acceptedListKey = ref('')

  const tenantId = computed(() => auth.effectiveTenantId)
  const currentUserId = computed(() => auth.currentUserId)
  const canView = computed(() => capabilities.can('user.view'))
  const isSystemAdmin = computed(() => capabilities.isSystemAdmin)
  // 单租户外壳开启时不再提供跨空间筛选（空间范围选择器）。
  const singleTenant = computed(() => capabilities.singleTenant === true)
  // 当前空间内的角色；系统管理员的能力由 isSystemAdmin 旁路，不依赖此值。
  const actorRole = computed<TenantRole | ''>(() => {
    const role = capabilities.role
    if (role === 'owner' || role === 'admin' || role === 'contributor' || role === 'viewer') {
      return role
    }
    return ''
  })
  const can = (capability: string) => capabilities.can(capability)
  const ownerCount = computed(() => roleCounts.value.owner)
  // 能力还没拉回来时先显示加载态，避免闪一下“无权限”。
  const capabilitiesPending = computed(() => !capabilities.loaded && capabilities.loading)

  // 只接受最后一次请求的结果，切换目录/搜索时旧请求直接丢弃。
  let requestSeq = 0
  let searchTimer: ReturnType<typeof setTimeout> | null = null
  /** 在途列表请求的页码；非第一页请求在输入搜索词时立即作废（F13）。 */
  let inflightPage: number | null = null

  // 目录计数；scope=other/all 时后端按视图内去重用户数返回，键可能缺 0 值。
  // T08 后 admin 目录与后端单角色一一对应，不再有 contributor+admin
  // 聚合双计，徽标恒为数字。
  const directoryCount = (key: DirectoryRole): number | null => {
    if (key === 'system_admin') return systemAdminCount.value
    if (key === 'no_space') return noMembershipCount.value
    return roleCounts.value[key as 'owner' | 'admin' | 'viewer'] ?? 0
  }

  /** 「无空间」目录（T44）只在超管的全平台视图存在。 */
  const canSeeNoSpaceDirectory = computed(
    () => capabilities.isSystemAdmin && scope.value === 'all',
  )

  // 左目录（T08 收敛）：owner/admin/viewer 三类，超管视角另加系统管理员，
  // 超管 scope=all 再追加「无空间」。
  const directoryEntries = computed<DirectoryEntry[]>(() => {
    const entries: DirectoryEntry[] = []
    if (capabilities.isSystemAdmin) {
      entries.push({
        key: 'system_admin',
        label: t('userManagement.directory.systemAdmin'),
        count: systemAdminCount.value,
      })
    }
    entries.push(
      {
        key: 'owner',
        label: singleTenant.value
          ? t('singleTenant.role.owner')
          : t('userManagement.directory.owner'),
        count: directoryCount('owner'),
      },
      { key: 'admin', label: t('userManagement.directory.admin'), count: directoryCount('admin') },
      { key: 'viewer', label: t('userManagement.directory.viewer'), count: directoryCount('viewer') },
    )
    if (canSeeNoSpaceDirectory.value) {
      entries.push({
        key: 'no_space',
        label: t('userManagement.directory.noSpace'),
        count: directoryCount('no_space'),
      })
    }
    return entries
  })

  function clearSearchTimer() {
    if (searchTimer) {
      clearTimeout(searchTimer)
      searchTimer = null
    }
  }

  /** 分页拉完整个超管列表：接口不支持搜索/角色筛选，搜索在本地做。 */
  async function fetchAllSystemAdmins(): Promise<UserRow[]> {
    const collected: UserRow[] = []
    let offset = 0
    let reportedTotal = 0
    do {
      const response = await listSystemAdmins({ offset, limit: SYSTEM_ADMIN_PAGE_SIZE })
      reportedTotal = response.total ?? 0
      const admins = response.admins ?? []
      collected.push(...admins.map(systemAdminToUserRow))
      offset += admins.length
      if (admins.length === 0) break
    } while (collected.length < reportedTotal)
    systemAdminCount.value = reportedTotal
    return collected
  }

  function filterSystemAdmins(items: UserRow[], query: string): UserRow[] {
    const keyword = query.trim().toLowerCase()
    if (!keyword) return items
    return items.filter((row) => {
      const email = row.email?.toLowerCase() ?? ''
      const username = row.username?.toLowerCase() ?? ''
      return email.includes(keyword) || username.includes(keyword)
    })
  }

  function parseListResponse(response: UserManagementListResponse) {
    if (!response.success || !response.data) {
      throw new Error(response.message || 'user management list failed')
    }
    return response.data
  }

  /**
   * 目录对应的列表请求。owner/admin/viewer 目录与后端角色一一对应，
   * 单角色直查（T08），total/分页由后端按去重用户计算（T22）。
   * 「无空间」目录（T44）只带 without_membership，不携带 role
   * （无空间账号没有角色，两者互斥）。
   */
  async function fetchDirectoryList(
    tenantId: number | string,
    query: string,
  ): Promise<{
    items: UserRow[]
    total: number
    roleCounts?: WorkspaceRoleCounts
    noMembershipCount?: number
  }> {
    const params: UserManagementListParams = {
      scope: scope.value,
      q: query || undefined,
      page: page.value,
      page_size: pageSize.value,
    }
    if (selectedRole.value === 'no_space') {
      params.without_membership = true
    } else {
      params.role = selectedRole.value as TenantRole
    }
    const data = parseListResponse(await listUsers(tenantId, params))
    return {
      items: (data.items ?? []).map(toUserRow),
      total: data.total ?? 0,
      roleCounts: data.role_counts,
      noMembershipCount: data.no_membership_count,
    }
  }

  /** 当前请求对应的列表键（在发请求前取快照，避免响应回来时已被新输入改掉）。 */
  function currentListKey(): string {
    return [
      tenantId.value ?? '',
      selectedRole.value,
      scope.value,
      page.value,
      pageSize.value,
      appliedQuery.value,
    ].join('|')
  }

  async function load() {
    if (!canView.value) return
    const currentSeq = ++requestSeq
    // 请求时快照：key、过滤、分页都用同一组值（F12）。
    const requestQuery = appliedQuery.value
    const requestPage = page.value
    const requestPageSize = pageSize.value
    const requestKey = currentListKey()
    inflightPage = requestPage
    loading.value = true
    error.value = ''
    try {
      if (selectedRole.value === 'system_admin') {
        const all = await fetchAllSystemAdmins()
        if (currentSeq !== requestSeq) return
        const filtered = filterSystemAdmins(all, requestQuery)
        total.value = filtered.length
        const start = (requestPage - 1) * requestPageSize
        rows.value = filtered.slice(start, start + requestPageSize)
      } else {
        const currentTenantId = tenantId.value
        if (currentTenantId == null) {
          rows.value = []
          total.value = 0
          acceptedListKey.value = requestKey
          return
        }
        const result = await fetchDirectoryList(currentTenantId, requestQuery)
        if (currentSeq !== requestSeq) return
        rows.value = result.items
        total.value = result.total
        if (result.roleCounts) {
          roleCounts.value = result.roleCounts
        }
        // 仅 scope=all 响应带该键；其他视图不渲染无空间目录，0 无副作用。
        noMembershipCount.value = result.noMembershipCount ?? 0
      }
      // 只在这里记录已接受列表键：旧序号响应与 catch 错误分支都不会走到。
      acceptedListKey.value = requestKey
      initialized.value = true
    } catch (loadError) {
      if (currentSeq !== requestSeq) return
      error.value = resolveUserManagementError(loadError)
      rows.value = []
      total.value = 0
    } finally {
      if (currentSeq === requestSeq) {
        loading.value = false
        inflightPage = null
      }
    }
  }

  /** 超管目录的计数在未选中该目录时也要显示，单独取一次 total。 */
  async function loadSystemAdminCount() {
    if (!capabilities.isSystemAdmin) return
    try {
      const response = await listSystemAdmins({ offset: 0, limit: 1 })
      systemAdminCount.value = response.total ?? 0
    } catch {
      // 计数只是目录提示，失败不影响当前表格；选中超管目录时
      // 真正的加载错误会由 load() 展示。
    }
  }

  function selectRole(role: DirectoryRole) {
    if (role === selectedRole.value) return
    if (role === 'system_admin' && !capabilities.isSystemAdmin) return
    // 「无空间」目录只存在于超管的全平台视图；目录不存在时选中无效。
    if (role === 'no_space' && !canSeeNoSpaceDirectory.value) return
    clearSearchTimer()
    // 防抖未触发就切目录：沿用旧行为，把当前草稿词视为已应用。
    appliedQuery.value = searchQuery.value.trim()
    selectedRole.value = role
    page.value = 1
    void load()
  }

  /** 切换空间筛选（Q34）：回到第一页重新加载；other/all 仅超管可见，入口由界面门控。 */
  function selectScope(next: UserManagementListScope) {
    if (next === scope.value) return
    if (next !== 'current' && !capabilities.isSystemAdmin) return
    clearSearchTimer()
    appliedQuery.value = searchQuery.value.trim()
    scope.value = next
    // 离开 all 后「无空间」目录消失：选中态回退 owner，不能停留在
    // no_space（否则会一直发 without_membership 请求而后端 400）。
    if (next !== 'all' && selectedRole.value === 'no_space') {
      selectedRole.value = 'owner'
    }
    page.value = 1
    void load()
  }

  /**
   * 搜索防抖后回到第一页再查。翻页不改搜索词，所以不会触发。
   */
  watch(searchQuery, () => {
    clearSearchTimer()
    if (!canView.value) return
    // 输入新词后非第一页的在途响应立即作废，避免防抖窗口内旧页响应
    // 被接受并提前写 acceptedListKey（F13）；第一页在途响应按请求时
    // 快照接受，与已应用搜索词一致（F12）。
    if (inflightPage !== null && inflightPage !== 1) {
      requestSeq++
      inflightPage = null
    }
    searchTimer = setTimeout(() => {
      searchTimer = null
      appliedQuery.value = searchQuery.value.trim()
      page.value = 1
      void load()
    }, SEARCH_DEBOUNCE_MS)
  })

  async function onPageChange() {
    clearSearchTimer()
    // 草稿词还没应用就点翻页：按搜索应用处理，回第 1 页并以新词查询（F14）。
    const draftQuery = searchQuery.value.trim()
    if (draftQuery !== appliedQuery.value) {
      appliedQuery.value = draftQuery
      page.value = 1
    }
    await load()
  }

  /**
   * 交接弹窗的候选人：本空间全部 active 普通管理员（admin），最多拉 20 页
   * 兜底。后端只允许 active admin 接任空间拥有者（AC-7），游客/其他角色
   * 即使列出来也必然 409，这里直接按同一口径过滤。
   */
  async function loadTransferCandidates(): Promise<UserRow[]> {
    const currentTenantId = tenantId.value
    if (currentTenantId == null) return []
    const collected: UserRow[] = []
    for (let pageNo = 1; pageNo <= 20; pageNo++) {
      const response = await listUsers(currentTenantId, { page: pageNo, page_size: 100 })
      if (!response.success || !response.data) break
      const items = (response.data.items ?? []).map(toUserRow)
      collected.push(...items)
      const total = response.data.total ?? 0
      if (items.length < 100 || collected.length >= total) break
    }
    return collected.filter((row) => row.status === 'active' && row.role === 'admin')
  }

  /** 重新拉能力与当前列表；操作成功后保持页码/搜索/目录不变。 */
  async function reload() {
    await Promise.all([loadSystemAdminCount(), load()])
  }

  async function init() {
    await capabilities.refresh()
    if (!canView.value) return
    await Promise.all([loadSystemAdminCount(), load()])
  }

  onMounted(() => {
    void init()
  })

  // 切换空间后能力与列表都可能变化，重新取一次。
  watch(tenantId, async (current, previous) => {
    if (current === previous) return
    await capabilities.refresh()
    if (!canView.value) {
      rows.value = []
      total.value = 0
      return
    }
    page.value = 1
    await Promise.all([loadSystemAdminCount(), load()])
  })

  onBeforeUnmount(() => {
    clearSearchTimer()
    // 让还没回来的请求失效，避免卸载后再写状态。
    requestSeq++
  })

  return {
    can,
    canView,
    tenantId,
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
    initialized,
    acceptedListKey,
    load,
    reload,
    loadTransferCandidates,
    selectRole,
    onPageChange,
  }
}
