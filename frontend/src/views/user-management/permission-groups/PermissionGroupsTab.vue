<template>
  <div class="pg-tab">
    <div class="pg-tab__toolbar">
      <div class="pg-tab__intro">
        <h3>{{ t('userManagement.permissionGroups.title') }}</h3>
        <p class="pg-tab__muted">{{ t('userManagement.permissionGroups.description') }}</p>
      </div>
      <t-button theme="primary" @click="openCreate">
        {{ t('userManagement.permissionGroups.actions.create') }}
      </t-button>
    </div>

    <t-alert
      v-if="hasAllMembersGroup"
      theme="info"
      :message="t('userManagement.permissionGroups.allMembersExistsHint')"
    />

    <t-alert v-if="loadError" theme="error" :message="loadError">
      <template #operation>
        <t-button size="small" @click="load">{{ t('userManagement.permissionGroups.retry') }}</t-button>
      </template>
    </t-alert>
    <t-alert v-if="resourcesError" theme="warning" :message="t('userManagement.permissionGroups.resourcesFailed')">
      <template #operation>
        <t-button size="small" @click="loadResources">{{ t('userManagement.permissionGroups.retry') }}</t-button>
      </template>
    </t-alert>

    <div v-if="loading && groups.length === 0" class="pg-tab__state">
      <t-loading size="small" />
      <span>{{ t('userManagement.permissionGroups.loading') }}</span>
    </div>
    <t-empty v-else-if="groups.length === 0 && !loadError" :description="t('userManagement.permissionGroups.empty')" />
    <template v-else-if="groups.length > 0">
      <t-input
        v-model="query"
        class="pg-tab__search"
        clearable
        :placeholder="t('userManagement.permissionGroups.searchPlaceholder')"
      />
      <PermissionGroupList
        v-if="filteredGroups.length > 0"
        :groups="filteredGroups"
        :selected-id="selectedId"
        @select="selectGroup"
        @rename="openRename"
        @delete="removeGroup"
      />
      <t-empty
        v-else
        :description="t('userManagement.permissionGroups.searchEmpty')"
      />
    </template>

    <t-divider>{{ t('userManagement.permissionGroups.grants.title') }}</t-divider>
    <UserGrantEditor
      :tenant-id="tenantId"
      :agentOptions="agentOptions"
      :knowledgeBaseOptions="knowledgeBaseOptions"
    />

    <!-- 编辑绑定弹窗常驻挂载、仅切 visible，让 TDesign 自带的打开/关闭缩放过渡生效；
         关闭期间不显示也不占位（AC-6），重拉失败保留弹窗与草稿（L5）。 -->
    <PermissionGroupEditor
      :visible="editorVisible"
      :group="editorGroup"
      :tenant-id="tenantId"
      :agentOptions="agentOptions"
      :knowledgeBaseOptions="knowledgeBaseOptions"
      :refresh-error="loadError"
      @saved="onEditorSaved"
      @retry="load"
      @close="closeEditor"
    />

    <PermissionGroupFormDialog
      :visible="formVisible"
      :mode="formMode"
      :tenant-id="tenantId"
      :group="formTarget"
      :all-members-exists="hasAllMembersGroup"
      @close="closeForm"
      @completed="load"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import {
  deletePermissionGroup,
  listPermissionGroups,
  type PermissionGroupDetail,
} from '@/api/system/permissionGroups'
import { listAgents } from '@/api/agent'
import { listKnowledgeBases } from '@/api/knowledge-base'
import PermissionGroupList from './PermissionGroupList.vue'
import PermissionGroupEditor from './PermissionGroupEditor.vue'
import PermissionGroupFormDialog from './PermissionGroupFormDialog.vue'
import UserGrantEditor from './UserGrantEditor.vue'
import { resolvePermissionGroupError } from './permissionGroupErrors'
import type { ResourceOption } from './ResourceMultiSelect.vue'

const props = defineProps<{ tenantId: number | null }>()

const { t } = useI18n()

const groups = ref<PermissionGroupDetail[]>([])
const query = ref('')
const loading = ref(false)
const loadError = ref('')
const selectedId = ref<string | null>(null)
const editorVisible = ref(false)
const agentOptions = ref<ResourceOption[]>([])
const knowledgeBaseOptions = ref<ResourceOption[]>([])
const resourcesError = ref(false)

const formVisible = ref(false)
const formMode = ref<'create' | 'rename'>('create')
const formTarget = ref<PermissionGroupDetail | null>(null)

const hasAllMembersGroup = computed(() => groups.value.some((group) => group.is_all_members))
const selectedGroup = computed(
  () => groups.value.find((group) => group.id === selectedId.value) ?? null,
)
// 弹窗常驻挂载需要始终有可渲染的 group：关闭动画期间沿用最后一次打开的组；
// 打开时优先用最新列表里的组，保证列表刷新能回填到弹窗内容。
const lastEditorGroup = ref<PermissionGroupDetail>({
  id: '',
  name: '',
  department_key: '',
  is_all_members: false,
  member_count: 0,
  member_ids: [],
  agent_ids: [],
  knowledge_base_ids: [],
})
const editorGroup = computed(() => selectedGroup.value ?? lastEditorGroup.value)

// 客户端按组名/部门键过滤列表；关键字去空格且不区分大小写，不触发请求。
const filteredGroups = computed(() => {
  const keyword = query.value.trim().toLowerCase()
  if (!keyword) return groups.value
  return groups.value.filter((group) => {
    const name = (group.name ?? '').toLowerCase()
    const departmentKey = (group.department_key ?? '').toLowerCase()
    return name.includes(keyword) || departmentKey.includes(keyword)
  })
})

