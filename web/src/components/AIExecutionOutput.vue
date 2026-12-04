<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, ref, watch } from 'vue'

const props = defineProps<{ text: string }>()
const body = ref<HTMLElement>()

watch(() => props.text, async () => {
  const nearBottom = !body.value ||
    body.value.scrollHeight - body.value.scrollTop - body.value.clientHeight < 40
  await nextTick()
  if (nearBottom && body.value) body.value.scrollTop = body.value.scrollHeight
}, { immediate: true })
</script>

<template>
  <pre ref="body" class="execution-output" :aria-label="tr('ai.aiExecutionOutput.mingLingOutput')">{{ text }}</pre>
</template>

<style scoped>
.execution-output {
  max-height: 240px;
  margin: 8px 0 12px 21px;
  padding: 10px 12px;
  overflow: auto;
  border-radius: 6px;
  background: var(--oc-bg);
  color: var(--oc-text);
  font: 12px/1.7 var(--oc-mono);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
