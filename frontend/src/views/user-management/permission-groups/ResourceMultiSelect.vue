<template>
  <div class="pg-resource">
    <t-input
      v-model="keyword"
      class="pg-resource__search"
      :placeholder="searchPlaceholder"
      clearable
    >
      <template #prefix-icon><t-icon name="search" size="16px" /></template>
    </t-input>

    <div class="pg-resource__list">
      <t-checkbox-group
        v-if="filteredOptions.length > 0"
        :value="modelValue"
        class="pg-resource__group"
        @change="onChange"
      >
        <t-checkbox
          v-for="option in filteredOptions"
          :key="option.id"
          :value="option.id"
          :disabled="option.builtin === true"
          class="pg-resource__option"
        >
          <span class="pg-resource__label" :title="option.label">{{ option.label }}</span>
          <span v-if="option.builtin" class="pg-resource__hint">
            {{ $t('userManagement.permissionGroups.bindings.builtinUnavailable') }}
          </span>
        </t-checkbox>
      </t-checkbox-group>
      <p v-else class="pg-resource__empty">{{ emptyText }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'

export interface ResourceOption {
  id: string
  label: string
  // 内置 agent 恒可用，不能通过权限组/个人例外收权（C-B2）。
  builtin?: boolean
}

const props = defineProps<{
  modelValue: string[]
  options: ResourceOption[]
  searchPlaceholder: string
  emptyText: string
}>()

const emit = defineEmits<{ 'update:modelValue': [value: string[]] }>()

const keyword = ref('')

// 已绑定但不在当前可选列表里的 ID（如资源已删除）也要展示，
// 否则用户既看不到也无法移除；保存时仍按原 ID 全量提交。
const mergedOptions = computed<ResourceOption[]>(() => {
  const known = new Set(props.options.map((option) => option.id))
  const missing = props.modelValue
    .filter((id) => !known.has(id))
    .map((id) => ({ id, label: id }))
  return [...props.options, ...missing]
})

const filteredOptions = computed(() => {
  const query = keyword.value.trim().toLowerCase()
  if (!query) return mergedOptions.value
  return mergedOptions.value.filter((option) => option.label.toLowerCase().includes(query))
})

function onChange(value: Array<string | number>) {
  emit('update:modelValue', value.map(String))
}
</script>

<style scoped lang="less">
.pg-resource {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}

.pg-resource__search {
  width: 100%;
}

.pg-resource__list {
  max-height: 220px;
  padding: 8px 10px;
  overflow-y: auto;
  border: 1px solid var(--td-component-stroke);
  border-radius: 6px;
}

.pg-resource__group {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.pg-resource__label {
  display: inline-block;
  max-width: 380px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: bottom;
}

.pg-resource__empty {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}

.pg-resource__hint {
  margin-left: 6px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-xs);
}
</style>
