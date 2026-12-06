<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { authApi } from '@/apis/auth'
import { useAuth } from '@/stores/auth'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import { passwordSizeError } from '@/password'
import { formError, validateAndFocus } from '@/utils/forms'
import FormDialog from './FormDialog.vue'

const props = defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()
const { user, clearSession } = useAuth()
const form = reactive({ current: '', password: '', confirmation: '' })
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const formRef = ref<FormInstance>()
const saving = ref(false)
const error = ref('')
const unknown = ref(false)
const dirty = computed(() => Boolean(form.current || form.password || form.confirmation))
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
  Object.assign(form, { current: '', password: '', confirmation: '' })
}

watch(() => props.modelValue, (open) => {
  if (!open) return
  clear()
  error.value = ''
  unknown.value = false
})

function relogin() {
  clear()
  emit('update:modelValue', false)
  clearSession(unknown.value ? tr('account.passwordChange.miMaEditResultWeiConfirmInHeShi') : tr('account.passwordChange.miMaYiEditQingAgainSignIn'), !unknown.value)
}

async function save() {
  if (!allowed.value || saving.value || unknown.value || !await validateAndFocus(formRef.value)) return
  if (saving.value || disposed || !allowed.value) return
  saving.value = true
  error.value = ''
  try {
    const { current, password } = form
    const result = await verification.value?.run(proof => authApi.changePassword(current, password, proof))
    if (!result || disposed) return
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
      :disabled="saving || unknown || !allowed"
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
    </el-form>
    <p v-if="error" class="password-error" role="alert">{{ error }}</p>
    <template #footer="{ close }">
      <el-button :disabled="saving" @click="close">{{ tr('account.passwordChange.cancel') }}</el-button>
      <el-button v-if="unknown" type="primary" @click="relogin">{{ tr('account.passwordChange.againSignIn') }}</el-button>
      <el-button class="oc-stable-loading" v-else type="primary" :loading="saving" :aria-busy="saving" :disabled="!allowed" @click="save">{{ tr('account.passwordChange.editBingAgainSignIn') }}</el-button>
    </template>
  </FormDialog>
  <ActionVerificationDialog ref="verification" />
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
