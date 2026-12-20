<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import ConfirmDialog from './ConfirmDialog.vue'
import { activeDialog, dialogVisible, dialogClosed, disposeDialogs, finishDialog } from '@/utils/dialogs'

const checked = ref(false)
const input = ref('')
const error = ref('')
const copied = ref('')
const inputElement = ref<HTMLInputElement>()
watch(activeDialog, (current) => {
  checked.value = false
  input.value = current?.options.inputValue ?? ''
  error.value = ''
  copied.value = ''
}, { immediate: true })

async function copyFingerprint(value: string, label: string) {
  const current = activeDialog.value
  try {
    await navigator.clipboard.writeText(value)
    if (current === activeDialog.value) copied.value = tr('assets.confirmationHost.yiCopy', { label })
  } catch {
    if (current === activeDialog.value) copied.value = tr('assets.confirmationHost.qingXuanZhongWanZhengZhiWenBingCopy')
  }
}

async function confirm() {
  const current = activeDialog.value
  if (!current || current.settled) return
  if (current.kind === 'prompt') {
    const { inputValidator, inputPattern, inputErrorMessage } = current.options
    const validation = inputValidator?.(input.value) ?? true
    const patternValid = !inputPattern || inputPattern.test(input.value)
    if (validation !== true || !patternValid) {
      error.value = typeof validation === 'string' ? validation : inputErrorMessage ?? tr('assets.confirmationHost.enterYouXiaoContent')
      await nextTick()
      inputElement.value?.focus()
      return
    }
  }
  finishDialog(true, current.options.checkbox && checked.value ? 'checked' : input.value)
}

onBeforeUnmount(disposeDialogs)
</script>

<template>
  <ConfirmDialog
    v-if="activeDialog"
    :key="activeDialog.key"
    :model-value="dialogVisible"
    :title="activeDialog.title"
    :message="activeDialog.message"
    :confirm-text="checked && activeDialog.options.checkbox ? activeDialog.options.checkbox.confirmText
      : activeDialog.options.confirmButtonText ?? (activeDialog.kind === 'alert' ? tr('assets.confirmationHost.dismiss') : tr('assets.confirmationHost.confirm'))"
    :show-cancel="activeDialog.kind !== 'alert'"
    :cancel-text="activeDialog.options.cancelButtonText ?? tr('assets.confirmationHost.cancel')"
    :tone="activeDialog.options.tone"
    :icon="activeDialog.options.icon"
    :confirm-icon="activeDialog.options.confirmIcon"
    :close-on-click-modal="activeDialog.options.closeOnClickModal ?? true"
    @confirm="confirm"
    @cancel="finishDialog(false)"
    @closed="dialogClosed"
  >
    <div v-if="activeDialog.options.identity" class="identity-review">
      <p v-if="activeDialog.options.identity.algorithm">{{ activeDialog.options.identity.algorithm }}</p>
      <dl>
        <div v-for="[label, fingerprint] in [[tr('assets.confirmationHost.yuanZhiWen'), activeDialog.options.identity.previous], [tr('assets.confirmationHost.xinZhiWen'), activeDialog.options.identity.observed]]" :key="label">
          <dt>
            {{ label }}
            <button v-if="fingerprint" type="button" :aria-label="tr('assets.confirmationHost.copy', { label })" @click="copyFingerprint(fingerprint!, label!)">{{ tr('assets.confirmationHost.copy2') }}</button>
          </dt>
          <dd><code>{{ fingerprint || tr('assets.confirmationHost.notYetJiLu') }}</code></dd>
        </div>
      </dl>
      <p>{{ tr('assets.confirmationHost.qingTongGuoKeXinQuXinZhiWen') }}</p>
      <p v-if="copied" role="status">{{ copied }}</p>
    </div>
    <div v-if="activeDialog.options.checkbox" class="confirm-option">
      <el-checkbox v-model="checked">{{ activeDialog.options.checkbox.label }}</el-checkbox>
      <p v-if="checked" role="alert">{{ activeDialog.options.checkbox.warning }}</p>
    </div>
    <form v-if="activeDialog.kind === 'prompt'" class="confirm-prompt" @submit.prevent="confirm">
      <input
        ref="inputElement"
        v-model="input"
        :aria-label="activeDialog.message"
        :aria-invalid="!!error"
        :aria-describedby="error ? 'dialog-input-error' : undefined"
        autofocus
        @input="error = ''"
      />
      <p v-if="error" id="dialog-input-error" role="alert">{{ error }}</p>
    </form>
  </ConfirmDialog>
</template>

<style scoped>
.confirm-option {
  margin-top: 14px;
}

.confirm-option .el-checkbox {
  white-space: normal;
  height: auto;
  align-items: flex-start;
}

.confirm-option :deep(.el-checkbox__label) {
  line-height: 1.4;
}

.confirm-option :deep(.el-checkbox__input) {
  margin-top: 3px;
}

.confirm-option p {
  color: var(--confirm-danger);
  white-space: pre-line;
  margin: 8px 0 0;
}

.confirm-prompt {
  margin-top: 16px;
}
.confirm-prompt input {
  width: 100%;
  padding: 10px 12px;
  border: 1px solid var(--confirm-border);
  border-radius: 10px;
  background: var(--confirm-panel);
  color: var(--confirm-text);
  font-size: 14px;
  line-height: 1.6;
}
.confirm-prompt input:focus-visible {
  border-color: var(--oc-primary);
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}
.confirm-prompt p {
  margin: 8px 0 0;
  color: var(--confirm-danger);
  font-size: 12px;
}
.identity-review dl {
  display: grid;
  gap: 12px;
}
.identity-review dt {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.identity-review dd {
  margin: 0;
  padding: 8px;
  border: 1px solid var(--confirm-border);
  border-radius: 4px;
}
.identity-review code {
  overflow-wrap: anywhere;
  user-select: all;
}
.identity-review button {
  min-height: 36px;
  border: 0;
  background: transparent;
  color: var(--oc-primary);
  cursor: pointer;
}
@media (max-width: 650px) {
  .identity-review button { min-height: 44px; }
}
</style>
