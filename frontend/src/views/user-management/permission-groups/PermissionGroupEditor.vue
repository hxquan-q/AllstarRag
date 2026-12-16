<template>
  <section class="pg-editor">
    <header class="pg-editor__header">
      <div class="pg-editor__title">
        <h3>{{ group.name }}</h3>
        <t-tag size="small" variant="light" :theme="group.is_all_members ? 'primary' : 'default'">
          {{ group.is_all_members
            ? t('userManagement.permissionGroups.types.allMembers')
            : t('userManagement.permissionGroups.types.department') }}
        </t-tag>
      </div>
      <span v-if="!group.is_all_members" class="pg-editor__muted">
        {{ t('userManagement.permissionGroups.columns.departmentKey') }}：{{ group.department_key || '—' }}
      </span>
    </header>

    <t-alert
      v-if="group.is_all_members"
      theme="info"
      :message="t('userManagement.permissionGroups.warnings.allMembersMembers')"
    />
    <template v-else>
      <t-alert theme="warning" :message="t('userManagement.permissionGroups.warnings.departmentMembers')" />
      <div class="pg-editor__members">
        <span>
          {{ t('userManagement.permissionGroups.members.title') }}：
          {{ t('userManagement.permissionGroups.members.count', { count: group.member_count }) }}
        </span>
        <t-button size="small" variant="outline" @click="memberDialogVisible = true">
          {{ t('userManagement.permissionGroups.members.manage') }}
        </t-button>
      </div>
    </template>

    <div class="pg-editor__bindings">
      <div class="pg-editor__binding">
        <h4>{{ t('userManagement.permissionGroups.bindings.agentsTitle') }}</h4>
        <ResourceMultiSelect
          v-model="localAgentIds"
          :options="agentOptions"
          :search-placeholder="t('userManagement.permissionGroups.bindings.searchPlaceholder')"
          :empty-text="t('userManagement.permissionGroups.bindings.empty')"
        />
      </div>
      <div class="pg-editor__binding">
        <h4>{{ t('userManagement.permissionGroups.bindings.knowledgeBasesTitle') }}</h4>
        <ResourceMultiSelect
          v-model="localKnowledgeBaseIds"
          :options="knowledgeBaseOptions"
          :search-placeholder="t('userManagement.permissionGroups.bindings.searchPlaceholder')"
          :empty-text="t('userManagement.permissionGroups.bindings.empty')"
        />
      </div>
    </div>

    <div class="pg-editor__footer">
      <t-button theme="primary" :loading="saving" @click="saveBindings">
        {{ t('userManagement.permissionGroups.bindings.save') }}
      </t-button>
    </div>

    <MemberSelectDialog
      :visible="memberDialogVisible"
      :tenant-id="tenantId"
      :member-ids="memberIdsForDialog"
      :submitting="memberSaving"
      @close="memberDialogVisible = false"
      @confirm="saveMembers"
    />
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import {
  replacePermissionGroupAgents,
  replacePermissionGroupKnowledgeBases,
  replacePermissionGroupMembers,
  type PermissionGroupDetail,
} from '@/api/system/permissionGroups'
import { resolvePermissionGroupError } from './permissionGroupErrors'
import ResourceMultiSelect, { type ResourceOption } from './ResourceMultiSelect.vue'
import MemberSelectDialog from './MemberSelectDialog.vue'

const props = defineProps<{
  group: PermissionGroupDetail
  tenantId: number | null
  agentOptions: ResourceOption[]
  knowledgeBaseOptions: ResourceOption[]
}>()

const emit = defineEmits<{ saved: [] }>()

const { t } = useI18n()

const localAgentIds = ref<string[]>([])
const localKnowledgeBaseIds = ref<string[]>([])
// 用户是否改动过 agent / KB 绑定。保存只提交改动过的类别（C-L2）；程序化
// 同步父层数据时用 apply* 把标记复位。
const agentDirty = ref(false)
const kbDirty = ref(false)
const memberDialogVisible = ref(false)
const saving = ref(false)
const memberSaving = ref(false)
// 最近一次保存成功的成员：列表重拉前重开弹窗时优先用它（L3）。
const lastSavedMemberIds = ref<string[] | null>(null)

const memberIdsForDialog = computed(
  () => lastSavedMemberIds.value ?? props.group.member_ids,
)

// 同步写入本地数组时 watch 仍会触发：赋完值立即把对应类别复位为「未改动」。
function applyAgentIds(ids: string[]) {
  localAgentIds.value = [...ids]
  agentDirty.value = false
}

function applyKnowledgeBaseIds(ids: string[]) {
  localKnowledgeBaseIds.value = [...ids]
  kbDirty.value = false
}

// 同步 watch：直接给本地数组赋新数组（含测试/子组件 update:model-value）
// 都算用户改动。flush=sync 让标记先于任何 await / 重渲染落定。
watch(localAgentIds, () => { agentDirty.value = true }, { flush: 'sync' })
watch(localKnowledgeBaseIds, () => { kbDirty.value = true }, { flush: 'sync' })

