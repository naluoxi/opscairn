<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { authApi } from '@/apis/auth'
import { useAuth } from '@/stores/auth'
import { securityApi } from '@/apis/security'
import { passwordSizeError } from '@/password'
import { formError, validateAndFocus } from '@/utils/forms'
import FormDialog from './FormDialog.vue'

const props = defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()
const { user, clearSession } = useAuth()
const form = reactive({ current: '', password: '', confirmation: '', otp: '' })
const totp = ref(false)
const statusReady = ref(true)
const formRef = ref<FormInstance>()
const saving = ref(false)
const error = ref('')
const unknown = ref(false)
const dirty = computed(() => Boolean(form.current || form.password || form.confirmation || form.otp))
const allowed = computed(() => Boolean(user.value && user.value.id !== '0'))
const rules: FormRules = {
  current: [{ required: true, get message() { return tr('account.passwordChange.enterCurrentMiMa') }, trigger: 'blur' }],
  password: [{ validator: (_rule, _value, done) => {
    const message = passwordSizeError(form.password)
    done(message ? new Error(message) : undefined)
  }, trigger: 'blur' }],
  confirmation: [{ validator: (_rule, _value, done) => {
    done(form.confirmation && form.confirmation === form.password ? undefined : new Error(tr('account.passwordChange.liangCiInputDeXinMiXuYiZhi')))
  }, trigger: 'blur' }],
}
let disposed = false

function clear() {
  Object.assign(form, { current: '', password: '', confirmation: '', otp: '' })
}

watch(() => props.modelValue, async (open) => {
  if (!open) return
  clear()
  error.value = ''
  unknown.value = false
  statusReady.value = false
  try {
    const status = await securityApi.status()
    if (disposed || !props.modelValue) return
    totp.value = status.totp
    statusReady.value = true
  } catch {
    if (!disposed && props.modelValue) error.value = tr('account.passwordChange.shenFenVerifyStatusLoadFailedQingAgainOpen')
  }
})

function relogin() {
  clear()
  emit('update:modelValue', false)
  clearSession(unknown.value ? tr('account.passwordChange.miMaEditResultWeiConfirmInHeShi') : tr('account.passwordChange.miMaYiEditQingAgainSignIn'), !unknown.value)
}

async function save() {
  if (!statusReady.value || !allowed.value || saving.value || unknown.value || !await validateAndFocus(formRef.value)) return
  if (saving.value || disposed || !allowed.value) return
  saving.value = true
  error.value = ''
  try {
    await authApi.changePassword(form.current, form.password, form.otp)
    if (disposed) return
    relogin()
  } catch (cause) {
    if (disposed) return
    const response = (cause as { response?: { status?: number; data?: { code?: string } } }).response
    if (response?.data?.code === 'current_password_invalid') {
      error.value = tr('account.passwordChange.currentMiMaBuZhengQue')
    } else if (!response || (response.status && response.status >= 500 && response.data?.code !== 'audit_unavailable')) {
      unknown.value = true
      error.value = tr('account.passwordChange.editResultWeiConfirmQingAgainInHeShi')
      clear()
    } else {
      error.value = formError(cause, tr('account.passwordChange.miMaEditFailed'))
    }
  } finally {
    saving.value = false
  }
}

onBeforeUnmount(() => {
  disposed = true
  clear()
})
</script>

<template>
  <FormDialog
    :model-value="modelValue"
    :title="tr('account.passwordChange.editMiMa')"
    width="440px"
    :dirty="dirty"
    :busy="saving"
    @update:model-value="emit('update:modelValue', $event)"
    @closed="clear"
  >
    <p class="password-effect">{{ tr('account.passwordChange.editHouSuoYouDeviceDouAgainSignIn') }}</p>
    <el-form
      ref="formRef"
      :model="form"
      :rules="rules"
      label-position="top"
      :disabled="saving || unknown || !allowed || !statusReady"
      @submit.prevent="save"
    >
      <el-form-item :label="tr('account.passwordChange.currentMiMa')" prop="current">
        <el-input v-model="form.current" type="password" autocomplete="current-password" :aria-label="tr('account.passwordChange.currentMiMa')" />
      </el-form-item>
      <el-form-item :label="tr('account.passwordChange.xinMiMa')" prop="password">
        <el-input v-model="form.password" type="password" autocomplete="new-password" :aria-label="tr('account.passwordChange.xinMiMa')" :placeholder="tr('account.passwordChange.value1272GeUtf8ZiJie')" />
      </el-form-item>
      <el-form-item :label="tr('account.passwordChange.confirmXinMiMa')" prop="confirmation">
        <el-input v-model="form.confirmation" type="password" autocomplete="new-password" :aria-label="tr('account.passwordChange.confirmXinMiMa')" @keyup.enter="save" />
      </el-form-item>
      <el-form-item v-if="totp" :label="tr('account.passwordChange.totpVerifyMa')">
        <el-input v-model="form.otp" :aria-label="tr('account.passwordChange.totpVerifyMa')" inputmode="numeric" autocomplete="one-time-code" maxlength="6" />
      </el-form-item>
    </el-form>
    <p v-if="error" class="password-error" role="alert">{{ error }}</p>
    <template #footer="{ close }">
      <el-button :disabled="saving" @click="close">{{ tr('account.passwordChange.cancel') }}</el-button>
      <el-button v-if="unknown" type="primary" @click="relogin">{{ tr('account.passwordChange.againSignIn') }}</el-button>
      <el-button class="oc-stable-loading" v-else type="primary" :loading="saving" :aria-busy="saving" :disabled="!allowed || !statusReady" @click="save">{{ tr('account.passwordChange.editBingAgainSignIn') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.password-effect {
  margin: 0 0 20px;
  color: var(--oc-secondary);
}

.password-error {
  margin: 0;
  color: var(--oc-danger);
}
</style>
