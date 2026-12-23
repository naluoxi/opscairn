<script setup lang="ts">
import DOMPurify from 'dompurify'
import { computed, ref, watch } from 'vue'
import { codeLabel, highlightCode } from '@/ai/codeLanguages'
import { tr } from '@/i18n'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ language: string; text: string; streaming?: boolean }>()
const { state, copy, reset } = useCopyFeedback({ selectionFirst: true })
const highlighted = ref('')
const label = computed(() => codeLabel(props.language) || tr('ai.code.plain'))
const feedback = computed(() => state.value === 'failed' ? tr('ai.code.failed')
  : state.value === 'copied' ? tr('ai.aiReplyCopy.copied') : tr('ai.code.copy'))

watch([() => props.text, () => props.language, () => props.streaming], async ([text, language, streaming], _, onCleanup) => {
  reset()
  highlighted.value = ''
  if (streaming) return
  let stale = false
  onCleanup(() => { stale = true })
  try {
    const html = await highlightCode(language, text)
    if (html && !stale) {
      highlighted.value = DOMPurify.sanitize(html, {
        ALLOWED_TAGS: ['span'], ALLOWED_ATTR: ['class'], ALLOW_DATA_ATTR: false, ALLOW_ARIA_ATTR: false,
      })
    }
  } catch { /* Plain code remains readable and copyable if a grammar fails to load. */ }
}, { immediate: true })
</script>

<template>
  <div class="code-frame">
    <div class="code-toolbar">
      <bdi>{{ label }}</bdi>
      <button type="button" :class="state" :title="feedback" :aria-label="feedback" @click="copy(text)">
        <AppIcon :name="state === 'copied' ? 'check' : state === 'failed' ? 'close' : 'copy'" :size="15" />
      </button>
    </div>
    <pre class="code-body" dir="ltr"><code v-if="highlighted" v-html="highlighted + '\n'"/><code v-else>{{ text + '\n' }}</code></pre>
  </div>
</template>

<style scoped>
.code-frame {
  min-width: 0;
  background: var(--oc-bg);
  border: 1px solid var(--oc-border);
  border-radius: 6px;
}
.code-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 4px 10px 4px 18px;
  color: var(--oc-muted);
  border-bottom: 1px solid var(--oc-border);
  font-size: 12px;
  user-select: none;
}
bdi { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-weight: 600; }
button {
  display: inline-grid;
  place-items: center;
  width: 28px;
  height: 28px;
  flex: none;
  padding: 0;
  color: inherit;
  background: transparent;
  border: 0;
  border-radius: var(--oc-radius-control);
  cursor: pointer;
}
button:hover, button:focus-visible { background: var(--oc-hover); color: var(--oc-text); }
button:focus-visible { outline: 2px solid var(--oc-primary); }
button.copied { color: var(--oc-success); }
button.failed { color: var(--oc-danger); }
@media (pointer: coarse) { button { width: 44px; height: 44px; } }
.code-body { margin: 0; padding: 12px 18px; overflow-x: auto; line-height: 1.65; }
.code-body :deep(.hljs-comment) { color: var(--oc-muted); font-style: italic; }
.code-body :deep(:is(.hljs-keyword, .hljs-selector-tag, .hljs-tag, .hljs-deletion)) { color: var(--oc-danger-ink); }
.code-body :deep(:is(.hljs-literal, .hljs-number, .hljs-type, .hljs-built_in, .hljs-attr)) { color: var(--oc-action-ink); }
.code-body :deep(:is(.hljs-string, .hljs-regexp, .hljs-addition)) { color: color-mix(in srgb, var(--oc-success) 73%, var(--oc-text)); }
.code-body :deep(:is(.hljs-title, .hljs-name, .hljs-section)) { color: color-mix(in srgb, #995ad6 68%, var(--oc-text)); }
</style>
