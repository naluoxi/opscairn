<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { securityApi, type LoginSettings } from '@/apis/security'
import { formError } from '@/utils/forms'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import AppIcon from './AppIcon.vue'

const current = ref<LoginSettings>()
const passkey = ref<LoginSettings['passkey']>({ enabled: false, rp_id: '', origins: [] })
const github = ref<LoginSettings['github']>({ enabled: false, client_id: '', callback_url: '' })
const origins = ref('')
const newSecret = ref('')
const removeSecret = ref(false)
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const loading = ref(false)
const saving = ref(false)
const conflict = ref(false)
const saved = ref(false)
const error = ref('')
let receiptTimer: ReturnType<typeof setTimeout> | undefined
let disposed = false

const providerValues = computed(() => ({
  passkey: { ...passkey.value, origins: origins.value.split('\n').map(line => line.trim()).filter(Boolean) },
  github: { ...github.value },
}))
const dirty = computed(() => current.value && (
  newSecret.value !== '' || removeSecret.value ||
  JSON.stringify(providerValues.value) !== JSON.stringify({
    passkey: { ...current.value.passkey, origins: current.value.passkey.origins ?? [] },
    github: current.value.github,
  })
))
const receiptIcon = computed(() => error.value ? 'close' : saved.value && !dirty.value ? 'check' : undefined)

function useSettings(value: LoginSettings) {
  current.value = value
  passkey.value = { ...value.passkey }
  github.value = { ...value.github }
  origins.value = (value.passkey.origins ?? []).join('\n')
  newSecret.value = ''
  removeSecret.value = false
  conflict.value = false
}

async function load() {
  loading.value = true
  clearTimeout(receiptTimer)
  saved.value = false
  error.value = ''
  try {
    const value = await securityApi.loginSettings()
    if (!disposed) useSettings(value)
  } catch (cause) {
    if (!disposed) error.value = formError(cause, tr('account.authenticationSettings.signInConfigLoadFailedQingZhongShi'))
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!current.value || !verification.value || saving.value || !dirty.value || conflict.value) return
  saving.value = true
  clearTimeout(receiptTimer)
  saved.value = false
  error.value = ''
  const update = {
    ...providerValues.value,
    expected_version: current.value.version,
    github_client_secret: removeSecret.value ? '' : newSecret.value || undefined,
  }
  try {
    const value = await verification.value.run(proof => securityApi.saveLoginSettings({ ...update, ...proof }))
    if (value && !disposed) {
      useSettings(value)
      saved.value = true
      receiptTimer = setTimeout(() => { saved.value = false }, 1500)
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
  clearTimeout(receiptTimer)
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
      <el-button
        native-type="submit" class="oc-stable-loading" :type="error ? 'danger' : 'primary'"
        :loading="saving" :disabled="!dirty || conflict" :aria-busy="saving"
        :aria-label="tr('account.authenticationSettings.save')" :title="error || undefined"
      >
        <span class="save-feedback" aria-hidden="true">
          <span :class="{ 'label-hidden': receiptIcon }">{{ tr('account.authenticationSettings.save') }}</span>
          <AppIcon v-if="receiptIcon" :name="receiptIcon" :size="16" />
        </span>
      </el-button>
      <span class="oc-visually-hidden" role="status">{{ saved && !dirty ? tr('account.authenticationSettings.saved') : '' }}</span>
    </el-form>
    <ActionVerificationDialog ref="verification" />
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
.field-hint {
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
.field-hint {
  margin: 4px 0 0;
}
.save-feedback {
  display: inline-grid;
  place-items: center;
}
.save-feedback > * {
  grid-area: 1 / 1;
}
.save-feedback .label-hidden {
  visibility: hidden;
}
.save-feedback svg {
  color: var(--oc-success);
}
.el-button--danger .save-feedback svg {
  color: var(--oc-danger-ink);
}
.settings-error {
  margin-top: 12px;
  color: var(--el-color-danger);
}
</style>
