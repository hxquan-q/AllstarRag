<template>
  <t-dialog
    :visible="visible"
    width="720px"
    placement="center"
    dialog-class-name="pg-editor-dialog"
    lazy
    destroy-on-close
    :header="t('userManagement.permissionGroups.bindings.dialogTitle')"
    :confirm-btn="{ content: t('userManagement.permissionGroups.bindings.save'), loading: saving }"
    :cancel-btn="{ content: t('userManagement.permissionGroups.bindings.dialogCancel'), disabled: saving }"
    :close-btn="!saving"
    :close-on-overlay-click="!saving"
    :close-on-esc-keydown="!saving"
    @update:visible="onVisibleUpdate"
    @confirm="saveBindings"
  >
    <div class="pg-editor">
      <t-alert v-if="refreshError" theme="error" :message="refreshError">
        <template #operation>
          <t-button size="small" @click="retryLoad">
            {{ t('userManagement.permissionGroups.retry') }}
          </t-button>
        </template>
      </t-alert>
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
          <t-button size="small" variant="outline" :disabled="saving" @click="memberDialogVisible = true">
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
    </div>

    <MemberSelectDialog
      :visible="memberDialogVisible"
      :tenant-id="tenantId"
      :member-ids="memberIdsForDialog"
      :submitting="memberSaving"
      @close="memberDialogVisible = false"
      @confirm="saveMembers"
    />
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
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
  visible: boolean
  group: PermissionGroupDetail
  tenantId: number | null
  agentOptions: ResourceOption[]
  knowledgeBaseOptions: ResourceOption[]
  // 父层列表刷新失败时的错误文案，在弹窗内展示以便直接重试（不丢草稿）。
  refreshError?: string
}>()

const emit = defineEmits<{
  // ok=true 表示绑定保存成功；ok=false 表示只刷新列表、保持弹窗打开
  // （绑定保存失败或成员保存成功）。close 才是父层关闭弹窗的依据：
  // 保存成功但保存期间又有新勾选（remainingDirty）、已切到别的组或成员
  // 弹窗仍打开时 close=false，父层刷新列表但保留弹窗与未保存草稿（UI-37C1）。
  // 成功时附带发起保存的 group_id 与本次实际 PUT 的类别快照（只带提交过的
  // 类别），父层按 group_id 合并到对应组缓存，列表重拉返回前也能拿到最新值。
  saved: [payload: {
    ok: boolean
    close: boolean
    remainingDirty?: boolean
    group_id?: string
    agent_ids?: string[]
    knowledge_base_ids?: string[]
    member_ids?: string[]
    member_count?: number
  }]
  close: []
  retry: []
}>()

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

// 从当前 props 重置本地勾选与 dirty，不沿用上一次的未保存草稿。
function resetDraft() {
  applyAgentIds(props.group.agent_ids)
  applyKnowledgeBaseIds(props.group.knowledge_base_ids)
  lastSavedMemberIds.value = null
  memberDialogVisible.value = false
}

// 父层关闭会卸载编辑器，重开按 group.id 初始化；直接控制 visible 的同组
// 重开仍从当前 props 重置（既有弹窗契约）。同 id 外部刷新走下面两个
// watch 的 C-L2/L4 语义（未改动跟随、已改动保留）。
watch(() => props.group.id, resetDraft, { immediate: true })
watch(
  () => props.visible,
  (visible, previous) => {
    if (visible && previous === false) resetDraft()
  },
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

function onVisibleUpdate(nextVisible: boolean) {
  // 保存中禁用右上角关闭/遮罩/ESC 关闭；只要父层不置 visible=false 弹窗就保持。
  if (!nextVisible && !saving.value) emit('close')
}

function retryLoad() {
  emit('retry')
}

// 父层设置弹窗自身也监听 window 的 Escape；保存中捕获拦截，避免它在请求
// 结束前卸载编辑器。保存结束或弹窗不可见时移除监听。
function handleSaveEscape(event: KeyboardEvent) {
  if (!props.visible || !saving.value) return
  if (event.key !== 'Escape' && event.code !== 'Escape') return
  event.preventDefault()
  event.stopImmediatePropagation()
}
watch(
  () => props.visible && saving.value,
  (locked) => {
    if (locked) window.addEventListener('keydown', handleSaveEscape, true)
    else window.removeEventListener('keydown', handleSaveEscape, true)
  },
  { flush: 'sync' },
)
onBeforeUnmount(() => window.removeEventListener('keydown', handleSaveEscape, true))

async function saveBindings() {
  if (saving.value) return
  // 没有任何用户改动时直接返回，不对 agent / KB 发任何 PUT（C-L2）；
  // 弹窗内点保存视为完成，通知父层关闭并刷新。
  if (!agentDirty.value && !kbDirty.value) {
    emit('saved', {
      ok: true,
      close: true,
      remainingDirty: false,
      group_id: props.group.id,
    })
    return
  }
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
    // 保存期间用户仍可继续编辑：只有仍是发起保存的同一组、agent/KB
    // 两类都没有剩余未提交勾选、且成员弹窗没有打开时，才通知父层关闭
    // 弹窗；否则只刷新列表，保持弹窗打开以保留保存期间新增的勾选或成员
    // 草稿（UI-37C1、F9）。
    const remainingDirty = agentDirty.value || kbDirty.value
    const sameGroup = props.group.id === groupId
    const close = sameGroup && !remainingDirty && !memberDialogVisible.value
    emit('saved', {
      ok: true,
      close,
      remainingDirty,
      group_id: groupId,
      ...(putAgents ? { agent_ids: [...agentIds] } : {}),
      ...(putKnowledgeBases ? { knowledge_base_ids: [...knowledgeBaseIds] } : {}),
    })
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
    // 第一个请求可能已生效；本地勾选保留，方便用户核对后重试。
    // ok=false 让父层只刷新列表、保持弹窗与草稿（L4）。
    emit('saved', { ok: false, close: false })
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
    // 成员保存成功只刷新列表，不关闭绑定弹窗（保留绑定未保存草稿）。
    // 附带成员快照供父层合并缓存（F8）。
    emit('saved', {
      ok: false,
      close: false,
      group_id: groupId,
      member_ids: [...memberIds],
      member_count: memberIds.length,
    })
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
  } finally {
    memberSaving.value = false
  }
}
</script>

