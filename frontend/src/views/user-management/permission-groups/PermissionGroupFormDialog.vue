<template>
  <t-dialog
    :visible="visible"
    width="480px"
    :header="mode === 'create'
      ? t('userManagement.permissionGroups.createDialog.createTitle')
      : t('userManagement.permissionGroups.createDialog.renameTitle')"
    :confirm-btn="{ content: t('userManagement.permissionGroups.createDialog.submit'), loading: submitting }"
    :cancel-btn="{ content: t('userManagement.permissionGroups.createDialog.cancel') }"
    :close-on-overlay-click="!submitting"
    :close-on-esc-keydown="!submitting"
    @update:visible="onVisibleUpdate"
    @confirm="submit"
  >
    <t-form ref="formRef" :data="form" :rules="rules" label-align="top" @submit="onSubmit">
      <t-form-item :label="t('userManagement.permissionGroups.createDialog.name')" name="name">
        <t-input
          v-model="form.name"
          maxlength="255"
          :placeholder="t('userManagement.permissionGroups.createDialog.namePlaceholder')"
        />
      </t-form-item>

      <t-form-item
        v-if="mode === 'create'"
        :label="t('userManagement.permissionGroups.createDialog.type')"
        name="type"
      >
        <t-radio-group v-model="form.type">
          <t-radio value="department">
            {{ t('userManagement.permissionGroups.createDialog.department') }}
          </t-radio>
          <t-radio value="all" :disabled="allMembersExists">
            {{ t('userManagement.permissionGroups.createDialog.allMembers') }}
          </t-radio>
        </t-radio-group>
        <p v-if="allMembersExists" class="pg-form__hint">
          {{ t('userManagement.permissionGroups.createDialog.allMembersDisabled') }}
        </p>
      </t-form-item>

      <t-form-item
        v-if="mode === 'create' && form.type === 'department'"
        :label="t('userManagement.permissionGroups.createDialog.departmentKey')"
        name="departmentKey"
      >
        <t-input
          v-model="form.departmentKey"
          maxlength="500"
          :placeholder="t('userManagement.permissionGroups.createDialog.departmentKeyPlaceholder')"
        />
      </t-form-item>
    </t-form>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin, type FormInstanceFunctions, type FormRule } from 'tdesign-vue-next'
import {
  createPermissionGroup,
  renamePermissionGroup,
  type PermissionGroupDetail,
} from '@/api/system/permissionGroups'
import { resolvePermissionGroupError } from './permissionGroupErrors'

type FormMode = 'create' | 'rename'

const props = defineProps<{
  visible: boolean
  mode: FormMode
  tenantId: number | null
  group: PermissionGroupDetail | null
  allMembersExists: boolean
}>()

const emit = defineEmits<{ close: []; completed: [] }>()

const { t } = useI18n()
const formRef = ref<FormInstanceFunctions | null>(null)
const submitting = ref(false)

const form = reactive({
  name: '',
  type: 'department' as 'department' | 'all',
  departmentKey: '',
})

const rules = computed<Record<string, FormRule[]>>(() => ({
  name: [
    {
      required: true,
      message: t('userManagement.permissionGroups.createDialog.nameRequired'),
      trigger: 'blur',
    },
    {
      max: 255,
      message: t('userManagement.permissionGroups.createDialog.nameTooLong'),
      trigger: 'blur',
    },
  ],
  departmentKey:
    props.mode === 'create' && form.type === 'department'
      ? [
          {
            required: true,
            message: t('userManagement.permissionGroups.createDialog.departmentKeyRequired'),
            trigger: 'blur',
          },
          {
            max: 500,
            message: t('userManagement.permissionGroups.createDialog.departmentKeyTooLong'),
            trigger: 'blur',
          },
        ]
      : [],
}))

watch(
  () => props.visible,
  (visible) => {
    if (!visible) return
    form.name = props.mode === 'rename' ? (props.group?.name ?? '') : ''
    form.type = 'department'
    form.departmentKey = ''
  },
)

function onVisibleUpdate(visible: boolean) {
  if (!visible && !submitting.value) emit('close')
}

// TDesign 的 submit 回调参数是 { validateResult, firstError, e }，不是原生
// Event；忽略该对象，回车提交与点击确认走同一条 submit 路径（C-L6）。
function onSubmit() {
  if (submitting.value) return
  void submit()
}

async function submit() {
  if (submitting.value) return
  // 进入后立刻占位再校验：回车（onSubmit）与点击确认（onConfirm）在同一
  // tick 触发时只能走一次提交，避免重复创建/改名（N2）。
  submitting.value = true
  try {
    // formRef 未挂载时提前返回；不得用可选链静默跳过校验（A7）。
    const formInstance = formRef.value
    if (!formInstance) return
    let valid = false
    try {
      // validate 成功时也可能返回结果对象，只有明确 true 才算通过。
      valid = (await formInstance.validate()) === true
    } catch {
      // 校验自身抛错按校验不通过处理：不发起提交。
      return
    }
    if (!valid) return
    if (props.mode === 'rename') {
      if (!props.group) throw new Error('missing group')
      await renamePermissionGroup(props.tenantId, props.group.id, form.name.trim())
      MessagePlugin.success(t('userManagement.permissionGroups.toasts.renamed'))
    } else {
      await createPermissionGroup(props.tenantId, {
        name: form.name.trim(),
        ...(form.type === 'department'
          ? { department_key: form.departmentKey.trim(), is_all_members: false }
          : { is_all_members: true }),
      })
      MessagePlugin.success(t('userManagement.permissionGroups.toasts.created'))
    }
    emit('completed')
    emit('close')
  } catch (error) {
    MessagePlugin.error(resolvePermissionGroupError(error))
  } finally {
    // 正常提交、校验不通过、校验抛错都在这里复位。
    submitting.value = false
  }
}
</script>

<style scoped lang="less">
.pg-form__hint {
  margin: 6px 0 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}
</style>
