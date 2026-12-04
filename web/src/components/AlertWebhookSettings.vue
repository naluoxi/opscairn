<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { alertsApi, type AlertWebhookConfig, type AlertWebhookTest } from '@/apis/alerts'
import { deliveryCode } from '@/alertPresentation'
import { formError, validateAndFocus } from '@/utils/forms'
import CollectionState from './CollectionState.vue'

const emit = defineEmits<{ tested: [] }>()
const config = ref<AlertWebhookConfig>()
const form = reactive({ enabled: false, url: '', secret: '' })
const formRef = ref<FormInstance>()
const loading = ref(false)
const loadError = ref('')
const saving = ref(false)
const testing = ref(false)
const secretCleared = ref(false)
const error = ref('')
const conflict = ref(false)
const reloaded = ref(false)
const testResult = ref<AlertWebhookTest>()
const busy = computed(() => loading.value || saving.value || testing.value)
const dirty = computed(() => Boolean(config.value) && (form.enabled !== config.value?.enabled || form.url !== config.value?.url || form.secret !== ''))
const rules: FormRules = {
  url: [{ validator: (_rule, _value, done) => {
    done(form.enabled && !form.url.trim() ? new Error(tr('alerts.alertWebhookSettings.enterWebhookUrl')) : undefined)
  }, trigger: 'blur' }],
  secret: [{ validator: (_rule, _value, done) => {
    done(form.enabled && !config.value?.has_secret && !form.secret ? new Error(tr('alerts.alertWebhookSettings.enterGongXiangLingPai')) : undefined)
  }, trigger: 'blur' }],
}
let request: AbortController | undefined
let disposed = false

function invalidate(cause: unknown) {
  const status = (cause as { response?: { status?: number } }).response?.status
  if (status === 401 || status === 403) {
    config.value = undefined
    Object.assign(form, { enabled: false, url: '', secret: '' })
    testResult.value = undefined
    loadError.value = tr('alerts.alertWebhookSettings.wuQuanManageWebhookNotification')
  }
}

async function load(keepDraft = false) {
  if (busy.value || disposed) return
  request?.abort()
  const controller = new AbortController()
  request = controller
  loading.value = true
  loadError.value = ''
  try {
    const saved = await alertsApi.webhook(controller.signal)
    if (disposed || request !== controller) return
    config.value = saved
    if (!keepDraft) Object.assign(form, { enabled: saved.enabled, url: saved.url })
    form.secret = ''
    conflict.value = false
    error.value = ''
    reloaded.value = keepDraft
    testResult.value = undefined
  } catch (cause) {
    if (controller.signal.aborted || request !== controller) return
    loadError.value = formError(cause, tr('alerts.alertWebhookSettings.webhookConfigLoadFailed'))
    invalidate(cause)
  } finally {
    if (request === controller) loading.value = false
  }
}

const saveConfirmed = ref(false)

async function save() {
  if (busy.value || !config.value || !dirty.value || conflict.value || !await validateAndFocus(formRef.value)) return
  if (busy.value || disposed || !config.value) return
  const input = {
    enabled: form.enabled,
    url: form.url.trim(),
    version: config.value.version,
    ...(form.secret ? { secret: form.secret } : {}),
  }
  saving.value = true
  secretCleared.value = false
  error.value = ''
  testResult.value = undefined
  saveConfirmed.value = false
  try {
    const saved = await alertsApi.saveWebhook(input)
    if (disposed) return
    config.value = saved
    Object.assign(form, { enabled: saved.enabled, url: saved.url })
    reloaded.value = false
    saveConfirmed.value = true
  } catch (cause) {
    if (disposed) return
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    const message = conflict.value ? tr('alerts.alertWebhookSettings.configYiGengGaiQingAgainZaiHouSave') : formError(cause)
    error.value = message
    secretCleared.value = !!input.secret
    invalidate(cause)
  } finally {
    form.secret = ''
    saving.value = false
  }
}

async function test() {
  if (busy.value || dirty.value || conflict.value || !config.value?.enabled) return
  const version = config.value.version
  testing.value = true
  error.value = ''
  testResult.value = undefined
  try {
    const result = await alertsApi.testWebhook(version)
    if (disposed) return
    testResult.value = result
    emit('tested')
  } catch (cause) {
    if (disposed) return
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = conflict.value ? tr('alerts.alertWebhookSettings.configYiGengGaiQingAgainJiaZai') : formError(cause, tr('alerts.alertWebhookSettings.ceShiResultWeiConfirmQingNotificationJiLu'))
    invalidate(cause)
  } finally {
    testing.value = false
  }
}

