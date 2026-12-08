<template>
  <t-dialog
    :visible="visible"
    width="560px"
    :header="t('userManagement.permissionGroups.members.dialogTitle')"
    :confirm-btn="{ content: t('userManagement.permissionGroups.members.confirm'), loading: submitting }"
    :cancel-btn="{ content: t('userManagement.permissionGroups.members.cancel') }"
    :close-on-overlay-click="!submitting"
    :close-on-esc-keydown="!submitting"
    @update:visible="onVisibleUpdate"
    @confirm="confirm"
  >
    <div class="pg-members">
      <t-input
        v-model="keyword"
        :placeholder="t('userManagement.permissionGroups.members.searchPlaceholder')"
        clearable
        @change="onSearch"
        @enter="onSearch"
      >
        <template #prefix-icon><t-icon name="search" size="16px" /></template>
      </t-input>

      <p class="pg-members__count">
        {{ t('userManagement.permissionGroups.members.selectedCount', { count: selectedIds.length }) }}
      </p>

      <div v-if="loading" class="pg-members__state">
        <t-loading size="small" />
        <span>{{ t('userManagement.permissionGroups.loading') }}</span>
      </div>
      <t-alert v-else-if="loadError" theme="error" :message="loadError">
        <template #operation>
          <t-button size="small" @click="load">{{ t('userManagement.permissionGroups.retry') }}</t-button>
        </template>
      </t-alert>
      <div v-else class="pg-members__list">
        <t-checkbox-group v-if="users.length > 0" :value="selectedIds" @change="onSelectionChange">
          <t-checkbox
            v-for="user in users"
            :key="user.user_id"
            :value="user.user_id"
            class="pg-members__option"
          >
            <span class="pg-members__name">{{ displayName(user) }}</span>
            <span v-if="user.email" class="pg-members__email">{{ user.email }}</span>
          </t-checkbox>
        </t-checkbox-group>
        <p v-else class="pg-members__empty">
          {{ t('userManagement.permissionGroups.members.empty') }}
        </p>
      </div>

      <t-pagination
        v-if="total > pageSize"
        v-model="page"
        :total="total"
        :page-size="pageSize"
        size="small"
        :show-jumper="false"
        show-page-number
        @change="load"
      />
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { listUsers, type UserManagementItem } from '@/api/user-management'
import { resolvePermissionGroupError } from './permissionGroupErrors'

const props = defineProps<{
  visible: boolean
  tenantId: number | null
  memberIds: string[]
}>()

const emit = defineEmits<{
  close: []
  confirm: [memberIds: string[]]
}>()

const { t } = useI18n()

const keyword = ref('')
const page = ref(1)
const pageSize = 20
const total = ref(0)
const users = ref<UserManagementItem[]>([])
const selectedIds = ref<string[]>([])
const loading = ref(false)
const loadError = ref('')
const submitting = ref(false)

watch(
  () => props.visible,
  (visible) => {
    if (!visible) return
    selectedIds.value = [...props.memberIds]
    keyword.value = ''
    page.value = 1
    void load()
  },
)

async function load() {
  if (props.tenantId == null) return
  loading.value = true
  loadError.value = ''
  try {
    const response = await listUsers(props.tenantId, {
      page: page.value,
      page_size: pageSize,
      q: keyword.value.trim() || undefined,
    })
    users.value = response.data?.items ?? []
    total.value = response.data?.total ?? 0
  } catch (error) {
    users.value = []
    total.value = 0
    loadError.value = resolvePermissionGroupError(error)
  } finally {
    loading.value = false
  }
}

function onSearch() {
  page.value = 1
  void load()
}

function onSelectionChange(value: Array<string | number>) {
  selectedIds.value = value.map(String)
}

function displayName(user: UserManagementItem): string {
  return user.username || user.email || user.user_id
}

function onVisibleUpdate(visible: boolean) {
  if (!visible && !submitting.value) emit('close')
}

function confirm() {
  if (submitting.value) return
  submitting.value = true
  emit('confirm', [...selectedIds.value])
  submitting.value = false
  emit('close')
}
</script>

<style scoped lang="less">
.pg-members {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 0;
}

.pg-members__count {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-members__state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 24px 0;
  color: var(--td-text-color-secondary);
}

.pg-members__list {
  max-height: 300px;
  padding: 8px 10px;
  overflow-y: auto;
  border: 1px solid var(--td-component-stroke);
  border-radius: 6px;
}

.pg-members__option {
  display: flex;
  width: 100%;
  padding: 4px 0;
}

.pg-members__name {
  color: var(--td-text-color-primary);
}

.pg-members__email {
  margin-left: 8px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-members__empty {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}
</style>
