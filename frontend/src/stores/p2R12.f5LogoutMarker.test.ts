/**
 * P2 fix_round 12 前端红阶段（R12-A，F5）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * F5（WorkspaceOnboarding.vue:207-209）：一次性「自动跳设置页」标记写在
 *   sessionStorage；引导页自己的登出会清，但主界面普通登出（UserMenu /
 *   menu.vue / App.vue 等都走 authStore.logout）不清，同标签页下一次登录
 *   会复用旧会话的标记、失去一次自动跳转机会。
 *   期望：普通登出（共享 logout 路径）清 sessionStorage 标记。
 *
 * 预期红（当前 HEAD=d613d26f5）：logout 后标记仍在；守卫例预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTO_REDIRECT_KEY = 'weknora_onboarding_auto_settings_redirected'

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function loadAuthStore(
  t: TestContext,
  local: ReturnType<typeof makeStorage>,
  session: ReturnType<typeof makeStorage>,
) {
  const f = fixture(t, local, session)
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
    vue,
    pinia,
    '@/api/auth': {
      userInfoFromApi: (u: unknown) => u,
      getCurrentUser: async () => ({ success: false }),
    },
    '@/stores/authPersistence': { persistLoginResponseToStore() {} },
    '@/i18n': { __esModule: true, default: { global: { t: (key: string) => key } } },
    '@/composables/useFont': { reloadFontFromStorage() {} },
    '@/composables/useTheme': { reloadThemeFromStorage() {} },
    '@/composables/preferenceStorage': { resetMigrationLatch() {} },
    '@/api/agent': { BUILTIN_QUICK_ANSWER_ID: 'builtin-quick-answer' },
    '@/api/tenant/invitations': {
      getMyPendingInvitationCount: async () => ({ success: true, data: { pending_count: 0 } }),
      acceptInvitationByToken: async () => ({ success: false }),
    },
    '@/stores/chatResources': { useChatResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/editorResources': { useEditorResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/organization': { useOrganizationStore: () => ({ clearState() {} }) },
    '@/stores/sequencedRefresh': {
      createSequencedRefresh: (fn: (isCurrent: () => boolean) => Promise<unknown>) => ({
        refresh: () => Promise.resolve(fn(() => true)),
        share: () => Promise.resolve(fn(() => true)),
        invalidate() {},
        hasInFlightRequest: () => false,
      }),
    },
    '@/stores/capabilities': {
      useCapabilitiesStore: () => ({ refresh() {}, reset() {} }),
    },
  })
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  t.after(() => pinia.disposePinia(root))
  const store: any = useAuthStore()
  t.after(() => store.$dispose())
  return { store }
}

// F5-1（预期红）：主界面普通登出（共享 authStore.logout）必须清一次性跳转标记。
test('F5-1 普通登出清理 sessionStorage 一次性跳转标记', t => {
  const local = makeStorage({ weknora_token: 'old-token' })
  const session = makeStorage({
    [AUTO_REDIRECT_KEY]: 'true',
    weknora_lite_last_path: '/platform/knowledge-bases',
  })
  const { store } = loadAuthStore(t, local, session)
  store.setToken('old-token')

  store.logout()

  assert.equal(session.getItem(AUTO_REDIRECT_KEY), null,
    '主界面普通登出后同标签页再次登录不得复用旧会话的一次性跳转标记')
})

// F5-2（守卫，预期绿）：登出仍清理本地会话与 lite 最后路径。
test('F5 守卫：登出仍清本地会话', t => {
  const local = makeStorage({ weknora_token: 'old-token', weknora_user: '{}' })
  const session = makeStorage({ weknora_lite_last_path: '/platform/knowledge-bases' })
  const { store } = loadAuthStore(t, local, session)
  store.setToken('old-token')

  store.logout()

  assert.equal(local.getItem('weknora_token'), null)
  assert.equal(local.getItem('weknora_user'), null)
  assert.equal(session.getItem('weknora_lite_last_path'), null)
})
