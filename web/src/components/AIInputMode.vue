<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, ref, watch } from 'vue'
import type { PopoverInstance } from 'element-plus'
import type { RunningInputMode } from '@/apis/ai'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  mode: RunningInputMode
  defaultMode?: RunningInputMode
  disabled?: boolean
  saveDisabled?: boolean
  saving?: boolean
}>()
const emit = defineEmits<{
  change: [mode: RunningInputMode]
  saveDefault: []
}>()
const options = [
  { mode: 'steer', get label() { return tr('ai.aiInputMode.yinDao') }, get description() { return tr('ai.aiInputMode.currentGongJuReturnHouBuChong') } },
  { mode: 'queue', get label() { return tr('ai.aiInputMode.paiDui') }, get description() { return tr('ai.aiInputMode.benLunJieShuHouZuoXiFaSong') } },
] as const
const label = computed(() => options.find(option => option.mode === props.mode)!.label)
const popover = ref<PopoverInstance>()
const trigger = ref<HTMLButtonElement>()
const menu = ref<HTMLElement>()
const open = ref(false)
const saveRequested = ref(false)
let keyboardOpening = false
let restoreFocus = false

function focusSelected() {
  menu.value?.querySelector<HTMLButtonElement>('[aria-checked="true"]')?.focus()
}

function opening() {
  open.value = true
  saveRequested.value = !!props.saving
}

function shown() {
  if (keyboardOpening) focusSelected()
  keyboardOpening = false
}

async function hidden() {
  if (restoreFocus) {
    await nextTick()
    trigger.value?.focus({ preventScroll: true })
  }
  restoreFocus = false
}

function select(mode: RunningInputMode) {
  if (props.disabled || props.saving) return
  emit('change', mode)
  restoreFocus = true
  popover.value?.hide()
}

function saveDefault() {
  if (props.disabled || props.saveDisabled || props.saving || props.mode === props.defaultMode) return
  saveRequested.value = true
  focusSelected()
  emit('saveDefault')
}

function triggerKey(event: KeyboardEvent) {
  if (event.key === 'Enter' || event.key === ' ') keyboardOpening = !open.value
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    event.preventDefault()
    if (open.value) focusSelected()
    else {
      keyboardOpening = true
      trigger.value?.click()
    }
  }
}

function menuKey(event: KeyboardEvent) {
  if (event.key === 'Escape' || event.key === 'Tab') {
    event.preventDefault()
    event.stopPropagation()
    restoreFocus = true
    popover.value?.hide()
    return
  }
  if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
  const buttons = Array.from(menu.value?.querySelectorAll<HTMLButtonElement>('button:not(:disabled)') ?? [])
  const current = buttons.indexOf(event.target as HTMLButtonElement)
  if (current < 0) return
  event.preventDefault()
  const index = event.key === 'Home' ? 0
    : event.key === 'End' ? buttons.length - 1
    : (current + (event.key === 'ArrowDown' ? 1 : -1) + buttons.length) % buttons.length
  buttons[index]?.focus()
}

watch(() => props.disabled, (disabled) => {
  if (disabled) popover.value?.hide()
})
</script>

<template>
  <el-popover
    ref="popover"
    placement="top-start"
    :width="300"
    :show-arrow="false"
    :disabled="disabled"
    trigger="click"
    role="group"
    popper-class="ai-input-mode-popover"
    @before-enter="opening"
    @after-enter="shown"
    @before-leave="open = false"
    @after-leave="hidden"
  >
    <template #reference>
      <button
        ref="trigger"
        type="button"
        class="input-mode-trigger"
        :disabled="disabled"
        :aria-label="tr('ai.aiInputMode.yunXingZhongXiaoXiFaSongFangShi', { label })"
        :title="label"
        aria-haspopup="menu"
        :aria-expanded="open"
        @keydown="triggerKey"
      >
        <svg class="input-mode-icon" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path v-if="mode === 'steer'" d="M5 20v-7a5 5 0 0 1 5-5h9 M14 3l5 5-5 5" />
          <path v-else d="M4 5h16 M4 10h16 M4 15h7 M16 13v8 M13 18l3 3 3-3" />
        </svg>
        <span class="input-mode-copy">{{ label }}</span>
        <AppIcon name="chevronDown" :size="13" class="input-mode-chevron" />
      </button>
    </template>
    <div ref="menu" role="menu" :aria-label="tr('ai.aiInputMode.yunXingZhongXiaoXiFaSongFangShi2')" @keydown="menuKey">
      <button
        v-for="option in options"
        :key="option.mode"
        class="input-mode-option"
        type="button"
        role="menuitemradio"
        :aria-checked="mode === option.mode"
        :aria-disabled="saving || undefined"
        @click="select(option.mode)"
      >
        <span>
          <span class="input-mode-label">{{ option.label }}<span v-if="defaultMode === option.mode" class="default-label" aria-live="polite">{{ tr('ai.aiInputMode.default') }}</span></span>
          <span class="input-mode-description">{{ option.description }}</span>
        </span>
        <AppIcon v-if="mode === option.mode" name="check" :size="17" />
      </button>
      <button
        v-if="mode !== defaultMode || saveRequested"
        class="save-input-default"
        type="button"
        role="menuitem"
        :disabled="saveDisabled || saving || mode === defaultMode"
        @click="saveDefault"
      >{{ saving ? tr('ai.aiInputMode.saveZhong') : tr('ai.aiInputMode.jiangSheWeiDefault', { label }) }}</button>
    </div>
  </el-popover>
</template>

<style scoped>
.input-mode-trigger {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 5px 8px;
  border: 0;
  border-radius: 16px;
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}
.input-mode-trigger:hover,
.input-mode-trigger[aria-expanded='true'] {
  background: var(--oc-hover);
}
.input-mode-trigger:disabled {
  opacity: 0.5;
  cursor: default;
}
.input-mode-option {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  width: 100%;
  padding: 10px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--oc-text);
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.input-mode-option:hover,
.input-mode-option:focus-visible {
  background: var(--oc-hover);
}
.input-mode-label,
.input-mode-description {
  display: block;
  line-height: 1.6;
}
.input-mode-label {
  font-size: 13px;
}
.input-mode-description,
.default-label {
  color: var(--oc-muted);
  font-size: 12px;
}
.default-label {
  margin-left: 8px;
}
.save-input-default {
  width: 100%;
  margin-top: 5px;
  padding: 9px 10px;
  border: 0;
  border-top: 1px solid var(--oc-border);
  background: transparent;
  color: var(--oc-primary);
  font: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}
.save-input-default:disabled {
  color: var(--oc-muted);
  cursor: default;
}
</style>

<style>
.ai-input-mode-popover.el-popover.el-popper {
  max-width: calc(100vw - 24px);
  padding: 7px;
  border-color: var(--oc-border);
  border-radius: 12px;
  background: var(--oc-surface);
}
</style>
