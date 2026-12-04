<script setup lang="ts">
import { canDiscard } from '@/utils/forms'

const props = withDefaults(defineProps<{
  modelValue: boolean
  title: string
  width?: string
  dirty?: boolean
  busy?: boolean
}>(), { width: '560px', dirty: false, busy: false })
const emit = defineEmits<{ 'update:modelValue': [value: boolean]; closed: [] }>()
let confirming = false

async function close() {
  if (confirming) return
  confirming = true
  try {
    if (await canDiscard(props.dirty, props.busy)) emit('update:modelValue', false)
  } finally {
    confirming = false
  }
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    :title="title"
    :width="width"
    class="oc-form-dialog"
    :close-on-click-modal="false"
    :close-on-press-escape="!busy"
    :show-close="!busy"
    :before-close="close"
    destroy-on-close
    @closed="emit('closed')"
  >
    <slot />
    <template #footer>
      <slot name="footer" :close="close" />
    </template>
  </el-dialog>
</template>
