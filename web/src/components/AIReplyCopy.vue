<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import type { AITurn } from '@/apis/ai'
import { turnTimeline } from '@/ai/activity'
import { copyWithSelection } from '@/utils/copyWithSelection'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ turn: AITurn }>()
const text = computed(() => props.turn.status === 'completed'
  ? turnTimeline(props.turn).reply?.text ?? props.turn.output
  : props.turn.output)
const state = ref<'idle' | 'copied' | 'failed'>('idle')
const manualText = ref<HTMLTextAreaElement>()
const label = computed(() => {
  if (state.value === 'copied') return tr('ai.aiReplyCopy.copied')
  if (state.value === 'failed') return tr('ai.aiReplyCopy.againCopyHuiFu')
  return tr('ai.aiReplyCopy.copyHuiFu')
})
let attempt = 0
let timer: ReturnType<typeof setTimeout>

async function copy() {
  const current = ++attempt
  clearTimeout(timer)
  state.value = 'idle'
  let copied = false
  try {
    await copyWithSelection(text.value)
    copied = true
  } catch { /* Reveal the manual copy field below. */ }
  if (current !== attempt) return
  state.value = copied ? 'copied' : 'failed'
  if (copied) {
    timer = setTimeout(() => { state.value = 'idle' }, 1600)
  } else {
    await nextTick()
    if (current !== attempt) return
    manualText.value?.focus({ preventScroll: true })
    manualText.value?.select()
  }
}

onBeforeUnmount(() => {
  attempt++
  clearTimeout(timer)
})
</script>

<template>
  <span class="reply-copy-control" :class="{ 'copy-feedback': state !== 'idle', 'copy-failed': state === 'failed' }">
    <button
      type="button"
      class="reply-copy"
      :aria-label="label"
      :title="label"
      @click="copy"
    >
      <AppIcon :name="state === 'copied' ? 'check' : 'copy'" :size="16" />
    </button>
    <label v-if="state === 'failed'" class="manual-copy">
      <span role="status">{{ tr('ai.aiReplyCopy.ziDongCopyFailedQingShouDeHuiFu') }}</span>
      <textarea ref="manualText" :value="text" rows="2" readonly :aria-label="tr('ai.aiReplyCopy.shouDongCopyHuiFu')" />
    </label>
  </span>
</template>

<style scoped>
.reply-copy-control {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.copy-failed {
  width: 100%;
  align-items: flex-start;
}
.manual-copy {
  flex: 1;
  display: grid;
  gap: 4px;
  min-width: 0;
}
.manual-copy textarea {
  width: 100%;
  padding: 6px 8px;
  resize: vertical;
  font-family: inherit;
  font-size: 14px;
  line-height: 1.6;
  color: var(--oc-text);
  background: var(--oc-surface);
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
}
.reply-copy {
  display: inline-grid;
  place-items: center;
  width: 28px;
  height: 28px;
  padding: 0;
  background: transparent;
  border: 0;
  border-radius: var(--oc-radius-control);
  color: var(--oc-muted);
  cursor: pointer;
}
.reply-copy:hover,
.reply-copy:focus-visible {
  background: var(--oc-hover);
  color: var(--oc-text);
}
.reply-copy:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 1px;
}
@media (pointer: coarse) {
  .reply-copy {
    width: 44px;
    height: 44px;
  }
}
</style>
