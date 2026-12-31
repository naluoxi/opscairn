<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, ref, watch } from 'vue'
import type { PopoverInstance } from 'element-plus'
import type { ExecutionMode } from '@/apis/ai'
import AppIcon from './AppIcon.vue'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{
  mode: ExecutionMode
  nextTurn?: boolean
  disabled?: boolean
}>()
const emit = defineEmits<{ change: [mode: ExecutionMode] }>()
const options = [
  { mode: 'request', get label() { return tr('ai.aiExecutionMode.requestPiZhun') }, get description() { return tr('ai.aiExecutionMode.executeMingLingHuoBianGengYouNiConfirm') }, icon: 'hand' },
  { mode: 'review', get label() { return tr('ai.aiExecutionMode.bangWoPiZhun') }, get description() { return tr('ai.aiExecutionMode.duLiModelShenChaGaoYouNiConfirm') }, icon: 'shieldTerminal' },
  { mode: 'full', get label() { return tr('ai.aiExecutionMode.wanQuanFangWenPermission') }, get description() { return tr('ai.aiExecutionMode.grantFanWeiNeiZhiJieExecute') }, icon: 'shieldAlert' },
] as const
const selected = computed(() => options.find(option => option.mode === props.mode)!)
const popover = ref<PopoverInstance>()
const trigger = ref<HTMLButtonElement>()
const menu = ref<HTMLElement>()
const fullVisible = ref(false)
const opened = ref(false)
let keyboardOpening = false
let fullPending = false
let restoreFocus = false

function focusSelected() {
  menu.value?.querySelector<HTMLButtonElement>('[aria-checked="true"]')?.focus()
}

function shown() {
  if (keyboardOpening) focusSelected()
  keyboardOpening = false
}

function hidden() {
  if (fullPending && !props.disabled) {
    fullPending = false
    fullVisible.value = true
  } else if (restoreFocus) {
    trigger.value?.focus({ preventScroll: true })
  }
  restoreFocus = false
}

function select(mode: ExecutionMode) {
  if (props.disabled) return
  fullPending = mode === 'full' && props.mode !== 'full'
  restoreFocus = !fullPending
  popover.value?.hide()
  if (!fullPending && mode !== props.mode) emit('change', mode)
}

function confirmFull() {
  if (props.disabled) return
  fullVisible.value = false
  emit('change', 'full')
}

function triggerKey(event: KeyboardEvent) {
  if (event.key === 'Enter' || event.key === ' ') keyboardOpening = !opened.value
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    event.preventDefault()
    if (opened.value) focusSelected()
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
  const buttons = Array.from(menu.value?.querySelectorAll<HTMLButtonElement>('button') ?? [])
  const current = buttons.indexOf(event.target as HTMLButtonElement)
  if (current < 0) return
  event.preventDefault()
  event.stopPropagation()
  const index = event.key === 'Home' ? 0
    : event.key === 'End' ? buttons.length - 1
    : (current + (event.key === 'ArrowDown' ? 1 : -1) + buttons.length) % buttons.length
  buttons[index]?.focus()
}

async function dialogClosed() {
  await nextTick()
  trigger.value?.focus({ preventScroll: true })
}

watch(() => props.disabled, (disabled) => {
  if (!disabled) return
  fullPending = false
  popover.value?.hide()
  fullVisible.value = false
})
</script>