// 只在组 id 变化时整体重置勾选：父层同 id 重拉列表不得清掉未保存的选择
// （L4），而且换组后旧草稿不再属于当前组。
watch(
  () => props.group.id,
  () => {
    applyAgentIds(props.group.agent_ids)
    applyKnowledgeBaseIds(props.group.knowledge_base_ids)
    lastSavedMemberIds.value = null
  },
  { immediate: true },
)

// 同 id 外部刷新：未改动的类别跟随最新服务端值；有本地改动的类别保留
// 草稿，避免覆盖用户尚未保存的选择（C-L2）。
watch(
  () => props.group.agent_ids,
  (ids) => {
    if (!agentDirty.value) applyAgentIds(ids)
  },
)
watch(
  () => props.group.knowledge_base_ids,
  (ids) => {
    if (!kbDirty.value) applyKnowledgeBaseIds(ids)
  },
)

// 列表重拉回来（member_ids 变化）后丢弃旧快照，改用最新成员；
// 重拉完成前重开弹窗仍用刚保存的快照（L3）。
watch(
  () => props.group.member_ids,
  () => {
    lastSavedMemberIds.value = null
  },
)

// 逐元素比较两个 id 数组：只有内容与顺序都仍等于保存快照，才说明保存期间
// 用户没有再次改动该类别。
function sameIds(current: string[], snapshot: string[]) {
  return current.length === snapshot.length
    && current.every((id, index) => id === snapshot[index])
}

async function saveBindings() {
  if (saving.value) return
  // 没有任何用户改动时直接返回，不对 agent / KB 发任何 PUT（C-L2）。
  if (!agentDirty.value && !kbDirty.value) return
  // 首个 await 前快照：保存中切组时，两次 PUT 都必须落在开始时选中的组与
  // 勾选上，不能把 A 的 KB 改动丢掉、把 B 的未保存勾选写库（M1）。
  const groupId = props.group.id
  const agentIds = [...localAgentIds.value]
  const knowledgeBaseIds = [...localKnowledgeBaseIds.value]
  // 只提交用户改动过的类别（C-L2）。
  const putAgents = agentDirty.value
  const putKnowledgeBases = kbDirty.value
  saving.value = true
  try {
    if (putAgents) {
      await replacePermissionGroupAgents(props.tenantId, groupId, agentIds)
      // 只有当前仍是发起保存的组、且本地勾选仍等于保存快照时才清脏标记。
      // 保存在途用户又改了同一类别时保留 dirty，避免同 id 重拉的服务端快照
      // 覆盖保存期间新增的勾选（F1）；已切到别的组时清掉会把新组的未保存
      // 草稿误当成已保存（N1）。
      if (props.group.id === groupId && sameIds(localAgentIds.value, agentIds)) {
        agentDirty.value = false
      }
    }
    if (putKnowledgeBases) {
      await replacePermissionGroupKnowledgeBases(
        props.tenantId,
        groupId,
        knowledgeBaseIds,
      )
      if (
        props.group.id === groupId
        && sameIds(localKnowledgeBaseIds.value, knowledgeBaseIds)
      ) {
        kbDirty.value = false
      }
    }
    MessagePlugin.success(t('userManagement.permissionGroups.bindings.saveSuccess'))
    emit('saved')
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
    // 第一个请求可能已生效；本地勾选保留，方便用户核对后重试。
    // emit('saved') 只刷新列表数据，同组重拉不会覆盖未保存的勾选（L4）。
    emit('saved')
  } finally {
    saving.value = false
  }
}

async function saveMembers(memberIds: string[]) {
  // 异步保存期间不允许重复提交；弹窗保持打开，由这里决定成功关闭/失败保留（A6）。
  if (memberSaving.value) return
  memberSaving.value = true
  try {
    const groupId = props.group.id
    await replacePermissionGroupMembers(props.tenantId, groupId, memberIds)
    // 列表重拉前重开弹窗也要显示刚保存的成员（L3）。
    lastSavedMemberIds.value = [...memberIds]
    MessagePlugin.success(t('userManagement.permissionGroups.toasts.membersSaved'))
    memberDialogVisible.value = false
    emit('saved')
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
  } finally {
    memberSaving.value = false
  }
}
</script>

<style scoped lang="less">
.pg-editor {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 16px;
  border: 1px solid var(--td-component-stroke);
  border-radius: 8px;
  background: var(--td-bg-color-container);
}

.pg-editor__header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.pg-editor__title {
  display: flex;
  align-items: center;
  gap: 8px;

  h3 {
    margin: 0;
    font-size: var(--app-text-lg);
  }
}

.pg-editor__muted {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-editor__members {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: var(--app-text-sm);
}

.pg-editor__bindings {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
  gap: 16px;
}

.pg-editor__binding {
  min-width: 0;

  h4 {
    margin: 0 0 8px;
    font-size: var(--app-text-base);
  }
}

.pg-editor__footer {
  display: flex;
  justify-content: flex-end;
}
</style>
