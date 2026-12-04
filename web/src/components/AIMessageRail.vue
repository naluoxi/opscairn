<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import type { AITurn } from '@/apis/ai'
import { messageNavigation, type MessageNavigationItem } from '@/ai/messageNavigation'

const props = defineProps<{
  turns: AITurn[]
  pane: HTMLElement
  thread: HTMLElement
}>()
const list = ref<HTMLElement>()
const hasRoom = ref(false)
const items = computed(() => hasRoom.value ? messageNavigation(props.turns) : [])
const paneTop = ref(0)
const paneHeight = ref(0)
const current = ref('')
const visible = ref(new Set<string>())
const focused = ref('')
const previewKey = ref('')
const previewY = ref(0)
const previewId = useId()
const previewIndex = computed(() => items.value.findIndex(item => item.key === previewKey.value))
const preview = computed(() => items.value[previewIndex.value])
let resize: ResizeObserver
let frame = 0
let leaveTimer: ReturnType<typeof setTimeout> | undefined
let jumpRequest = 0

function marker(key: string) {
  return list.value?.querySelector<HTMLButtonElement>(`[data-message-key="${CSS.escape(key)}"]`)
}

function measureRoom() {
  const area = props.pane.getBoundingClientRect()
  const thread = props.thread.getBoundingClientRect()
  const inset = parseFloat(getComputedStyle(props.thread).paddingInlineStart)
  hasRoom.value = thread.left + inset - area.left >= 64
  if (!hasRoom.value) {
    focused.value = ''
    closePreview()
    return
  }
  paneTop.value = props.pane.offsetTop
  const covered = parseFloat(getComputedStyle(props.pane).scrollPaddingBlockEnd) || 0
  paneHeight.value = Math.max(0, area.height - covered)
  scheduleUpdate()
}

function update() {
  frame = 0
  if (!hasRoom.value) return
  const area = props.pane.getBoundingClientRect()
  const readingLine = area.top + paneHeight.value * 0.2
  const readingEnd = area.top + paneHeight.value
  const inView = new Set<string>()
  let nearest = items.value[0]?.key ?? ''
  for (const anchor of props.thread.querySelectorAll<HTMLElement>('[data-message-anchor]')) {
    if (anchor.closest('details:not([open])')) continue
    const rect = anchor.getBoundingClientRect()
    if (rect.top >= readingEnd) break
    const key = anchor.dataset.messageAnchor!
    if (rect.top <= readingLine) nearest = key
    if (rect.bottom > area.top) inView.add(key)
  }
  const remainingScroll = props.pane.scrollHeight - props.pane.clientHeight
  if (remainingScroll > 0 && props.pane.scrollTop >= remainingScroll - 1) {
    nearest = items.value[items.value.length - 1]?.key ?? nearest
  }
  visible.value = inView
  current.value = nearest
  const nav = list.value
  if (nav && nav.scrollHeight > nav.clientHeight && !focused.value && !previewKey.value) {
    const button = marker(nearest)
    if (button && button.offsetTop < nav.scrollTop) nav.scrollTop = button.offsetTop
    else if (button && button.offsetTop + button.offsetHeight > nav.scrollTop + nav.clientHeight) {
      nav.scrollTop = button.offsetTop + button.offsetHeight - nav.clientHeight
    }
  }
  alignPreview()
}

function alignPreview() {
  if (preview.value) {
    const button = marker(preview.value.key)
    if (button) positionPreview(button)
  }
}

function scheduleUpdate() {
  if (hasRoom.value && !frame) frame = requestAnimationFrame(update)
}

function positionPreview(button: HTMLElement) {
  const box = button.getBoundingClientRect()
  previewY.value = box.top + box.height / 2 - props.pane.getBoundingClientRect().top
}

function showPreview(item: MessageNavigationItem, event: Event) {
  keepPreview()
  previewKey.value = item.key
  positionPreview(event.currentTarget as HTMLElement)
}

function keepPreview() {
  clearTimeout(leaveTimer)
}

function closePreview() {
  clearTimeout(leaveTimer)
  previewKey.value = ''
}

function leavePreview() {
  clearTimeout(leaveTimer)
  leaveTimer = setTimeout(closePreview, 120)
}

async function jump(item: MessageNavigationItem) {
  const request = ++jumpRequest
  closePreview()
  const turn = props.thread.querySelector<HTMLElement>(`[data-turn-id="${CSS.escape(item.turnId)}"]`)
  if (!turn) return
  if (item.messageId) {
    const details = turn.querySelector<HTMLDetailsElement>('details.turn-process:not([open])')
    if (details) {
      details.querySelector('summary')?.click()
      await nextTick()
      details.getBoundingClientRect()
      // The growing process can otherwise clamp a jump near the end of the transcript.
      const transitions = details.getAnimations({ subtree: true }).filter(
        animation => 'transitionProperty' in animation && animation.transitionProperty === 'grid-template-rows',
      )
      await Promise.allSettled(transitions.map(animation => animation.finished))
    }
  }
  const target = turn.querySelector<HTMLElement>(`[data-message-anchor="${CSS.escape(item.key)}"]`)
  if (request !== jumpRequest || !target?.isConnected) return
  const offset = target.getBoundingClientRect().top - props.pane.getBoundingClientRect().top
  props.pane.scrollTop += offset - 16
  scheduleUpdate()
}