onMounted(() => load())
onBeforeUnmount(() => {
  disposed = true
  request?.abort()
  form.secret = ''
})
defineExpose({ dirty, writing: computed(() => saving.value || testing.value) })
</script>

<template>
  <section class="alert-webhook" aria-labelledby="alert-webhook-title">
    <h3 id="alert-webhook-title">{{ tr('alerts.alertWebhookSettings.webhookNotification') }}</h3>
    <CollectionState :loading="loading && !config" :error="loadError && !config ? loadError : ''" :count="1" @retry="load()">
      <el-form
        ref="formRef"
        v-loading="loading"
        :model="form"
        :rules="rules"
        label-position="top"
        :disabled="busy || !config"
        @submit.prevent="save"
      >
        <el-form-item :label="tr('alerts.alertWebhookSettings.enableNotification')">
          <el-switch v-model="form.enabled" :aria-label="tr('alerts.alertWebhookSettings.enableWebhookNotification')" />
        </el-form-item>
        <el-form-item label="Webhook URL" prop="url">
          <el-input v-model="form.url" inputmode="url" autocomplete="off" aria-label="Webhook URL" placeholder="https://" />
        </el-form-item>
        <el-form-item prop="secret">
          <template #label>
            <span>{{ tr('alerts.alertWebhookSettings.gongXiangLingPai') }}</span>
            <span v-if="config?.has_secret" class="secret-state">{{ tr('alerts.alertWebhookSettings.yiConfig') }}</span>
          </template>
          <el-input
            v-model="form.secret"
            type="password"
            autocomplete="new-password"
            :aria-label="tr('alerts.alertWebhookSettings.webhookGongXiangLingPai')"
            @input="secretCleared = false"
            :placeholder="config?.has_secret ? tr('alerts.alertWebhookSettings.liuKongBaoLiuXianYouLingPai') : tr('alerts.alertWebhookSettings.enterGongXiangLingPai')"
          />
          <span v-if="secretCleared" class="webhook-error" role="alert">{{ tr('alerts.alertWebhookSettings.benCiInputYiQingKongXieLingPai') }}</span>
        </el-form-item>
        <div v-if="error || loadError" class="webhook-error" role="alert">
          <span>{{ error || loadError }}</span>
          <el-button v-if="conflict || loadError" link type="primary" :loading="loading" @click="load(true)">{{ tr('alerts.alertWebhookSettings.reload') }}</el-button>
        </div>
        <p v-if="reloaded && dirty && config" class="saved-config" role="status">{{ tr('alerts.alertWebhookSettings.currentSave', { description: config.enabled ? tr('alerts.alertWebhookSettings.enabled') : tr('alerts.alertWebhookSettings.yiTingYong'), config: config.url || tr('alerts.alertWebhookSettings.weiConfigUrl') }) }}</p>
        <div class="webhook-actions">
          <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="saving" :aria-busy="saving" :disabled="!dirty || conflict || busy">{{ saveConfirmed && !dirty ? tr('alerts.alertWebhookSettings.saved') : tr('alerts.alertWebhookSettings.save') }}</el-button>
          <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('alerts.alertWebhookSettings.webhookConfigSaved') : '' }}</span>
          <el-button :loading="testing" :disabled="!config?.enabled || dirty || conflict || busy" @click="test">{{ tr('alerts.alertWebhookSettings.faSongCeShiNotification') }}</el-button>
        </div>
        <p v-if="testResult" class="test-result" :class="{ failed: testResult.status === 'failed' }" role="status">
          {{ testResult.status === 'delivered' ? tr('alerts.alertWebhookSettings.ceShiNotificationFaSongSuccess') : deliveryCode(testResult.code) }}{{ testResult.http_status ? ` · HTTP ${testResult.http_status}` : '' }}
        </p>
      </el-form>
    </CollectionState>
  </section>
</template>

<style scoped>
.alert-webhook {
  max-width: 620px;
}

h3 {
  margin: 0 0 20px;
  font-size: 14px;
  font-weight: 600;
}

.secret-state {
  margin-left: 12px;
  color: var(--oc-secondary);
}

.webhook-error,
.webhook-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.webhook-error {
  margin-bottom: 16px;
  color: var(--el-color-danger);
  overflow-wrap: anywhere;
}

.saved-config {
  overflow-wrap: anywhere;
  color: var(--oc-secondary);
}

.test-result {
  margin: 16px 0 0;
  color: var(--oc-success);
  overflow-wrap: anywhere;
}

.test-result.failed {
  color: var(--oc-danger);
}

@media (max-width: 600px) {
  .webhook-actions {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 2fr);
    gap: 12px;
  }

  .webhook-actions .el-button {
    margin-left: 0;
  }
}
</style>
