<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { useZIndex } from 'element-plus'

defineOptions({ inheritAttrs: false })
const props = withDefaults(defineProps<{
  side?: 'top' | 'bottom'
  align?: 'start' | 'end'
  disabled?: boolean
  label?: string
  focusSelected?: boolean
  keepTextVisible?: boolean
}>(), { side: 'bottom', align: 'end' })
const emit = defineEmits<{
  command: [command: string]
  'visible-change': [open: boolean]
}>()

const id = useId()
const triggerID = `app-dropdown-trigger-${id}`
const menuID = `app-dropdown-menu-${id}`
const menu = ref<HTMLElement>()
const open = ref(false)
const rendered = ref(false)
const { nextZIndex } = useZIndex()
const motionDuration = 170
const gap = 7
const inset = 8
const itemSelector = 'button[role^="menuitem"]'
let anchor: HTMLElement | undefined
let tracking: AbortController | undefined
let frame = 0
let hideTimer: ReturnType<typeof setTimeout> | undefined

function items() {
  return Array.from(menu.value?.querySelectorAll<HTMLButtonElement>(`${itemSelector}:not(:disabled)`) ?? [])
}

function position() {
  const element = menu.value
  if (!anchor?.isConnected || !element || anchor.closest('[inert]')) {
    close()
    return
  }
  const box = anchor.getBoundingClientRect()
  const viewport = window.visualViewport
  const left = (viewport?.offsetLeft ?? 0) + inset
  const top = (viewport?.offsetTop ?? 0) + inset
  const right = left + (viewport?.width ?? innerWidth) - inset * 2
  const bottom = top + (viewport?.height ?? innerHeight) - inset * 2
  if (!box.width || !box.height || box.bottom <= top - inset || box.top >= bottom + inset) {
    close()
    return
  }

  element.style.setProperty('--app-dropdown-available-width', `${Math.max(1, right - left)}px`)
  const room = {
    top: Math.max(0, box.top - gap - top),
    bottom: Math.max(0, bottom - box.bottom - gap),
  }
  const opposite = props.side === 'top' ? 'bottom' : 'top'
  const side = room[props.side] >= element.scrollHeight || room[props.side] >= room[opposite]
    ? props.side : opposite
  const alignEnd = props.align === 'end'
  element.dataset.side = side
  element.style.maxHeight = `${room[side]}px`
  const x = alignEnd ? box.right - element.offsetWidth : box.left
  element.style.left = `${Math.max(left, Math.min(x, right - element.offsetWidth))}px`
  element.style.top = `${side === 'top' ? box.top - gap - element.offsetHeight : box.bottom + gap}px`
  element.style.transformOrigin = `${alignEnd ? 'right' : 'left'} ${side === 'top' ? 'bottom' : 'top'}`
}

function schedulePosition(event?: Event) {
  if (!open.value || frame || (event?.target instanceof Node && menu.value?.contains(event.target))) return
  frame = requestAnimationFrame(() => {
    frame = 0
    position()
  })
}

function outside(event: Event) {
  if (event.target instanceof Node && !anchor?.contains(event.target) && !menu.value?.contains(event.target)) close()
}

function startTracking(trigger: HTMLElement, element: HTMLElement, signal: AbortSignal) {
  document.addEventListener('pointerdown', outside, { capture: true, signal })
  document.addEventListener('focusin', outside, { signal })
  document.addEventListener('scroll', schedulePosition, { capture: true, passive: true, signal })
  window.addEventListener('resize', schedulePosition, { passive: true, signal })
  window.visualViewport?.addEventListener('resize', schedulePosition, { passive: true, signal })
  window.visualViewport?.addEventListener('scroll', schedulePosition, { passive: true, signal })
  const resize = new ResizeObserver(() => schedulePosition())
  resize.observe(trigger)
  resize.observe(element)
  // Table rows, drawers and the Copilot panel can scroll inside the window.
  const intersection = new IntersectionObserver(([entry]) => {
    if (!signal.aborted && !entry?.isIntersecting) close()
  })
  intersection.observe(trigger)
  signal.addEventListener('abort', () => {
    resize.disconnect()
    intersection.disconnect()
    cancelAnimationFrame(frame)
    frame = 0
  })
}

function close(restoreFocus = false) {
  if (!open.value) return
  open.value = false
  tracking?.abort()
  tracking = undefined
  menu.value?.classList.remove('is-open')
  if (restoreFocus) anchor?.focus({ preventScroll: true })
  emit('visible-change', false)
  if (matchMedia('(prefers-reduced-motion: reduce)').matches) rendered.value = false
  else hideTimer = setTimeout(() => { rendered.value = false }, motionDuration + 16)
}

function focusItem(edge?: 'first' | 'last') {
  const options = items()
  const selected = props.focusSelected && options.find(item => item.getAttribute('aria-checked') === 'true')
  const target = edge === 'last' ? options[options.length - 1] : edge === 'first' ? options[0] : selected || options[0]
  if (target) target.focus()
  else menu.value?.focus({ preventScroll: true })
}