// 递增请求序号：列表连续刷新时，迟到的旧响应不得覆盖新列表（A5）。
let loadSeq = 0

async function load() {
  const seq = ++loadSeq
  loading.value = true
  loadError.value = ''
  try {
    const list = await listPermissionGroups(props.tenantId)
    if (seq !== loadSeq) return
    groups.value = list
    if (selectedId.value && !groups.value.some((group) => group.id === selectedId.value)) {
      selectedId.value = null
      editorVisible.value = false
    }
  } catch (error) {
    if (seq !== loadSeq) return
    // 重拉失败保留已有列表：清空会让编辑器卸载、未保存勾选丢失（L5）。
    loadError.value = resolvePermissionGroupError(error)
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

async function loadResources() {
  resourcesError.value = false
  try {
    const [agents, knowledgeBases] = await Promise.all([listAgents(), listKnowledgeBases()])
    agentOptions.value = (agents?.data ?? []).map((agent) => ({
      id: agent.id,
      label: agent.name || agent.id,
      // 内置 agent 恒可用，界面提示不能在此收权（C-B2）；非内置项不写该键，
      // 保持既有选项形状。
      ...(agent.is_builtin === true || agent.id.startsWith('builtin-')
        ? { builtin: true }
        : {}),
    }))
    const kbData = (knowledgeBases as { data?: Array<{ id: string; name: string }> }).data
    knowledgeBaseOptions.value = Array.isArray(kbData)
      ? kbData.map((kb) => ({ id: kb.id, label: kb.name || kb.id }))
      : []
  } catch {
    agentOptions.value = []
    knowledgeBaseOptions.value = []
    resourcesError.value = true
  }
}

function selectGroup(group: PermissionGroupDetail) {
  lastEditorGroup.value = group
  selectedId.value = group.id
  editorVisible.value = true
}

function closeEditor() {
  editorVisible.value = false
  selectedId.value = null
}

interface EditorSavedPayload {
  ok: boolean
  close: boolean
  remainingDirty?: boolean
  group_id?: string
  agent_ids?: string[]
  knowledge_base_ids?: string[]
  member_ids?: string[]
  member_count?: number
}

// 按 payload.group_id 把本次实际提交的类别快照合并进列表缓存：只合并
// payload 带了的类别，未提交类别与保存期间的新草稿都不写缓存（R2-M1）；
// 发起保存的组已不在列表里时 no-op。
function mergeSavedGroup(payload: EditorSavedPayload) {
  const group = groups.value.find((item) => item.id === payload.group_id)
  if (!group) return
  if (payload.agent_ids !== undefined) group.agent_ids = [...payload.agent_ids]
  if (payload.knowledge_base_ids !== undefined) {
    group.knowledge_base_ids = [...payload.knowledge_base_ids]
  }
  if (payload.member_ids !== undefined) group.member_ids = [...payload.member_ids]
  if (typeof payload.member_count === 'number') {
    group.member_count = payload.member_count
  }
}

// 编辑器保存（绑定或成员）：先合并已保存快照并刷新列表；仅绑定保存成功
// 且允许关闭时才关闭弹窗。保存期间又有新勾选、已切组或成员弹窗仍打开时
// 编辑器会传 close=false：刷新失败时弹窗内显示错误与重试，保持弹窗与草稿
// （UI-37C1/F7）；失败或成员保存（ok=false）同样保持弹窗（L4/L5）。
async function onEditorSaved(payload: EditorSavedPayload) {
  mergeSavedGroup(payload)
  if (payload.ok && payload.close) closeEditor()
  await load()
}

function openCreate() {
  formMode.value = 'create'
  formTarget.value = null
  formVisible.value = true
}

function openRename(group: PermissionGroupDetail) {
  // 全员组只能编辑 agent/KB 绑定（D54 / A1），本界面不提供改名。
  // 后端 RenameGroup 目前未做类型限制，接口级改名能力登记 P5。
  if (group.is_all_members) return
  formMode.value = 'rename'
  formTarget.value = group
  formVisible.value = true
}

function closeForm() {
  formVisible.value = false
  formTarget.value = null
}

async function removeGroup(group: PermissionGroupDetail) {
  try {
    await deletePermissionGroup(props.tenantId, group.id)
    MessagePlugin.success(t('userManagement.permissionGroups.toasts.deleted'))
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
  } finally {
    await load()
  }
}

watch(
  () => props.tenantId,
  () => {
    selectedId.value = null
    editorVisible.value = false
    lastEditorGroup.value = {
      id: '',
      name: '',
      department_key: '',
      is_all_members: false,
      member_count: 0,
      member_ids: [],
      agent_ids: [],
      knowledge_base_ids: [],
    }
    void load()
    void loadResources()
  },
  { immediate: true },
)
</script>

<style scoped lang="less">
.pg-tab {
  display: flex;
  flex-direction: column;
  flex: 0 0 auto;
  gap: 12px;
  padding-bottom: 12px;
  min-width: 0;
}

.pg-tab__toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.pg-tab__intro {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;

  h3 {
    margin: 0;
    font-size: var(--app-text-lg);
  }
}

.pg-tab__muted {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-tab__search {
  max-width: 320px;
}

.pg-tab__state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 32px 0;
  color: var(--td-text-color-secondary);
}
</style>