<style lang="less">
@keyframes pgEditorDialogIn {
  from {
    opacity: 0;
    transform: scale(0.96);
  }
  to {
    opacity: 1;
    transform: scale(1);
  }
}

@keyframes pgEditorDialogOut {
  from {
    opacity: 1;
    transform: scale(1);
  }
  to {
    opacity: 0;
    transform: scale(0.96);
  }
}

/* 覆盖 TDesign 默认的 scale(0.01) 缩放，改成轻量的 96%→100% 缩放淡入/淡出。
   不写 animation-play-state: paused：否则这条更高特异性的规则会压过 TDesign
   的 enter-to/leave-to 的 running，动画会卡住不跑。 */
.t-dialog-zoom__vue-enter-active .t-dialog.pg-editor-dialog {
  animation-name: pgEditorDialogIn;
  animation-duration: 0.18s;
  animation-timing-function: cubic-bezier(0.2, 0, 0.2, 1);
  animation-fill-mode: both;
}

.t-dialog-zoom__vue-leave-active .t-dialog.pg-editor-dialog {
  animation-name: pgEditorDialogOut;
  animation-duration: 0.18s;
  animation-timing-function: cubic-bezier(0.2, 0, 0.2, 1);
  animation-fill-mode: both;
}

@media (prefers-reduced-motion: reduce) {
  .t-dialog-zoom__vue-enter-active .t-dialog.pg-editor-dialog,
  .t-dialog-zoom__vue-leave-active .t-dialog.pg-editor-dialog {
    animation: none;
  }
}

.t-dialog.pg-editor-dialog {
  display: flex;
  flex-direction: column;
  max-width: calc(100vw - 32px);
  max-height: calc(100vh - 96px);
  max-height: calc(100dvh - 96px);
  padding: 0;
  overflow: hidden;

  .t-dialog__header {
    flex-shrink: 0;
    padding: 16px 20px 12px;
  }

  .t-dialog__body {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    padding: 12px 24px;
  }

  .t-dialog__footer {
    flex-shrink: 0;
    box-sizing: border-box;
    width: 100%;
    padding: 12px 24px 16px;
    border-top: 1px solid var(--td-component-stroke);
  }
}

@media (max-width: 720px) {
  .t-dialog.pg-editor-dialog {
    max-width: calc(100vw - 24px);

    .t-dialog__header {
      padding: 12px 16px 8px;
    }

    .t-dialog__body {
      padding: 12px 16px;
    }

    .t-dialog__footer {
      padding: 12px 16px;
    }
  }
}
</style>

<style scoped lang="less">
.pg-editor {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-width: 0;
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
  min-width: 0;

  h3 {
    margin: 0;
    font-size: var(--app-text-lg);
    word-break: break-word;
  }
}

.pg-editor__muted {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  word-break: break-word;
  overflow-wrap: anywhere;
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
  grid-template-columns: repeat(auto-fit, minmax(min(280px, 100%), 1fr));
  gap: 16px;
}

.pg-editor__binding {
  min-width: 0;

  h4 {
    margin: 0 0 8px;
    font-size: var(--app-text-base);
  }
}
</style>
