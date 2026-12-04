<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { securityApi, type LoginSettings } from '@/apis/security'
import { formError } from '@/utils/forms'

const current = ref<LoginSettings>()
const passkey = ref<LoginSettings['passkey']>({ enabled: false, rp_id: '', origins: [] })
const github = ref<LoginSettings['github']>({ enabled: false, client_id: '', callback_url: '' })
const origins = ref('')
const newSecret = ref('')
const removeSecret = ref(false)
const proof = ref('')
const hasTOTP = ref(false)
const loading = ref(false)
const saving = ref(false)
const conflict = ref(false)
const saved = ref(false)
const error = ref('')
let disposed = false

const providerValues = computed(() => ({
  passkey: { ...passkey.value, origins: origins.value.split('\n').map(line => line.trim()).filter(Boolean) },
  github: github.value,
}))
const dirty = computed(() => current.value && (
  newSecret.value !== '' || removeSecret.value ||
  JSON.stringify(providerValues.value) !== JSON.stringify({
    passkey: { ...current.value.passkey, origins: current.value.passkey.origins ?? [] },
    github: current.value.github,
  })
))

function useSettings(value: LoginSettings) {
  current.value = value
  passkey.value = { ...value.passkey }
  github.value = { ...value.github }
  origins.value = (value.passkey.origins ?? []).join('\n')
  newSecret.value = ''
  removeSecret.value = false
  proof.value = ''
  conflict.value = false
}

async function load() {
  loading.value = true
  saved.value = false
  error.value = ''
  try {
    const [value, security] = await Promise.all([securityApi.loginSettings(), securityApi.status()])
    if (!disposed) {
      hasTOTP.value = security.totp
      useSettings(value)
    }
  } catch (cause) {
    if (!disposed) error.value = formError(cause, tr('account.authenticationSettings.signInConfigLoadFailedQingZhongShi'))
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!current.value || saving.value || !dirty.value || !proof.value || conflict.value) return
  saving.value = true
  saved.value = false
  error.value = ''
  const factor = hasTOTP.value ? { otp: proof.value } : { password: proof.value }
  proof.value = ''
  const secret = removeSecret.value ? '' : newSecret.value || undefined
  newSecret.value = ''
  removeSecret.value = false
  try {
    const value = await securityApi.saveLoginSettings({
      ...providerValues.value,
      ...factor,
      expected_version: current.value.version,
      github_client_secret: secret,
    })
    if (!disposed) {
      useSettings(value)
      saved.value = true
    }
  } catch (cause) {
    if (disposed) return
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = formError(cause, tr('account.authenticationSettings.saveResultWeiConfirmQingAgainHouHeShi'))
  } finally {
    saving.value = false
  }
}

onMounted(load)
onBeforeUnmount(() => {
  disposed = true
  proof.value = ''
  newSecret.value = ''
})
</script>

<template>
  <section class="authentication-settings" :aria-label="tr('account.authenticationSettings.signInRenZhengConfig')" :aria-busy="loading || saving">
    <el-form v-if="current" label-position="top" :disabled="loading || saving" @submit.prevent="save">
      <fieldset>
        <legend>Passkey</legend>
        <el-form-item :label="tr('account.authenticationSettings.enablePasskey')">
          <el-switch v-model="passkey.enabled" :aria-label="tr('account.authenticationSettings.enablePasskey')" />
        </el-form-item>
        <el-form-item label="Passkey RP ID">
          <el-input v-model="passkey.rp_id" aria-label="Passkey RP ID" maxlength="253" />
        </el-form-item>
        <el-form-item :label="tr('account.authenticationSettings.yunXuDeOrigin')">
          <el-input v-model="origins" type="textarea" :rows="3" :aria-label="tr('account.authenticationSettings.yunXuDeOrigin')" />
          <p class="field-hint">{{ tr('account.authenticationSettings.meiXingTianXieYiGeHanDuanKou') }}</p>
        </el-form-item>
      </fieldset>
      <fieldset>
        <legend>GitHub</legend>
        <el-form-item :label="tr('account.authenticationSettings.enableGithubSignIn')">
          <el-switch v-model="github.enabled" :aria-label="tr('account.authenticationSettings.enableGithubSignIn')" />
        </el-form-item>
        <el-form-item label="Client ID">
          <el-input v-model="github.client_id" aria-label="Client ID" maxlength="256" />
        </el-form-item>
        <el-form-item :label="tr('account.authenticationSettings.huiDiaoAddress')">
          <el-input v-model="github.callback_url" :aria-label="tr('account.authenticationSettings.huiDiaoAddress')" maxlength="2048" />
        </el-form-item>
        <el-form-item label="Client Secret">
          <el-input v-model="newSecret" type="password" aria-label="Client Secret" autocomplete="new-password"
            :disabled="removeSecret" :placeholder="current.github_has_secret ? tr('account.authenticationSettings.savedLiuKongBaoLiu') : tr('account.authenticationSettings.weiConfig')" />
          <el-checkbox v-if="current.github_has_secret" v-model="removeSecret" :disabled="!!newSecret">{{ tr('account.authenticationSettings.yiChuSavedDeSecret') }}</el-checkbox>
        </el-form-item>
      </fieldset>
      <el-form-item :label="hasTOTP ? tr('account.authenticationSettings.benRenTotpVerifyMa') : tr('account.authenticationSettings.currentMiMa')">
        <el-input v-if="hasTOTP" v-model="proof" inputmode="numeric" maxlength="6" autocomplete="one-time-code" :aria-label="tr('account.authenticationSettings.benRenTotpVerifyMa')" />
        <el-input v-else v-model="proof" type="password" autocomplete="current-password" :aria-label="tr('account.authenticationSettings.currentMiMa')" />
      </el-form-item>
      <el-button native-type="submit" type="primary" :loading="saving" :disabled="!dirty || !proof || conflict">{{ tr('account.authenticationSettings.save') }}</el-button>
      <span v-if="saved && !dirty" class="save-status" role="status">{{ tr('account.authenticationSettings.saved') }}</span>
    </el-form>
    <div v-if="error" class="settings-error" role="alert">
      <span>{{ error }}</span>
      <el-button link type="primary" :disabled="loading || saving" @click="load">{{ tr('account.authenticationSettings.reload') }}</el-button>
    </div>
  </section>
</template>

<style scoped>
.authentication-settings {
  max-width: 540px;
  overflow-wrap: anywhere;
}
fieldset {
  min-width: 0;
  margin: 0 0 20px;
  padding: 12px 0 0;
  border: 0;
  border-top: 1px solid var(--el-border-color-light);
}
legend {
  padding-right: 8px;
  font-weight: 600;
}
.field-hint, .save-status {
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
.field-hint {
  margin: 4px 0 0;
}
.save-status {
  margin-inline-start: 12px;
}
.settings-error {
  margin-top: 12px;
  color: var(--el-color-danger);
}
</style>
