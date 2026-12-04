<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, ref } from 'vue'
import { ElDialog } from 'element-plus'
import AppIcon from './AppIcon.vue'

const props = withDefaults(defineProps<{
  modelValue: boolean
  title: string
  message?: string
  confirmText?: string
  cancelText?: string
  showCancel?: boolean
  icon?: string
  confirmDisabled?: boolean
  confirmIcon?: string
  tone?: 'primary' | 'danger'
  width?: string
  busy?: boolean
  closeOnClickModal?: boolean
}>(), {
  message: '',
  showCancel: true,
  icon: '',
  confirmIcon: '',
  tone: 'primary',
  width: '460px',
  busy: false,
  closeOnClickModal: true,
})
const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  confirm: []
  cancel: []
  closed: []
}>()
const content = ref<HTMLElement>()
const cancelButton = ref<HTMLButtonElement>()
const confirmButton = ref<HTMLButtonElement>()

function cancel() {
  if (props.busy) return
  emit('update:modelValue', false)
  emit('cancel')
}

async function focusInitial() {
  await nextTick()
  const target = content.value?.querySelector<HTMLElement>('[autofocus]') ?? cancelButton.value ?? confirmButton.value
  target?.focus({ preventScroll: true })
}
</script>

<template>
  <ElDialog
    :model-value="modelValue"
    :title="title"
    :width="width"
    class="oc-confirm-dialog"
    modal-class="oc-confirm-overlay"
    align-center
    append-to-body
    :show-close="false"
    :close-on-click-modal="closeOnClickModal && !busy"
    :close-on-press-escape="!busy"
    :before-close="cancel"
    @opened="focusInitial"
    @closed="emit('closed')"
  >
    <template #header="{ titleId }">
      <h2 :id="titleId" class="confirm-title">
        <slot name="icon"><AppIcon v-if="icon" :name="icon" :size="25" /></slot>
        {{ title }}
      </h2>
    </template>
    <div ref="content" class="confirm-content">
      <p v-if="message" class="confirm-message">{{ message }}</p>
      <slot />
    </div>
    <template #footer>
      <div class="confirm-actions">
        <slot name="footer" :cancel="cancel" :confirm="() => !busy && emit('confirm')">
          <slot name="selection-count" />
          <button v-if="showCancel" ref="cancelButton" type="button" class="confirm-cancel" :disabled="busy" @click="cancel">
            {{ cancelText ?? tr('common.confirmDialog.cancel') }}
          </button>
          <button ref="confirmButton" type="button" class="confirm-submit" :class="tone" :aria-busy="busy" :disabled="busy || confirmDisabled" @click="emit('confirm')">
            <span class="confirm-label" :aria-hidden="busy">
              <AppIcon v-if="confirmIcon" :name="confirmIcon" :size="18" />
              {{ confirmText ?? tr('common.confirmDialog.confirm') }}
            </span>
            <span v-if="busy" class="confirm-working">{{ tr('common.confirmDialog.processing') }}</span>
          </button>
        </slot>
      </div>
    </template>
  </ElDialog>
</template>

<style>
.oc-confirm-dialog.el-dialog {
  --confirm-panel: #fff;
  --confirm-text: #25272c;
  --confirm-muted: #72757c;
  --confirm-border: #d8d8da;
  --confirm-surface: #f3f3f4;
  --confirm-divider: #e1e1e3;
  --confirm-primary: #326bc0;
  --confirm-primary-bg: #edf3fc;
  --confirm-primary-hover: #dfeafa;
  --confirm-danger: var(--oc-danger-ink);
  display: flex;
  flex-direction: column;
  max-width: calc(100vw - 32px);
  max-height: calc(100dvh - 32px);
  margin: auto;
  padding: 28px;
  border: 1px solid var(--confirm-border);
  border-radius: 25px;
  background: var(--confirm-panel);
  color: var(--confirm-text);
  box-shadow: 0 20px 70px rgb(0 0 0 / 16%);
}
.oc-confirm-dialog .el-dialog__header {
  padding: 0;
  margin: 0 0 18px;
}
.oc-confirm-dialog .el-dialog__body {
  min-height: 0;
  padding: 0;
  overflow-y: auto;
  color: inherit;
}
.oc-confirm-dialog .el-dialog__footer {
  padding: 0;
  margin-top: 24px;
}
.oc-confirm-overlay {
  background: rgb(0 0 0 / 20%);
}
html.workspace-theme .oc-confirm-dialog {
  --confirm-panel: #202020;
  --confirm-text: #e9e9eb;
  --confirm-muted: #b0b0b8;
  --confirm-border: #3d3d42;
  --confirm-surface: #2b2b2e;
  --confirm-divider: #3a3a3e;
  --confirm-primary: #b9d4ff;
  --confirm-primary-bg: #283e5b;
  --confirm-primary-hover: #314d71;
}
html.workspace-theme .oc-confirm-overlay {
  background: rgb(0 0 0 / 55%);
}
@media (max-width: 600px) {
  .oc-confirm-dialog.el-dialog {
    padding: 22px;
    border-radius: 22px;
  }
}
</style>

<style scoped>
.confirm-title {
  display: flex;
  align-items: center;
  gap: 12px;
  margin: 0;
  font-size: 22px;
  font-weight: 650;
  line-height: 1.4;
  overflow-wrap: anywhere;
}
.confirm-title :deep(svg) {
  flex-shrink: 0;
}
.confirm-content {
  color: var(--confirm-muted);
  font-size: 14px;
  line-height: 1.7;
  overflow-wrap: anywhere;
}
.confirm-message {
  margin: 0;
  white-space: pre-wrap;
}
.confirm-actions {
  display: flex;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 12px;
}
.confirm-actions button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 7px;
  min-height: 42px;
  padding: 10px 23px;
  border: 0;
  border-radius: 24px;
  font-size: 14px;
  font-weight: 600;
  cursor: pointer;
}
.confirm-actions button:disabled {
  opacity: 0.5;
  cursor: default;
}
.confirm-cancel {
  min-width: 88px;
  background: var(--oc-button-bg);
  color: var(--confirm-text);
}
.confirm-cancel:hover:not(:disabled) {
  background: var(--oc-button-hover-bg);
}
.confirm-submit {
  position: relative;
  min-inline-size: 4em;
}
.confirm-label {
  display: inline-flex;
  align-items: center;
  gap: 7px;
}
.confirm-submit[aria-busy="true"] .confirm-label {
  visibility: hidden;
}
.confirm-working {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  white-space: nowrap;
}
.confirm-submit.primary {
  background: var(--confirm-primary-bg);
  color: var(--confirm-primary);
}
.confirm-submit.primary:hover:not(:disabled) {
  background: var(--confirm-primary-hover);
}
.confirm-submit.danger {
  background: var(--oc-danger-bg);
  color: var(--confirm-danger);
}
.confirm-submit.danger:hover:not(:disabled) {
  background: var(--oc-danger-hover-bg);
}
@media (max-width: 600px) {
  .confirm-title {
    gap: 9px;
    font-size: 20px;
  }
}
</style>
