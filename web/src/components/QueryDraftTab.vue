<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, onMounted, ref, useId, watch } from 'vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ title: string; current: boolean; chosen: boolean; first: boolean; last: boolean }>()
const emit = defineEmits<{ select: [keyboard: boolean]; rename: []; move: [delta: number]; close: [keyboard: boolean]; remove: [keyboard: boolean] }>()
const menu = ref<HTMLElement>()
const menuId = useId()
const expanded = ref(false)
let trigger: HTMLElement | undefined
const label = ref<HTMLButtonElement>()
async function revealCurrent() {
  await nextTick()
  const item = label.value?.parentElement
  const strip = item?.closest<HTMLElement>('.query-drafts')
  if (!props.current || !item || !strip) return
  const tab = item.getBoundingClientRect()
  const bounds = strip.getBoundingClientRect()
  if (tab.right > bounds.right) strip.scrollLeft += tab.right - bounds.right
  else if (tab.left < bounds.left) strip.scrollLeft += tab.left - bounds.left
}
onMounted(revealCurrent)
watch(() => [props.current, props.title], revealCurrent)

function dismiss() {
  menu.value?.hidePopover()
}

function returnToTab() {
  dismiss()
  trigger?.focus({ preventScroll: true })
}

function fitMenu(preferred: number, flipped: number, size: number, start: number, end: number) {
  const position = preferred + size <= end ? preferred : flipped
  return Math.max(start, Math.min(position, end - size))
}

function showMenu(invoker: HTMLElement, pointer?: MouseEvent) {
  const panel = menu.value
  if (!panel) return
  trigger = invoker
  const anchor = invoker.getBoundingClientRect()
  const x = pointer?.clientX ?? anchor.left
  const y = pointer?.clientY ?? anchor.bottom
  const gap = 4
  const margin = 6
  const viewport = window.visualViewport
  const viewportX = viewport?.offsetLeft ?? 0
  const viewportY = viewport?.offsetTop ?? 0
  const viewportWidth = viewport?.width ?? document.documentElement.clientWidth
  const viewportHeight = viewport?.height ?? document.documentElement.clientHeight
  panel.style.maxWidth = (viewportWidth - 2 * margin) + 'px'
  panel.style.maxHeight = (viewportHeight - 2 * margin) + 'px'

  panel.showPopover()
  const { width, height } = panel.getBoundingClientRect()
  const left = pointer ? x + gap : x
  const flippedLeft = pointer ? x - width - gap : anchor.right - width
  const above = (pointer ? y : anchor.top) - height - gap
  panel.style.left = fitMenu(left, flippedLeft, width, viewportX + margin, viewportX + viewportWidth - margin) + 'px'
  panel.style.top = fitMenu(y + gap, above, height, viewportY + margin, viewportY + viewportHeight - margin) + 'px'
  const focus = pointer ? panel : panel.querySelector<HTMLElement>('[role="menuitem"]:not(:disabled)')
  focus?.focus({ preventScroll: true })
}

function onContextMenu(event: MouseEvent) {
  const invoker = (event.target as Element).closest('button') ?? label.value
  if (invoker) showMenu(invoker, event.button === 2 || event.clientX || event.clientY ? event : undefined)
}

function onTabKey(event: KeyboardEvent) {
  if (event.key === 'ContextMenu' || (event.key === 'F10' && event.shiftKey)) {
    event.preventDefault()
    showMenu(event.target as HTMLElement)
  }
}

function onMenuKey(event: KeyboardEvent) {
  if (event.key === 'Escape' || event.key === 'Tab') {
    if (event.key === 'Escape') event.preventDefault()
    event.stopPropagation()
    returnToTab()
    return
  }
  const items = Array.from(menu.value!.querySelectorAll<HTMLButtonElement>('button:not(:disabled)'))
  const index = items.indexOf(document.activeElement as HTMLButtonElement)
  let next: number
  switch (event.key) {
    case 'Home': next = 0; break
    case 'End': next = items.length - 1; break
    case 'ArrowDown': next = (index + 1) % items.length; break
    case 'ArrowUp': next = index <= 0 ? items.length - 1 : index - 1; break
    default: return
  }
  event.preventDefault()
  event.stopPropagation()
  items[next]?.focus()
}

function onFocusOut(event: FocusEvent) {
  if (event.relatedTarget instanceof Node && !menu.value?.contains(event.relatedTarget)) dismiss()
}

function onToggle() {
  expanded.value = menu.value?.matches(':popover-open') ?? false
}

watch(expanded, (open, _, cleanup) => {
  if (!open) return
  function dismissOnScroll(event: Event) {
    if (event.target instanceof Node && !menu.value?.contains(event.target)) dismiss()
  }
  window.addEventListener('resize', dismiss)
  document.addEventListener('scroll', dismissOnScroll, true)
  cleanup(() => {
    window.removeEventListener('resize', dismiss)
    document.removeEventListener('scroll', dismissOnScroll, true)
  })
})
</script>

