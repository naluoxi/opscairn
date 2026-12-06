<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { passkeyStepUp, securityApi, supportsPasskeys, type Proof } from '@/apis/security'
import { formError } from '@/utils/forms'
import VerificationDialog from './VerificationDialog.vue'

const open = ref(false)
const primary = ref<'passkey' | 'totp' | 'password'>('password')
const error = ref('')
const submitting = ref(false)
let resolveProof: ((proof?: Proof) => void) | undefined
let disposed = false

// Only a definitive server challenge permits resubmitting the original action.
async function run<T>(action: (proof: Proof) => Promise<T>): Promise<T | undefined> {
  try {
    return await action({})
  } catch (cause) {
    const response = (cause as { response?: { status: number; data?: { code?: string } } }).response
    if (response?.status !== 403 || response.data?.code !== 'step_up_required') throw cause
  }
  if (disposed) return
  const status = await securityApi.status()
  if (disposed) return
  const passkey = supportsPasskeys() && status.passkey_available && status.origins?.includes(window.location.origin) &&
    status.passkeys.some(key => key.rp_id === status.rp_id)
  primary.value = status.totp ? (passkey ? 'passkey' : 'totp') : 'password'
  error.value = ''
  open.value = true
  try {
    while (open.value && !disposed) {
      const proof = await new Promise<Proof | undefined>(resolve => { resolveProof = resolve })
      if (!proof || disposed) return
      submitting.value = true
      error.value = ''
      try {
        return await action(proof)
      } catch (cause) {
        const code = (cause as { response?: { data?: { code?: string } } }).response?.data?.code
        if (!(proof.otp || proof.password) || (code !== 'factor_invalid' && code !== 'authentication_failed')) throw cause
        error.value = formError(cause)
      } finally {
        submitting.value = false
      }
    }
  } finally {
    close()
  }
}

function answer(proof?: Proof) {
  resolveProof?.(proof)
  resolveProof = undefined
}

async function verifyPasskey(signal: AbortSignal) {
  await passkeyStepUp(signal)
  if (!signal.aborted && !disposed) answer({})
}

function close() {
  open.value = false
  answer()
}

onBeforeUnmount(() => {
  disposed = true
  close()
})
defineExpose({ run })
</script>

<template>
  <VerificationDialog
    :open="open"
    :primary="primary"
    :verify-passkey="verifyPasskey"
    :busy="submitting"
    :error="error"
    @submit="answer"
    @close="close"
    @clear-error="error = ''"
  />
</template>
