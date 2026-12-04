<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, onMounted, ref, watch } from 'vue'
import type { InputInstance } from 'element-plus'

const props = defineProps<{ modelValue: string; disabled?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: string]; submit: [] }>()
const field = ref<InputInstance>()
const composing = ref(false)
function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Enter') return
  event.stopPropagation()
  if (composing.value || event.isComposing || event.keyCode === 229) return
  event.preventDefault()
  if (!props.disabled && !event.repeat) emit('submit')
}
async function showTail() {
  await nextTick()
  const input = field.value?.input
  if (input && document.activeElement !== input) input.scrollLeft = input.scrollWidth
}
watch(() => props.modelValue, showTail)
onMounted(showTail)
</script>

<template>
  <el-input
    ref="field"
    :model-value="modelValue"
    :disabled="disabled"
    :title="modelValue"
    size="small"
    :aria-label="tr('files.filePathInput.directoryLuJing')"
    :placeholder="tr('files.filePathInput.inputDirectoryLuJing')"
    enterkeyhint="go"
    @update:model-value="emit('update:modelValue', $event)"
    @blur="showTail"
    @compositionstart="composing = true"
    @compositionend="composing = false"
    @keydown="onKeydown"
  />
</template>