function navigate(event: KeyboardEvent, index: number) {
  if (event.key === 'Escape') {
    closePreview()
    return
  }
  const last = items.value.length - 1
  const positions: Record<string, number> = {
    ArrowDown: Math.min(last, index + 1),
    ArrowUp: Math.max(0, index - 1),
    Home: 0,
    End: last,
  }
  const next = positions[event.key]
  if (typeof next !== 'number') return
  event.preventDefault()
  marker(items.value[next].key)?.focus()
}

function leaveFocus(event: FocusEvent) {
  if (event.relatedTarget instanceof Node && list.value?.contains(event.relatedTarget)) return
  focused.value = ''
  closePreview()
}

onMounted(() => {
  resize = new ResizeObserver(measureRoom)
  resize.observe(props.pane)
  resize.observe(props.thread)
  props.pane.addEventListener('scroll', scheduleUpdate, { passive: true })
  measureRoom()
})
watch(items, scheduleUpdate, { flush: 'post' })
onBeforeUnmount(() => {
  jumpRequest++
  resize.disconnect()
  props.pane.removeEventListener('scroll', scheduleUpdate)
  cancelAnimationFrame(frame)
  clearTimeout(leaveTimer)
})
</script>

<template>
  <div v-if="items.length" class="message-rail" :style="{ top: paneTop + 'px', height: paneHeight + 'px' }">
    <nav ref="list" :aria-label="tr('ai.aiMessageRail.duiHuaXiaoXiDaoHang')" @pointerleave="leavePreview" @focusout="leaveFocus" @scroll="alignPreview">
      <button
        v-for="(item, index) in items"
        :key="item.key"
        type="button"
        :data-message-key="item.key"
        :aria-label="item.title"
        :aria-current="current === item.key ? 'location' : undefined"
        :aria-describedby="previewKey === item.key && item.reply ? previewId : undefined"
        :tabindex="item.key === (focused || current) ? 0 : -1"
        :class="{ 'in-view': visible.has(item.key), selected: previewKey === item.key,
          neighbor: preview && Math.abs(index - previewIndex) === 1,
          nearby: preview && Math.abs(index - previewIndex) === 2 }"
        @pointerenter="showPreview(item, $event)"
        @focus="focused = item.key; showPreview(item, $event)"
        @keydown="navigate($event, index)"
        @click="jump(item)"
      />
    </nav>
    <div
      v-if="preview"
      class="message-rail-preview"
      role="tooltip"
      :style="{ '--marker-y': previewY + 'px' }"
      @pointerenter="keepPreview"
      @pointerleave="leavePreview"
    >
      <strong>{{ preview.title }}</strong>
      <p v-if="preview.reply" :id="previewId">{{ preview.reply }}</p>
    </div>
  </div>
</template>

<style scoped>
.message-rail {
  position: absolute;
  inset-inline: 0;
  pointer-events: none;
  z-index: 1;
}
.message-rail nav {
  position: absolute;
  inset-inline-start: 8px;
  top: 50%;
  transform: translateY(-50%);
  max-height: calc(100% - 24px);
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-width: none;
  pointer-events: auto;
}
.message-rail button {
  display: flex;
  align-items: center;
  width: 36px;
  height: 10px;
  padding: 0 0 0 7px;
  border: 0;
  background: transparent;
  color: color-mix(in srgb, var(--oc-text) 23%, transparent);
  cursor: pointer;
}
.message-rail button::before {
  content: '';
  width: 6px;
  height: 2px;
  background: currentColor;
}
@media (prefers-reduced-motion: no-preference) {
  .message-rail button::before {
    transition: width 120ms ease-out;
  }
}
.message-rail .in-view,
.message-rail [aria-current] {
  color: var(--oc-muted);
}
.message-rail .nearby::before { width: 10px; }
.message-rail .neighbor::before { width: 16px; }
.message-rail .selected::before { width: 26px; }
.message-rail .selected { color: var(--oc-text); }
.message-rail button:focus-visible {
  outline-offset: -1px;
}
.message-rail-preview {
  position: absolute;
  inset-inline-start: 48px;
  top: clamp(60px, var(--marker-y), calc(100% - 60px));
  transform: translateY(-50%);
  width: 320px;
  max-width: calc(100% - 60px);
  padding: 10px 12px;
  background: var(--oc-surface);
  color: var(--oc-text);
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-dialog);
  box-shadow: 0 6px 20px rgb(0 0 0 / 9%);
  font-size: 13px;
  line-height: 20px;
  pointer-events: auto;
}
.message-rail-preview strong {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-weight: 600;
}
.message-rail-preview p {
  display: -webkit-box;
  -webkit-line-clamp: 3;
  -webkit-box-orient: vertical;
  overflow: hidden;
  overflow-wrap: anywhere;
  margin: 4px 0 0;
  color: var(--oc-muted);
}
</style>
