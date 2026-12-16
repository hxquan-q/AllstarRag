<template>
  <section class="pg-grant">
    <header class="pg-grant__header">
      <h3>{{ t('userManagement.permissionGroups.grants.title') }}</h3>
      <p class="pg-grant__muted">{{ t('userManagement.permissionGroups.grants.description') }}</p>
    </header>

    <div class="pg-grant__search">
      <t-input
        v-model="keyword"
        :placeholder="t('userManagement.permissionGroups.grants.searchPlaceholder')"
        clearable
        @enter="searchUsers"
      >
        <template #prefix-icon><t-icon name="search" size="16px" /></template>
      </t-input>
      <t-button :loading="searching" @click="searchUsers">
        {{ t('userManagement.permissionGroups.grants.search') }}
      </t-button>
    </div>

    <t-alert v-if="searchError" theme="error" :message="searchError" />
    <p v-else-if="showNoMatch" class="pg-grant__empty">
      {{ t('userManagement.permissionGroups.grants.noMatch') }}
    </p>
    <div v-if="userResults.length > 0" class="pg-grant__results">
      <button
        v-for="user in userResults"
        :key="user.user_id"
        type="button"
        class="pg-grant__user"
        :class="{ 'is-active': selectedUser?.id === user.user_id }"
        @click="selectUser(user)"
      >
        <span>{{ user.username || user.email || user.user_id }}</span>
        <span class="pg-grant__email">{{ user.email }}</span>
      </button>
    </div>

    <template v-if="selectedUser">
      <div class="pg-grant__picked">
        <span>
          {{ t('userManagement.permissionGroups.grants.selectedUser') }}：
          {{ selectedUser.label }}
        </span>
        <t-button variant="text" size="small" @click="clearSelectedUser">
          {{ t('userManagement.permissionGroups.grants.clearUser') }}
        </t-button>
      </div>

      <t-alert v-if="loadError" theme="error" :message="loadError">
        <template #operation>
          <t-button size="small" @click="loadGrants">{{ t('userManagement.permissionGroups.retry') }}</t-button>
        </template>
      </t-alert>
      <div v-else-if="loading" class="pg-grant__state">
        <t-loading size="small" />
        <span>{{ t('userManagement.permissionGroups.loading') }}</span>
      </div>
      <template v-else>
        <div class="pg-grant__bindings">
          <div>
            <h4>{{ t('userManagement.permissionGroups.grants.agentsTitle') }}</h4>
            <ResourceMultiSelect
              v-model="agentIds"
              :options="agentOptions"
              :search-placeholder="t('userManagement.permissionGroups.bindings.searchPlaceholder')"
              :empty-text="t('userManagement.permissionGroups.bindings.empty')"
            />
          </div>
          <div>
            <h4>{{ t('userManagement.permissionGroups.grants.knowledgeBasesTitle') }}</h4>
            <ResourceMultiSelect
              v-model="knowledgeBaseIds"
              :options="knowledgeBaseOptions"
              :search-placeholder="t('userManagement.permissionGroups.bindings.searchPlaceholder')"
              :empty-text="t('userManagement.permissionGroups.bindings.empty')"
            />
          </div>
        </div>

        <p class="pg-grant__summary">
          {{ t('userManagement.permissionGroups.grants.summary', {
            agents: agentIds.length,
            knowledgeBases: knowledgeBaseIds.length,
          }) }}
        </p>
        <p v-if="agentIds.length === 0 && knowledgeBaseIds.length === 0" class="pg-grant__empty">
          {{ t('userManagement.permissionGroups.grants.empty') }}
        </p>

        <div class="pg-grant__footer">
          <t-button theme="primary" :loading="saving" @click="saveGrants">
            {{ t('userManagement.permissionGroups.grants.save') }}
          </t-button>
        </div>
      </template>
    </template>
    <p v-else class="pg-grant__empty">
      {{ t('userManagement.permissionGroups.grants.selectUserHint') }}
    </p>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { getUserGrants, replaceUserGrants, type PermissionGrantRef } from '@/api/system/permissionGroups'
import { listUsers, type UserManagementItem } from '@/api/user-management'
import ResourceMultiSelect, { type ResourceOption } from './ResourceMultiSelect.vue'
import { resolvePermissionGroupError } from './permissionGroupErrors'

interface SelectedUser {
  id: string
  label: string
}

const props = defineProps<{
  tenantId: number | null
  agentOptions: ResourceOption[]
  knowledgeBaseOptions: ResourceOption[]
}>()

const { t } = useI18n()

const keyword = ref('')
const userResults = ref<UserManagementItem[]>([])
const searching = ref(false)
const searchError = ref('')
// 最近一次成功搜索使用的关键词（发起搜索时取输入去空白）。只有它与当前
// 输入一致时，上一轮「无匹配」结果才仍对当前输入有效（F2）。
const lastSearchKeyword = ref<string | null>(null)
const selectedUser = ref<SelectedUser | null>(null)
const agentIds = ref<string[]>([])
const knowledgeBaseIds = ref<string[]>([])
const loading = ref(false)
const loadError = ref('')
const saving = ref(false)