<template>
  <el-popover
    ref="popover"
    placement="top-start"
    :width="390"
    :show-arrow="false"
    :disabled="disabled"
    trigger="click"
    role="dialog"
    :aria-label="tr('ai.aiExecutionMode.executePermissionChoose')"
    popper-class="ai-permission-popover"
    @before-enter="opened = true"
    @after-enter="shown"
    @before-leave="opened = false"
    @after-leave="hidden"
  >
    <template #reference>
      <button
        ref="trigger"
        type="button"
        class="execution-mode"
        :class="{ full: mode === 'full' }"
        :disabled="disabled"
        :aria-label="tr('ai.aiExecutionMode.executePermission', { label: selected.label, description: nextTurn ? tr('ai.aiExecutionMode.xiaLunShengXiao') : '' })"
        :title="`${selected.label}${nextTurn ? tr('ai.aiExecutionMode.xiaLunShengXiao2') : ''}`"
        aria-haspopup="menu"
        :aria-expanded="opened"
        @keydown="triggerKey"
      >
        <AppIcon :name="selected.icon" :size="16" />
        <span class="execution-mode-copy">
          <span v-for="option in options" :key="option.mode" :aria-hidden="option.mode !== mode">{{ option.label }}</span>
        </span>
        <span v-if="nextTurn" class="mode-timing">{{ tr('ai.aiExecutionMode.xiaLunShengXiao3') }}</span>
        <AppIcon name="chevronDown" :size="13" class="execution-mode-chevron" />
      </button>
    </template>
    <div class="permission-heading">{{ tr('ai.aiExecutionMode.ruHePiZhunOpscairnDeAction') }}</div>
    <div ref="menu" role="menu" :aria-label="tr('ai.aiExecutionMode.executePermission2')" @keydown="menuKey">
      <button
        v-for="option in options"
        :key="option.mode"
        type="button"
        role="menuitemradio"
        class="permission-option"
        :class="{ full: option.mode === 'full' }"
        :aria-checked="mode === option.mode"
        @click="select(option.mode)"
      >
        <AppIcon :name="option.icon" :size="23" class="permission-icon" />
        <span class="permission-copy">
          <span class="permission-label">{{ option.label }}</span>
          <span class="permission-description">{{ option.description }}</span>
        </span>
        <AppIcon v-if="mode === option.mode" name="check" :size="19" class="permission-check" />
      </button>
    </div>
  </el-popover>

  <ConfirmDialog
    v-model="fullVisible"
    :title="tr('ai.aiExecutionMode.kaiQiWanQuanFangWenPermission')"
    width="600px"
    :confirm-text="tr('ai.aiExecutionMode.kaiQiWanQuanFangWen')"
    icon="warning"
    confirm-icon="warning"
    tone="danger"
    :close-on-click-modal="false"
    @confirm="confirmFull"
    @closed="dialogClosed"
  >
    <p id="full-access-description" class="full-access-intro">
      {{ tr('ai.aiExecutionMode.aiJiangAnMuBiaoZhangYouNiConfirm') }}
    </p>
    <div class="full-access-capabilities">
      <div class="capability">
        <AppIcon name="folder" :size="25" class="capability-folder" />
        <div>
          <strong>{{ tr('ai.aiExecutionMode.fileYuDirectory') }}</strong>
          <p>{{ tr('ai.aiExecutionMode.readChuangJianEditHuoDeleteFileYuDirectory') }}</p>
        </div>
      </div>
      <div class="capability">
        <AppIcon name="terminal" :size="25" class="capability-terminal" />
        <div>
          <strong>{{ tr('ai.aiExecutionMode.shellMingLing') }}</strong>
          <p>{{ tr('ai.aiExecutionMode.yunXingMingLingAnZhuangGaiSystemConfig') }}</p>
        </div>
      </div>
      <div class="capability">
        <AppIcon name="database" :size="25" class="capability-database" />
        <div>
          <strong>{{ tr('ai.aiExecutionMode.databaseAction') }}</strong>
          <p>{{ tr('ai.aiExecutionMode.queryHeEditShuJuJieJiDatabaseConfig') }}</p>
        </div>
      </div>
    </div>
    <p id="full-access-warning" class="full-access-warning">
      {{ tr('ai.aiExecutionMode.baoKuoDeleteShuJuFormatCiQieHuan') }}
    </p>
  </ConfirmDialog>
</template>

<style scoped>
.execution-mode {
  display: inline-flex;
  align-items: center;
  min-height: 28px;
  gap: 6px;
  padding: 5px 8px;
  border: 0;
  border-radius: 16px;
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}
/* Stack the localized labels so loading and mode changes keep the same footprint. */
.execution-mode-copy {
  display: grid;
  white-space: nowrap;
  text-align: start;
}
.execution-mode-copy > span {
  grid-area: 1 / 1;
}
.execution-mode-copy > [aria-hidden="true"] {
  visibility: hidden;
}
.execution-mode:hover,
.execution-mode[aria-expanded='true'] {
  background: var(--oc-hover);
}
.execution-mode.full {
  color: #e25822;
}
.mode-timing {
  color: var(--oc-muted);
  font-size: 11px;
  white-space: nowrap;
}
.execution-mode:disabled {
  opacity: 0.5;
  cursor: default;
}
.permission-heading {
  padding: 8px 12px 9px;
  color: #777b83;
  font-size: 12px;
  line-height: 1.5;
}
.permission-option {
  display: grid;
  grid-template-columns: 25px minmax(0, 1fr) 19px;
  align-items: center;
  gap: 11px;
  width: 100%;
  padding: 10px 12px;
  border: 0;
  border-radius: 12px;
  background: transparent;
  color: #25272c;
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.permission-option:hover,
.permission-option:focus-visible {
  background: #f5f5f6;
}
.permission-option:focus-visible {
  outline-offset: -2px;
}
.permission-icon {
  color: #60636a;
}
.permission-copy {
  display: grid;
  gap: 2px;
}
.permission-label {
  font-size: 14px;
  font-weight: 600;
  line-height: 1.5;
}
.permission-description {
  color: #777b83;
  font-size: 12px;
  line-height: 1.5;
}
.permission-option.full,
.permission-option.full .permission-icon,
.permission-option.full .permission-description {
  color: #e25822;
}
.permission-check {
  justify-self: end;
}
.full-access-intro,
.full-access-warning {
  margin: 0;
  color: var(--confirm-muted);
  font-size: 14px;
  line-height: 1.7;
}
.full-access-capabilities {
  margin: 20px 0;
  padding: 4px 20px;
  border-radius: 20px;
  background: var(--confirm-surface);
}
.capability {
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 16px 2px;
}
.capability + .capability {
  border-top: 1px solid var(--confirm-divider);
}
.capability strong {
  color: var(--confirm-text);
  font-size: 15px;
  font-weight: 600;
  line-height: 1.5;
}
.capability p {
  margin: 2px 0 0;
  color: var(--confirm-muted);
  font-size: 13px;
  line-height: 1.6;
}
.capability-folder {
  color: #359af1;
}
.capability-terminal {
  color: #55575c;
}
.capability-database {
  color: #8c69d4;
}
@media (max-width: 600px) {
  .full-access-capabilities {
    padding: 2px 14px;
  }
  .capability {
    gap: 12px;
  }
}
</style>

<style>
.ai-permission-popover.el-popover.el-popper {
  max-width: calc(100vw - 24px);
  padding: 9px;
  border: 1px solid #dedee1;
  border-radius: 22px;
  background: #fff;
  box-shadow: 0 10px 32px rgb(0 0 0 / 10%);
}
</style>