async function show(trigger: HTMLElement, edge?: 'first' | 'last') {
  if (props.disabled) return
  anchor = trigger
  clearTimeout(hideTimer)
  const controller = new AbortController()
  tracking = controller
  open.value = true
  rendered.value = true
  const zIndex = nextZIndex()
  emit('visible-change', true)
  await nextTick()
  if (controller.signal.aborted || !menu.value) return
  const element = menu.value
  element.style.zIndex = String(zIndex)
  position()
  if (!open.value) return
  if (!element.hasAttribute('data-positioned')) {
    // Commit the measured closed pose before starting its directional transition.
    element.getBoundingClientRect()
    element.setAttribute('data-positioned', '')
    element.getBoundingClientRect()
  }
  element.classList.add('is-open')
  startTracking(trigger, element, controller.signal)
  focusItem(edge)
}

function triggerClick(event: MouseEvent) {
  event.stopPropagation()
  if (open.value) close(true)
  else if (event.currentTarget instanceof HTMLElement) void show(event.currentTarget)
}

function triggerKey(event: KeyboardEvent) {
  if (!['ArrowDown', 'ArrowUp'].includes(event.key) || props.disabled || !(event.currentTarget instanceof HTMLElement)) return
  event.preventDefault()
  event.stopPropagation()
  const edge = event.key === 'ArrowUp' ? 'last' : 'first'
  if (open.value) focusItem(edge)
  else void show(event.currentTarget, edge)
}

function menuKey(event: KeyboardEvent) {
  if (event.key === 'Escape' || event.key === 'Tab') {
    if (event.key === 'Escape') event.preventDefault()
    // Tab resumes from the actual trigger rather than at the end of the portal.
    close(true)
    return
  }
  if (!['Home', 'End', 'ArrowUp', 'ArrowDown'].includes(event.key)) return
  event.preventDefault()
  if (event.key === 'Home' || event.key === 'End') {
    focusItem(event.key === 'Home' ? 'first' : 'last')
    return
  }
  const options = items()
  if (!options.length) return
  const current = options.findIndex(item => item === document.activeElement)
  const next = event.key === 'ArrowUp'
    ? (current <= 0 ? options.length - 1 : current - 1)
    : (current + 1) % options.length
  options[next]?.focus()
}

function select(event: MouseEvent) {
  const item = event.target instanceof Element && event.target.closest<HTMLButtonElement>(itemSelector)
  if (!open.value || !item || item.disabled) return
  close(true)
  if (item.dataset.menuCommand !== undefined) emit('command', item.dataset.menuCommand)
}

watch(() => props.disabled, disabled => { if (disabled) close() })
onBeforeUnmount(() => {
  tracking?.abort()
  clearTimeout(hideTimer)
})
</script>

<template>
  <span class="app-dropdown" v-bind="$attrs">
    <slot name="trigger" :trigger="{
      id: triggerID,
      'aria-haspopup': 'menu' as const,
      'aria-expanded': open,
      'aria-controls': open ? menuID : undefined,
      'aria-disabled': disabled || undefined,
      onClick: triggerClick,
      onKeydown: triggerKey,
    }" />
    <Teleport to="body">
      <div
        v-if="rendered"
        :id="menuID"
        ref="menu"
        class="app-dropdown-menu"
        :class="{ 'app-dropdown-readable': keepTextVisible }"
        :style="{ '--app-dropdown-duration': `${motionDuration}ms` }"
        role="menu"
        :aria-label="label"
        :aria-labelledby="label ? undefined : triggerID"
        :inert="!open"
        tabindex="-1"
        @keydown.stop="menuKey"
        @click.capture="select"
      >
        <slot />
      </div>
    </Teleport>
  </span>
</template>

<style scoped>
.app-dropdown {
  display: inline-flex;
  vertical-align: middle;
}
.app-dropdown-menu {
  position: fixed;
  width: max-content;
  min-width: min(168px, var(--app-dropdown-available-width, 100vw));
  max-width: var(--app-dropdown-available-width, 100vw);
  overflow: auto;
  overscroll-behavior: contain;
  padding: 5px;
  border-radius: var(--oc-radius-dialog);
  background: var(--el-bg-color-overlay, var(--oc-surface));
  box-shadow: 0 8px 23px rgb(26 43 67 / 17%);
  color: var(--oc-text);
  opacity: 0;
  pointer-events: none;
  transform: translateY(var(--app-dropdown-slide, 0px)) scaleY(.965);
}
.app-dropdown-menu[data-side='bottom'] {
  --app-dropdown-slide: -5px;
}
.app-dropdown-menu[data-side='top'] {
  --app-dropdown-slide: 5px;
}
.app-dropdown-menu[data-positioned] {
  transition:
    transform var(--app-dropdown-duration) cubic-bezier(.38, 0, .62, 1),
    opacity var(--app-dropdown-duration) cubic-bezier(.38, 0, .62, 1);
}
.app-dropdown-menu.is-open {
  opacity: 1;
  pointer-events: auto;
  transform: translateY(0) scaleY(1);
}
.app-dropdown-readable {
  --personal-text-alpha: 100%;
}

@media (prefers-reduced-motion: reduce) {
  .app-dropdown-menu[data-positioned] {
    transition: none;
  }
}
</style>
