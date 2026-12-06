<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import type { InputInstance } from 'element-plus'
import { passkeyError, type Proof } from '@/apis/security'
import { tr } from '@/i18n'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  open: boolean
  primary: 'passkey' | 'totp' | 'password'
  verifyPasskey: (signal: AbortSignal) => Promise<void>
  busy: boolean
  error: string
  confirmLabel?: string
}>()
const emit = defineEmits<{ close: []; submit: [proof: Proof]; clearError: [] }>()
const method = ref(props.primary)
const value = ref('')
const input = ref<InputInstance>()
const signError = ref('')
let attempt: AbortController | undefined
let opened = false

const icons = { passkey: 'key', totp: 'phoneCode', password: 'lock' }
const labels = {
  passkey: 'account.loginView.shiYongPasskeyVerify',
  totp: 'account.loginView.totpVerifyMa',
  password: 'account.accountSecurityView.currentMiMa',
} as const
const hints = {
  passkey: 'account.verification.passkeyHint',
  totp: 'account.verification.totpHint',
  password: 'account.verification.passwordHint',
} as const
const valid = computed(() => method.value === 'totp' ? /^\d{6}$/.test(value.value) : !!value.value)

function abortPasskey() {
  attempt?.abort()
  attempt = undefined
}

async function sign() {
  if (!props.open || props.busy || attempt || method.value !== 'passkey') return
  const current = new AbortController()
  attempt = current
  signError.value = ''
  emit('clearError')
  try {
    await props.verifyPasskey(current.signal)
  } catch (cause) {
    if (!current.signal.aborted) signError.value = passkeyError(cause)
  } finally {
    if (attempt === current) attempt = undefined
  }
}

function activateMethod() {
  if (method.value === 'passkey') void sign()
  else void nextTick(() => input.value?.focus())
}

function onOpened() {
  if (!props.open || opened) return
  opened = true
  activateMethod()
}

function switchMethod() {
  if (props.busy || props.primary !== 'passkey') return
  abortPasskey()
  signError.value = ''
  emit('clearError')
  value.value = ''
  method.value = method.value === 'passkey' ? 'totp' : 'passkey'
  if (opened) activateMethod()
}

function submit() {
  if (props.busy || method.value === 'passkey' || !valid.value) return
  emit('submit', method.value === 'totp' ? { otp: value.value } : { password: value.value })
  value.value = ''
}

function close() {
  if (props.busy) return
  abortPasskey()
  emit('close')
}

watch([() => props.open, () => props.primary], ([open, primary]) => {
  abortPasskey()
  value.value = ''
  signError.value = ''
  if (!open) {
    opened = false
    return
  }
  method.value = primary
  if (opened) activateMethod()
})
watch(() => props.error, error => {
  if (error && props.open) input.value?.focus()
}, { flush: 'post' })
onBeforeUnmount(abortPasskey)
</script>

<template>
  <el-dialog
    :model-value="open"
    :title="primary === 'password' ? tr('account.verification.title') : tr('account.loginView.erCiVerify')"
    width="400px"
    class="oc-form-dialog verification-dialog"
    append-to-body
    align-center
    destroy-on-close
    :close-on-click-modal="false"
    :close-on-press-escape="!busy"
    :show-close="!busy"
    :before-close="close"
    @opened="onOpened"
  >
    <div class="verification-content">
      <AppIcon class="verification-icon" :name="icons[method]" :size="48" />
      <h3>{{ tr(labels[method]) }}</h3>
      <p class="verification-hint">{{ tr(hints[method]) }}</p>
      <p v-if="error || signError" class="verification-error" role="alert">{{ error || signError }}</p>
      <template v-if="method === 'passkey'">
        <el-button v-if="signError || error" type="primary" :disabled="busy" @click="sign">{{ tr('common.collectionState.retry') }}</el-button>
        <div v-else role="status" class="verification-wait">
          <AppIcon class="verification-spinner" name="processing" :size="16" />
          {{ tr('account.verification.waiting') }}
        </div>
      </template>
      <form v-else class="verification-entry" @submit.prevent="submit">
        <el-input
          ref="input"
          v-model="value"
          :class="{ 'verification-code': method === 'totp' }"
          :aria-label="tr(labels[method])"
          :disabled="busy"
          :type="method === 'totp' ? 'text' : 'password'"
          :inputmode="method === 'totp' ? 'numeric' : undefined"
          :maxlength="method === 'totp' ? 6 : undefined"
          :autocomplete="method === 'totp' ? 'one-time-code' : 'current-password'"
        />
        <el-button class="oc-stable-loading" type="primary" native-type="submit" :loading="busy" :disabled="!valid">
          {{ confirmLabel || tr('account.accountSecurityView.confirm') }}
        </el-button>
      </form>
    </div>
    <template v-if="primary === 'passkey'" #footer>
      <el-button link type="primary" :disabled="busy" @click="switchMethod">
        {{ method === 'passkey' ? tr('account.verification.useCode') : tr('account.loginView.shiYongPasskeyVerify') }}
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
:global(.oc-form-dialog.verification-dialog.el-dialog) {
  max-width: calc(100vw - 32px);
  margin: auto;
}
:global(.verification-dialog.oc-form-dialog .el-dialog__header) {
  padding-inline: 48px;
  text-align: center;
}
:global(.verification-dialog.oc-form-dialog .el-dialog__footer) {
  justify-content: center;
  text-align: center;
}
.verification-content {
  display: flex;
  flex-direction: column;
  align-items: center;
  padding: 6px 0;
  text-align: center;
}
.verification-icon {
  flex: none;
  color: var(--oc-action-ink);
}
.verification-content h3 {
  margin: 16px 0 6px;
  color: var(--oc-text);
  font-size: 17px;
  line-height: 1.4;
}
.verification-hint,
.verification-error {
  margin: 0;
  line-height: 1.5;
  overflow-wrap: anywhere;
}
.verification-hint {
  color: var(--oc-secondary);
}
.verification-error {
  margin-top: 12px;
  color: var(--oc-danger);
}
.verification-entry,
.verification-content > .el-button,
.verification-wait {
  margin-top: 18px;
}
.verification-entry {
  display: grid;
  width: min(100%, 264px);
  gap: 10px;
}
.verification-code :deep(input) {
  text-align: center;
  font-variant-numeric: tabular-nums;
  letter-spacing: .24em;
}
.verification-wait {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--oc-secondary);
}
.verification-spinner {
  color: var(--oc-primary);
  animation: verification-spin 1s linear infinite;
}
@keyframes verification-spin {
  to { transform: rotate(360deg); }
}
@media (prefers-reduced-motion: reduce) {
  .verification-spinner { animation: none; }
}
</style>
