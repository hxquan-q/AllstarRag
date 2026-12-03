import type {
  AssistantMcpServiceDraft,
  AssistantModelDraft,
  AssistantPageDraft,
} from '@/stores/assistant'

/** The open_page tool's result: a checked link, optionally with a form to fill in. */
export interface AssistantPageLink {
  display_type: 'open_page'
  page:
    | 'knowledge_base' | 'wiki' | 'agent_editor' | 'settings_models' | 'mcp_services'
    | 'settings' | 'toolbox' | 'agents' | 'knowledge_bases' | 'organizations' | 'automations'
  label: string
  detail?: string
  note?: string
  knowledge_base_id?: string
  knowledge_id?: string
  wiki_slug?: string
  agent_id?: string
  automation_id?: string
  section?: string
  /** A tab inside a settings section, e.g. system-global's users. */
  panel?: string
  model_id?: string
  model_draft?: AssistantModelDraft
  mcp_service_id?: string
  mcp_service_draft?: AssistantMcpServiceDraft
  /** The assistant opened the page itself; return_path is where the user was. */
  navigated?: boolean
  return_path?: string
}

/** Where a navigated link's back button goes: an in-app path only. */
export function pageLinkReturnPath(
  link: AssistantPageLink,
  options: PageLinkLocationOptions = {},
): string {
  const path = link.navigated ? link.return_path || '' : ''
  if (!(path.startsWith('/') && !path.startsWith('//') && !path.includes('\\'))) return ''
  // C11：单租户下组织页与空间设置分区会被路由守卫弹回，不能当作有效
  // 返回路径，否则「返回」按钮会跳到死链。
  if (options.singleTenant === true && isHiddenSingleTenantPath(path)) return ''
  return path
}

/** 单租户守卫会拦截的路径（只用于过滤链接，不做权限判定）。 */
function isHiddenSingleTenantPath(path: string): boolean {
  const [rawPath, rawQuery = ''] = path.split('?')
  const normalized = rawPath.trim().toLowerCase().replace(/\/{2,}/g, '/').replace(/\/+$/, '') || '/'
  if (
    normalized === '/platform/organizations' ||
    normalized === '/platform/tenant' ||
    normalized === '/join'
  ) return true
  if (normalized !== '/platform/settings') return false
  const section = (new URLSearchParams(rawQuery).get('section') || '').trim().toLowerCase()
  return section === 'tenant' || section === 'members'
}

export interface PageLinkLocation {
  path: string
  query: Record<string, string>
}

/** 调用方传入的上下文：用于在当前部署中不产出不存在的链接。 */
export interface PageLinkLocationOptions {
  /** 单租户模式：组织页已停用，不产出死链。 */
  singleTenant?: boolean
}

export function isAssistantPageLink(value: unknown): value is AssistantPageLink {
  const link = value as AssistantPageLink | null
  return !!link && link.display_type === 'open_page' && typeof link.page === 'string' && typeof link.label === 'string'
}

/** Where the link goes, using the deep links the pages already read. */
export function pageLinkLocation(
  link: AssistantPageLink,
  options: PageLinkLocationOptions = {},
): PageLinkLocation | null {
  switch (link.page) {
    case 'knowledge_base':
      if (!link.knowledge_base_id) return null
      return {
        path: `/platform/knowledge-bases/${encodeURIComponent(link.knowledge_base_id)}`,
        query: link.knowledge_id ? { knowledge_id: link.knowledge_id } : {},
      }
    case 'wiki':
      if (!link.knowledge_base_id) return null
      return {
        path: `/platform/knowledge-bases/${encodeURIComponent(link.knowledge_base_id)}`,
        query: { tab: 'wiki', ...(link.wiki_slug ? { slug: link.wiki_slug } : {}) },
      }
    case 'agent_editor':
      if (!link.agent_id) return null
      // D5：单租户下智能体分享分区已隐藏，点击只会落到基础设置，不产出误导链接。
      if (options.singleTenant === true && (link.section || '').trim().toLowerCase() === 'share') return null
      return {
        path: '/platform/agents',
        query: { edit: link.agent_id, ...(link.section ? { section: link.section } : {}) },
      }
    case 'settings_models':
      return {
        path: '/platform/settings',
        query: { section: 'models', ...(link.model_id ? { model_id: link.model_id } : {}) },
      }
    case 'mcp_services':
      return {
        path: '/platform/toolbox/mcp',
        query: link.mcp_service_id ? { service_id: link.mcp_service_id } : {},
      }
    case 'settings':
      // 单租户下空间信息/成员设置已隐藏，不产出会被守卫弹回的死链（C11）。
      if (options.singleTenant === true) {
        const section = (link.section || '').trim().toLowerCase()
        if (section === 'tenant' || section === 'members') return null
      }
      return {
        path: '/platform/settings',
        query: {
          ...(link.section ? { section: link.section } : {}),
          ...(link.panel ? { panel: link.panel } : {}),
        },
      }
    case 'toolbox':
      return {
        path: link.section ? `/platform/toolbox/${encodeURIComponent(link.section)}` : '/platform/toolbox',
        query: {},
      }
    case 'agents':
      return { path: '/platform/agents', query: {} }
    case 'knowledge_bases':
      return { path: '/platform/knowledge-bases', query: {} }
    case 'organizations':
      // 单租户下组织页已停用，不产出会被路由守卫弹回首页的死链（AC-2）。
      if (options.singleTenant === true) return null
      return { path: '/platform/organizations', query: {} }
    case 'automations':
      return {
        path: link.automation_id
          ? `/platform/automations/${encodeURIComponent(link.automation_id)}`
          : '/platform/automations',
        query: {},
      }
    default:
      return null
  }
}

/** The form the link's page should open filled in, if any. */
export function pageLinkDraft(link: AssistantPageLink): AssistantPageDraft | null {
  if (link.page === 'settings_models' && link.model_draft && !link.model_id) {
    return { kind: 'model', draft: { ...link.model_draft } }
  }
  if (link.page === 'mcp_services' && link.mcp_service_draft && !link.mcp_service_id) {
    return { kind: 'mcp_service', draft: { ...link.mcp_service_draft } }
  }
  return null
}

/** The endpoint a draft would connect to, shown so the user can check it before typing a key. */
export function pageLinkEndpoint(link: AssistantPageLink): string {
  return link.model_draft?.base_url || link.mcp_service_draft?.url || ''
}
