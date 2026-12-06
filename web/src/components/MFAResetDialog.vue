<script setup lang="ts">
import { tr } from '@/i18n'
import { ref, watch } from 'vue'
import { securityApi } from '@/apis/security'
import { formError } from '@/utils/forms'
import FormDialog from './FormDialog.vue'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
const props = defineProps<{ target?: { id: string; username: string; role: string } }>()
const emit = defineEmits<{ close: []; completed: [userId: string] }>()
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const error = ref('')
const busy = ref(false)
const uncertain = ref(false)
watch(
  () => props.target,
  () => {
    error.value = ''
    uncertain.value = false
  },
)
async function reset() {
  if (
    !props.target ||
    props.target.role === 'admin' ||
    !verification.value ||
    busy.value ||
    uncertain.value
  )
    return
  busy.value = true
  error.value = ''
  const { id } = props.target
  try {
    const result = await verification.value.run(proof => securityApi.action(
      `users/${encodeURIComponent(id)}/reset-mfa`,
      proof,
    ))
    if (!result || props.target?.id !== id) return
    emit('close')
    emit('completed', id)
  } catch (cause) {
    error.value = formError(cause)
    const response = (cause as { response?: { data?: { code?: string } } }).response
    if (!response || response.data?.code === 'authentication_unconfirmed') {
      uncertain.value = true
      error.value = tr('account.mfaResetDialog.resultWeiConfirmQingHeShiHouZaiAction')
    }
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <FormDialog
    :model-value="Boolean(target)"
    :title="tr('account.mfaResetDialog.zhongZhiVerifyYinSu')"
    width="440px"
    :busy="busy"
    @update:model-value="!$event && emit('close')"
  >
    <p>{{ tr('account.mfaResetDialog.zhongZhiDeTotpQuanBuSignInSession', { username: target?.username }) }}</p>
    <p v-if="error" role="alert" class="reset-error">{{ error }}</p>
    <template #footer="{ close }"
      ><el-button :disabled="busy" @click="close">{{ tr('account.mfaResetDialog.cancel') }}</el-button
      ><el-button class="oc-stable-loading" type="danger" :loading="busy" :aria-busy="busy" :disabled="uncertain" @click="reset"
        >{{ tr('account.mfaResetDialog.reset') }}</el-button
      ></template
    >
  </FormDialog>
  <ActionVerificationDialog v-if="target" :key="target.id" ref="verification" />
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
