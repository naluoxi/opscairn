<script setup lang="ts">
import { tr } from '@/i18n'
import { onBeforeUnmount, ref } from 'vue'
import type { PanelWidth } from '@/utils/workspacePanels'

const props = defineProps<{
  side: 'left' | 'right'
  panel: PanelWidth
  controls: string
  label: string
}>()
const emit = defineEmits<{ resize: [width: number]; dragging: [active: boolean] }>()
const handle = ref<HTMLElement>()
const active = ref(false)
let drag: { id: number; x: number; width: number } | undefined

function setWidth(value: number) {
  const width = Math.round(Math.max(props.panel.min, Math.min(props.panel.max, value)))
  if (width !== props.panel.width) emit('resize', width)
}
function start(event: PointerEvent) {
  if (!event.isPrimary || event.button !== 0 || drag || !handle.value) return
  event.preventDefault()
  handle.value.setPointerCapture(event.pointerId)
  handle.value.focus({ preventScroll: true })
  drag = { id: event.pointerId, x: event.clientX, width: props.panel.width }
  active.value = true
  emit('dragging', true)
}
function move(event: PointerEvent) {
  if (!drag || drag.id !== event.pointerId) return
  const delta = event.clientX - drag.x
  setWidth(drag.width + (props.side === 'left' ? delta : -delta))
}
function finish(event?: PointerEvent) {
  if (!drag || (event && event.pointerId !== drag.id)) return
  const id = drag.id
  drag = undefined
  if (handle.value?.hasPointerCapture(id)) handle.value.releasePointerCapture(id)
  active.value = false
  emit('dragging', false)
}
function keydown(event: KeyboardEvent) {
  const step = props.side === 'left' ? 24 : -24
  switch (event.key) {
    case 'ArrowLeft':
      setWidth(props.panel.width - step)
      break
    case 'ArrowRight':
      setWidth(props.panel.width + step)
      break
    case 'Home':
      setWidth(props.panel.min)
      break
    case 'End':
      setWidth(props.panel.max)
      break
    default:
      return
  }
  event.preventDefault()
  event.stopPropagation()
}
onBeforeUnmount(() => finish())
</script>

<template>
  <div
    ref="handle"
    class="workspace-separator"
    :class="[side, { active }]"
    role="separator"
    tabindex="0"
    aria-orientation="vertical"
    :aria-label="label"
    :aria-controls="controls"
    :aria-valuemin="panel.min"
    :aria-valuemax="panel.max"
    :aria-valuenow="panel.width"
    :aria-valuetext="tr('workspace.workspaceSeparator.xiangSu', { width: panel.width })"
    @pointerdown="start"
    @pointermove="move"
    @pointerup="finish"
    @pointercancel="finish"
    @lostpointercapture="finish"
    @keydown="keydown"
  >
    <svg class="grip" viewBox="0 0 9 14" aria-hidden="true" focusable="false">
      <circle cx="3" cy="4" r="0.9" />
      <circle cx="6" cy="4" r="0.9" />
      <circle cx="3" cy="7" r="0.9" />
      <circle cx="6" cy="7" r="0.9" />
      <circle cx="3" cy="10" r="0.9" />
      <circle cx="6" cy="10" r="0.9" />
    </svg>
  </div>
</template>

<style scoped>
.workspace-separator {
  position: absolute;
  top: 0;
  bottom: 0;
  --separator-hit-width: 11px;
  z-index: 3;
  width: var(--separator-hit-width);
  display: grid;
  place-items: center;
  touch-action: none;
  user-select: none;
  cursor: col-resize;
  outline: none;
}
/* Keep the hit area over the adjoining panels without reserving layout space. */
.left { right: calc((1px - var(--separator-hit-width)) / 2); }
.right { left: calc((1px - var(--separator-hit-width)) / 2); }
.workspace-separator::before,
.grip {
  grid-area: 1 / 1;
  pointer-events: none;
}
.workspace-separator::before {
  content: '';
  height: 100%;
  width: 1px;
  background: color-mix(in srgb, var(--oc-border) 75%, transparent);
}
.grip {
  --grip-fill: rgb(68 70 74 / 48%);
  box-sizing: border-box;
  width: var(--separator-hit-width);
  height: 16px;
  border: 1px solid rgb(182 188 196 / 24%);
  border-radius: 8px;
  color: rgb(218 223 230 / 72%);
  fill: currentColor;
  background: var(--grip-fill) padding-box;
}
@media (width > 900px) {
  /* The panels share a bottom edge, even when a toolbar offsets their tops. */
  .grip {
    position: absolute;
    bottom: clamp(8px, var(--workspace-grip-from-bottom, 50%), calc(100% - 8px));
    transform: translateY(50%);
  }
}
.workspace-separator:is(:hover, :focus-visible, .active) .grip {
  --grip-fill: color-mix(in srgb, var(--oc-primary) 26%, var(--oc-bg));
  border-color: color-mix(in srgb, var(--oc-primary) 70%, transparent);
  color: var(--oc-text);
}
.workspace-separator:is(:focus-visible, .active) .grip {
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--oc-primary) 22%, transparent);
}
</style>
