<script setup lang="ts">
import { tr } from '@/i18n'
import { ref, watch } from 'vue'
import { securityApi } from '@/apis/security'
import { formError } from '@/utils/forms'
import FormDialog from './FormDialog.vue'
const props = defineProps<{ target?: { id: string; username: string; role: string } }>()
const emit = defineEmits<{ close: []; completed: [userId: string] }>()
const totp = ref(false)
const proof = ref('')
const error = ref('')
const busy = ref(false)
const ready = ref(false)
const uncertain = ref(false)
watch(
  () => props.target,
  async (target) => {
    proof.value = ''
    error.value = ''
    uncertain.value = false
    ready.value = false
    if (!target) return
    try {
      totp.value = (await securityApi.status()).totp
      ready.value = true
    } catch {
      error.value = tr('account.mfaResetDialog.shenFenVerifyStatusLoadFailed')
    }
  },
)
async function reset() {
  if (
    !props.target ||
    props.target.role === 'admin' ||
    !ready.value ||
    busy.value ||
    uncertain.value
  )
    return
  if (totp.value ? !/^\d{6}$/.test(proof.value) : !proof.value) {
    error.value = totp.value ? tr('account.mfaResetDialog.enterBenRenTotpVerifyMa') : tr('account.mfaResetDialog.enterBenRenCurrentMiMa')
    return
  }
  busy.value = true
  error.value = ''
  const { id } = props.target
  try {
    await securityApi.action(
      `users/${encodeURIComponent(id)}/reset-mfa`,
      totp.value ? { otp: proof.value } : { password: proof.value },
    )
    emit('close')
    emit('completed', id)
  } catch (cause) {
    error.value = formError(cause)
    if (!(cause as { response?: unknown }).response) {
      uncertain.value = true
      error.value = tr('account.mfaResetDialog.resultWeiConfirmQingHeShiHouZaiAction')
    }
  } finally {
    busy.value = false
    proof.value = ''
  }
}
</script>

<template>
  <FormDialog
    :model-value="Boolean(target)"
    :title="tr('account.mfaResetDialog.zhongZhiVerifyYinSu')"
    width="440px"
    :busy="busy"
    :dirty="Boolean(proof)"
    @update:model-value="!$event && emit('close')"
    @closed="proof = ''"
  >
    <p>{{ tr('account.mfaResetDialog.zhongZhiDeTotpQuanBuSignInSession', { username: target?.username }) }}</p>
    <el-form label-position="top" :disabled="busy || !ready || uncertain" @submit.prevent="reset">
      <el-form-item :label="totp ? tr('account.mfaResetDialog.benRenTotpVerifyMa') : tr('account.mfaResetDialog.benRenCurrentMiMa')"
        ><el-input
          v-model="proof"
          :type="totp ? 'text' : 'password'"
          :autocomplete="totp ? 'one-time-code' : 'current-password'"
          :inputmode="totp ? 'numeric' : undefined"
          :maxlength="totp ? 6 : undefined"
          :aria-label="totp ? tr('account.mfaResetDialog.benRenTotpVerifyMa') : tr('account.mfaResetDialog.benRenCurrentMiMa')"
          @keyup.enter="reset"
      /></el-form-item>
    </el-form>
    <p v-if="error" role="alert" class="reset-error">{{ error }}</p>
    <template #footer="{ close }"
      ><el-button :disabled="busy" @click="close">{{ tr('account.mfaResetDialog.cancel') }}</el-button
      ><el-button class="oc-stable-loading" type="danger" :loading="busy" :aria-busy="busy" :disabled="!ready || uncertain" @click="reset"
        >{{ tr('account.mfaResetDialog.reset') }}</el-button
      ></template
    >
  </FormDialog>
</template>

<style scoped>
p {
  overflow-wrap: anywhere;
  line-height: 1.6;
}

.reset-error {
  color: var(--el-color-danger);
  font-size: 13px;
}
</style>