// 一次成功搜索返回 0 条时的无匹配提示：初始未搜索、网络错误、以及用户
// 改了输入但尚未重新搜索时都不显示（C-B3 / F2）。
const showNoMatch = computed(() =>
  !searchError.value
  && userResults.value.length === 0
  && keyword.value.trim() !== ''
  && lastSearchKeyword.value === keyword.value.trim())

// 每次载入个人例外递增序号；迟到的旧响应按序号与当前选中用户双重校验后丢弃。
let grantRequestSeq = 0

async function searchUsers() {
  if (props.tenantId == null || searching.value) return
  // 取发起搜索时的输入：搜索期间用户继续改词，结果仍对应这次的关键词。
  const query = keyword.value.trim()
  searching.value = true
  searchError.value = ''
  try {
    const response = await listUsers(props.tenantId, {
      page: 1,
      page_size: 20,
      q: query || undefined,
    })
    userResults.value = response.data?.items ?? []
    // 仅成功返回后记录关键词，输入变化据此判断上一轮结果是否仍适用（F2）。
    lastSearchKeyword.value = query
  } catch (error) {
    userResults.value = []
    searchError.value = resolvePermissionGroupError(error)
  } finally {
    searching.value = false
  }
}

async function selectUser(user: UserManagementItem) {
  selectedUser.value = {
    id: user.user_id,
    label: user.username || user.email || user.user_id,
  }
  userResults.value = []
  keyword.value = ''
  // 清空结果时一并复位关键词，避免再次输入同名词、尚未搜索时瞬闪「无匹配」。
  lastSearchKeyword.value = null
  await loadGrants()
}

function clearSelectedUser() {
  selectedUser.value = null
  userResults.value = []
  agentIds.value = []
  knowledgeBaseIds.value = []
  loadError.value = ''
  loading.value = false
  lastSearchKeyword.value = null
  grantRequestSeq += 1
}

async function loadGrants() {
  const user = selectedUser.value
  if (!user || props.tenantId == null) return
  const requestSeq = ++grantRequestSeq
  // 只接受「最新一次请求」且「当前选中用户仍是发起者」的响应。
  const isCurrent = () =>
    requestSeq === grantRequestSeq && selectedUser.value?.id === user.id
  loading.value = true
  loadError.value = ''
  try {
    const response = await getUserGrants(props.tenantId, user.id)
    if (!isCurrent()) return
    agentIds.value = response.grants
      .filter((grant) => grant.resource_type === 'agent')
      .map((grant) => grant.resource_id)
    knowledgeBaseIds.value = response.grants
      .filter((grant) => grant.resource_type === 'kb')
      .map((grant) => grant.resource_id)
  } catch (error) {
    if (!isCurrent()) return
    agentIds.value = []
    knowledgeBaseIds.value = []
    loadError.value = resolvePermissionGroupError(error)
  } finally {
    if (isCurrent()) loading.value = false
  }
}

async function saveGrants() {
  const user = selectedUser.value
  if (!user || saving.value) return
  // 保存开始时记住用户：PUT 期间可能切到别人，回读只能作用于原用户（C-L3）。
  const saveUserId = user.id
  saving.value = true
  try {
    const grants: PermissionGrantRef[] = [
      ...agentIds.value.map((id) => ({ resource_type: 'agent' as const, resource_id: id })),
      ...knowledgeBaseIds.value.map((id) => ({ resource_type: 'kb' as const, resource_id: id })),
    ]
    await replaceUserGrants(props.tenantId, user.id, grants)
    MessagePlugin.success(t('userManagement.permissionGroups.grants.saveSuccess'))
    // 保存后等待回读服务端结果完成；当前选中已切换时不得回读，否则会
    // 冲掉新用户尚未保存的勾选。
    if (selectedUser.value?.id === saveUserId) {
      await loadGrants()
    }
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
  } finally {
    saving.value = false
  }
}
</script>

<style scoped lang="less">
.pg-grant {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 16px;
  border: 1px solid var(--td-component-stroke);
  border-radius: 8px;
  background: var(--td-bg-color-container);
}

.pg-grant__header {
  display: flex;
  flex-direction: column;
  gap: 4px;

  h3 {
    margin: 0;
    font-size: var(--app-text-lg);
  }
}

.pg-grant__muted,
.pg-grant__summary,
.pg-grant__empty {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-grant__search {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;

  :deep(.t-input__wrap) {
    flex: 1;
    min-width: 240px;
  }
}

.pg-grant__results {
  display: flex;
  flex-direction: column;
  max-height: 200px;
  overflow-y: auto;
  border: 1px solid var(--td-component-stroke);
  border-radius: 6px;
}

.pg-grant__user {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  width: 100%;
  padding: 8px 10px;
  border: 0;
  border-bottom: 1px solid var(--td-component-stroke);
  background: transparent;
  font: inherit;
  text-align: left;
  cursor: pointer;

  &:last-child {
    border-bottom: 0;
  }

  &:hover,
  &.is-active {
    background: var(--td-brand-color-light);
  }
}

.pg-grant__email {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-grant__picked {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: var(--app-text-sm);
}

.pg-grant__state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 24px 0;
  color: var(--td-text-color-secondary);
}

.pg-grant__bindings {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
  gap: 16px;

  h4 {
    margin: 0 0 8px;
    font-size: var(--app-text-base);
  }
}

.pg-grant__footer {
  display: flex;
  justify-content: flex-end;
}
</style>