<template>
  <div class="draft-item" :class="{ chosen }" @contextmenu.prevent="onContextMenu" @keydown="onTabKey">
    <button ref="label" type="button" class="draft-title" :aria-pressed="chosen" :title="title"
      aria-haspopup="menu" :aria-controls="menuId" :aria-expanded="expanded"
      @click="emit('select', $event.detail === 0)" @dblclick="emit('rename')">{{ title }}</button>
    <button v-if="current" type="button" class="draft-menu" :aria-label="tr('database.queryDraftTab.menuFor', { title })"
      aria-haspopup="menu" :popovertarget="menuId" :aria-expanded="expanded"
      @click.prevent="expanded ? dismiss() : showMenu($event.currentTarget as HTMLElement)">
      <AppIcon name="chevronDown" :size="13" />
    </button>
  </div>
  <div :id="menuId" ref="menu" popover="auto" class="draft-context-menu" role="menu"
    :aria-label="tr('database.queryDraftTab.menuFor', { title })" tabindex="-1" @toggle="onToggle" @keydown="onMenuKey"
    @focusout="onFocusOut">
    <button type="button" role="menuitem" tabindex="-1" @click="returnToTab(); emit('rename')">
      <AppIcon name="edit" :size="15" />{{ tr('database.queryDraftTab.zhongMingMing') }}
    </button>
    <button type="button" role="menuitem" tabindex="-1" :disabled="first" @click="returnToTab(); emit('move', -1)">
      <AppIcon name="arrowLeft" :size="15" />{{ tr('database.queryDraftTab.xiangZuoYiDong') }}
    </button>
    <button type="button" role="menuitem" tabindex="-1" :disabled="last" @click="returnToTab(); emit('move', 1)">
      <AppIcon name="arrowRight" :size="15" />{{ tr('database.queryDraftTab.xiangYouYiDong') }}
    </button>
    <div role="separator" class="menu-separator" />
    <button type="button" role="menuitem" tabindex="-1" @click="returnToTab(); emit('close', $event.detail === 0)">
      <AppIcon name="close" :size="15" />{{ tr('database.queryDraftTab.guanBiBiaoQian') }}
    </button>
    <button type="button" role="menuitem" class="oc-action-danger" tabindex="-1" @click="returnToTab(); emit('remove', $event.detail === 0)">
      <AppIcon name="trash" :size="15" />{{ tr('database.queryDraftTab.deleteSavedQuery') }}
    </button>
  </div>
</template>

<style scoped>
.draft-item {
  --draft-menu-width: 23px;
  display: grid;
  grid-template-columns: auto var(--draft-menu-width);
  align-items: center;
  flex: none;
  color: var(--oc-secondary);
  border-radius: var(--oc-radius-control);
}
.draft-item.chosen {
  color: var(--oc-text);
  background: var(--oc-hover);
}
.draft-item button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 30px;
  padding: 0 10px;
  background: transparent;
  border: 0;
  border-radius: inherit;
  color: inherit;
  font: inherit;
  cursor: pointer;
}
.draft-item .draft-title {
  display: block;
  max-width: 14em;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.draft-item .draft-menu { padding: 0; }
.draft-item button:hover { background: var(--oc-hover); }
.draft-item button:focus-visible { outline: 2px solid var(--oc-primary); outline-offset: -2px; }
@media (max-width: 900px) {
  .draft-item { --draft-menu-width: 36px; }
  .draft-item button { min-height: 44px; }
  .draft-item .draft-title { max-width: 9em; }
}

.draft-context-menu {
  position: fixed;
  inset: auto;
  box-sizing: border-box;
  width: 176px;
  max-width: calc(100vw - 12px);
  max-height: calc(100dvh - 12px);
  overflow: auto;
  margin: 0;
  padding: 4px;
  border: 1px solid var(--el-border-color-light, var(--oc-border));
  border-radius: var(--oc-radius-control);
  outline: none;
  background: var(--el-bg-color-overlay, var(--oc-surface));
  color: var(--oc-text);
  box-shadow: 0 6px 22px rgb(0 0 0 / 24%);
}
.draft-context-menu button {
  display: flex;
  align-items: center;
  gap: 9px;
  width: 100%;
  min-height: 32px;
  padding: 5px 9px;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  font: inherit;
  font-size: 13px;
  text-align: left;
  cursor: pointer;
}
.draft-context-menu button:not(.oc-action-danger) {
  color: inherit;
}
.draft-context-menu button:not(.oc-action-danger):hover:enabled,
.draft-context-menu button:not(.oc-action-danger):focus-visible {
  background: var(--oc-selected);
}
.draft-context-menu button:focus-visible {
  outline: 1px solid var(--oc-primary);
  outline-offset: -1px;
}
.draft-context-menu button:disabled { color: var(--oc-muted); opacity: 0.6; cursor: default; }
.menu-separator { height: 1px; margin: 4px; background: var(--oc-border); }
@media (pointer: coarse) {
  .draft-context-menu button { min-height: 44px; }
}
</style>
