<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, ref, watch } from 'vue'
import type { AIWebSource } from '@/apis/ai'
import AIWebSourceList from './AIWebSourceList.vue'

const props = defineProps<{
  id: string
  anchor?: HTMLElement
  sources: readonly AIWebSource[]
  snippets?: boolean
  keyboard?: boolean
}>()
const emit = defineEmits<{ close: []; enter: []; leave: [] }>()
const card = ref<HTMLElement>()
const position = ref<Record<string, string>>()

function firstLink() {
  return card.value?.querySelector<HTMLAnchorElement>('a[href]')
}

function update() {
  const anchor = props.anchor
  const panel = card.value
  if (!anchor || !panel) return
  if (!anchor.isConnected) {
    emit('close')
    return
  }
  const viewport = window.visualViewport
  const leftEdge = viewport?.offsetLeft ?? 0
  const topEdge = viewport?.offsetTop ?? 0
  const rightEdge = leftEdge + (viewport?.width ?? innerWidth)
  const bottomEdge = topEdge + (viewport?.height ?? innerHeight)
  const gap = 7
  const inset = 10
  const rect = anchor.getBoundingClientRect()
  if (rect.bottom <= topEdge || rect.top >= bottomEdge) {
    emit('close')
    return
  }
  const width = Math.min(352, rightEdge - leftEdge - inset * 2)
  panel.style.width = width + 'px'
  const desired = Math.min(350, panel.scrollHeight + 2)
  const above = rect.top - topEdge - gap - inset
  const below = bottomEdge - rect.bottom - gap - inset
  const placeBelow = props.snippets
    ? below >= desired || below >= above
    : !(above >= desired || above >= below)
  const height = Math.max(0, Math.min(350, placeBelow ? below : above))
  position.value = {
    width: width + 'px',
    left: Math.max(leftEdge + inset, Math.min(rect.left, rightEdge - width - inset)) + 'px',
    top: (placeBelow ? rect.bottom + gap : rect.top - gap - Math.min(desired, height)) + 'px',
    maxHeight: height + 'px',
    visibility: 'visible',
  }
}

watch(() => props.anchor, (anchor, _, onCleanup) => {
  if (!anchor) return
  const viewport = window.visualViewport
  let frame = 0
  const schedule = () => {
    cancelAnimationFrame(frame)
    frame = requestAnimationFrame(update)
  }
  const pointer = (e: PointerEvent) => {
    if (e.target instanceof Node && !anchor.contains(e.target) && !card.value?.contains(e.target)) emit('close')
  }
  const keyboard = (e: KeyboardEvent) => {
    if (e.key === 'Escape') {
      e.preventDefault()
      const focused = document.activeElement
      emit('close')
      if (focused === anchor || card.value?.contains(focused) || props.keyboard)
        anchor.focus({ preventScroll: true })
    } else if (e.key === 'Tab' && !e.shiftKey && document.activeElement === anchor && firstLink()) {
      e.preventDefault()
      firstLink()?.focus({ preventScroll: true })
    }
  }
  const scrolled = (e: Event) => {
    if (!(e.target instanceof Node) || !card.value?.contains(e.target)) schedule()
  }
  document.addEventListener('pointerdown', pointer)
  document.addEventListener('keydown', keyboard)
  window.addEventListener('resize', schedule)
  window.addEventListener('scroll', scrolled, { capture: true, passive: true })
  viewport?.addEventListener('resize', schedule)
  viewport?.addEventListener('scroll', schedule)
  void nextTick(() => {
    if (props.anchor !== anchor) return
    update()
    if (props.keyboard)
      void nextTick(() => firstLink()?.focus({ preventScroll: true }))
  })
  onCleanup(() => {
    cancelAnimationFrame(frame)
    position.value = undefined
    document.removeEventListener('pointerdown', pointer)
    document.removeEventListener('keydown', keyboard)
    window.removeEventListener('resize', schedule)
    window.removeEventListener('scroll', scrolled, true)
    viewport?.removeEventListener('resize', schedule)
    viewport?.removeEventListener('scroll', schedule)
  })
}, { flush: 'post', immediate: true })
</script>

<template>
  <Teleport to="body">
    <div
      v-if="anchor"
      :id="id"
      ref="card"
      class="ai-source-card"
      :style="position ?? { visibility: 'hidden' }"
      role="dialog"
      :aria-label="snippets ? tr('ai.aiWebSourceCard.yinYongXiangQing') : tr('ai.aiWebSourceCard.wangYeLaiYuan')"
      @pointerenter="$emit('enter')"
      @pointerleave="$emit('leave')"
    >
      <AIWebSourceList :sources="sources" :snippets="snippets" />
    </div>
  </Teleport>
</template>

<style scoped>
.ai-source-card {
  position: fixed;
  z-index: 2100;
  box-sizing: border-box;
  padding: 10px 12px;
  overflow-y: auto;
  overscroll-behavior: contain;
  color: var(--oc-text);
  background: var(--oc-surface);
  border: 1px solid var(--oc-border);
  border-radius: 12px;
  box-shadow: 0 8px 26px rgb(0 0 0 / 14%);
  font-size: 13px;
  line-height: 1.5;
}
</style>
