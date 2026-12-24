<script setup lang="ts">
import { isAxiosError } from 'axios'
import { computed, onMounted, onScopeDispose, ref, watch } from 'vue'
import { sshGatewayApi, type SSHServerSettings, type SSHServerConfig } from '@/apis/sshGateway'
import { tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { serverConfig, serverConfigError } from '@/utils/sshServer'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import AppIcon from './AppIcon.vue'
import SegmentedControl from './SegmentedControl.vue'
import SSHCopyValue from './SSHCopyValue.vue'
import SSHSessions from './SSHSessions.vue'

const section = ref('config')
const sections = computed(() => [
  { value: 'config', label: tr('settings.sshGateway.configuration') },
  { value: 'sessions', label: tr('settings.sshGateway.allSessions') },
])
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const saved = ref<SSHServerSettings>()
const form = ref<SSHServerConfig>()
const config = computed(() => form.value && serverConfig(form.value))
const dirty = computed(() => !!saved.value && JSON.stringify(serverConfig(saved.value)) !== JSON.stringify(config.value))
const invalid = computed(() => config.value && serverConfigError(config.value))
const loading = ref(false)
const action = ref<'save' | 'rotate'>()
const busy = computed(() => loading.value || !!action.value)
const error = ref('')
const confirmed = ref(false)
const needsReload = ref(false)
const controller = new AbortController()
const { signal } = controller

const state = computed(() => {
  switch (saved.value?.state) {
    case 'disabled': return tr('account.accountSecurityView.disabled')
    case 'listening': return tr('settings.sshGateway.listening')
    case 'pending': return tr('settings.sshGateway.pending')
    case 'error':
      if (saved.value.error_code === 'bind_failed') return tr('settings.sshGateway.bindFailed')
      if (saved.value.error_code === 'key_unavailable') return tr('settings.sshGateway.keyUnavailable')
      return tr('settings.sshGateway.unavailable')
  }
})

useSettingsDraft(() => dirty.value, () => !!action.value)
watch(form, () => {
  confirmed.value = false
  if (!needsReload.value) error.value = ''
}, { deep: true, flush: 'sync' })

function updateKeyAuth() {
  if (form.value && !form.value.public_key_auth) form.value.require_key_totp = false
}

function apply(settings: SSHServerSettings) {
  const changed = !!saved.value && (settings.version !== saved.value.version || settings.state !== saved.value.state)
  saved.value = settings
  form.value = serverConfig(settings)
  error.value = ''
  needsReload.value = false
  if (changed) window.dispatchEvent(new Event('opscairn:ssh-updated'))
}

async function load() {
  if (busy.value || (dirty.value && !needsReload.value)) return
  loading.value = true
  confirmed.value = false
  try {
    const settings = await sshGatewayApi.settings(signal)
    if (!signal.aborted) apply(settings)
  } catch {
    if (!signal.aborted) {
      error.value = tr('common.forms.requestFailed')
      needsReload.value = true
    }
  } finally {
    loading.value = false
  }
}

async function update(kind: 'save' | 'rotate') {
  const input = config.value
  if (!saved.value || !input || busy.value || needsReload.value) return
  const rotating = kind === 'rotate'
  if (rotating ? dirty.value : (!dirty.value || invalid.value)) return
  action.value = kind
  error.value = ''
  confirmed.value = false
  try {
    if (rotating || saved.value.enabled) {
      const title = tr(rotating ? 'settings.sshGateway.rotate' : 'settings.sshGateway.confirmUpdate')
      const warning = tr(rotating ? 'settings.sshGateway.rotateRisk' : 'settings.sshGateway.updateRisk')
      try {
        await confirmDialog(warning, title, {
          tone: 'danger', type: 'warning',
          confirmButtonText: tr(rotating ? 'settings.sshGateway.rotate' : 'settings.iconServiceSettings.save'),
        })
      } catch { return }
    }
    if (signal.aborted) return
    const settings = await verification.value?.run(proof => rotating
      ? sshGatewayApi.rotateHostKey(input.version, proof.ticket)
      : sshGatewayApi.saveSettings(input, proof.ticket))
    if (!settings || signal.aborted) return
    apply(settings)
    confirmed.value = true
  } catch (cause) {
    const status = isAxiosError(cause) ? cause.response?.status : undefined
    needsReload.value = !status || status >= 500 || status === 409
    if (status === 409) error.value = tr('workspace.terminalSettings.settingsYiGengGaiJiaZaiHuanCurrentInput')
    else error.value = formError(cause, tr(needsReload.value ? 'common.forms.unknownOutcome' : 'common.forms.requestFailed'))
  } finally {
    action.value = undefined
  }
}

onMounted(load)
onScopeDispose(() => controller.abort())
</script>

<template>
  <div class="ssh-server">
    <SegmentedControl v-model="section" :options="sections" :aria-label="tr('settings.sshGateway.server')" :disabled="!!action" />
    <SSHSessions v-if="section === 'sessions'" all />
    <div v-else :aria-busy="busy">
      <div class="toolbar">
        <el-switch
          v-if="form" v-model="form.enabled" :active-text="tr('settings.sshGateway.enable')"
          :aria-label="tr('settings.sshGateway.enable')" :disabled="busy || needsReload"
        />
        <span :class="['state', saved?.state]" role="status">{{ state }}</span>
        <el-button
          :loading="loading" :disabled="!!action || (dirty && !needsReload)" :aria-label="tr('account.usersView.refresh')" @click="load"
        >
          <template #icon><AppIcon name="refresh" :size="15" /></template>
        </el-button>
      </div>
      <el-form v-if="form" label-position="top" :disabled="busy || needsReload" @submit.prevent="update('save')">
        <div class="addresses">
          <el-form-item :label="tr('settings.sshGateway.listenAddress')">
            <el-input v-model="form.listen_ip" placeholder="127.0.0.1" autocomplete="off" spellcheck="false" />
          </el-form-item>
          <el-form-item :label="tr('settings.sshGateway.listenPort')">
            <el-input-number v-model="form.listen_port" :min="1" :max="65535" :controls="false" placeholder="2222" />
          </el-form-item>
          <el-form-item :label="tr('settings.sshGateway.publicHost')" :required="form.enabled">
            <el-input v-model="form.public_host" placeholder="ops.example.com" autocomplete="off" spellcheck="false" />
          </el-form-item>
          <el-form-item :label="tr('settings.sshGateway.publicPort')">
            <el-input-number v-model="form.public_port" :min="1" :max="65535" :controls="false" placeholder="2222" />
          </el-form-item>
        </div>
        <div class="authentication">
          <el-checkbox v-model="form.public_key_auth" @change="updateKeyAuth">
            {{ tr('settings.sshGateway.keyAuth') }}
          </el-checkbox>
          <el-checkbox v-model="form.require_key_totp" :disabled="!form.public_key_auth">{{ tr('settings.sshGateway.keyTotp') }}</el-checkbox>
          <el-checkbox v-model="form.keyboard_interactive">{{ tr('settings.sshGateway.interactive') }}</el-checkbox>
        </div>
        <div class="limits">
          <el-form-item :label="tr('settings.sshGateway.idle')">
            <el-input-number v-model="form.idle_minutes" :min="1" :max="1440" controls-position="right" />
          </el-form-item>
          <el-form-item :label="tr('settings.sshGateway.maxConnections')">
            <el-input-number v-model="form.max_connections_per_user" :min="1" :max="100" controls-position="right" />
          </el-form-item>
        </div>
        <p v-if="invalid" class="oc-state-error" role="alert">{{ tr(invalid) }}</p>
        <el-button type="primary" native-type="submit" :loading="action === 'save'" :disabled="!dirty || !!invalid">
          {{ tr('settings.iconServiceSettings.save') }}
        </el-button>
        <span v-if="confirmed" class="saved" role="status">{{ tr('common.feedback.saved') }}</span>
      </el-form>
      <p v-if="error" role="alert" class="oc-state-error">
        {{ error }}
        <el-button v-if="needsReload" link type="primary" :loading="loading" @click="load">
          {{ tr('settings.iconServiceSettings.reload') }}
        </el-button>
      </p>
      <div v-if="saved" class="identity">
        <SSHCopyValue v-if="saved.fingerprint" :label="tr('settings.sshGateway.fingerprint')" :value="saved.fingerprint" />
        <SSHCopyValue v-if="saved.host_key" :label="tr('settings.sshGateway.hostKey')" :value="saved.host_key" />
        <el-button
          type="danger" link :loading="action === 'rotate'" :disabled="dirty || busy || needsReload" @click="update('rotate')"
        >{{ tr('settings.sshGateway.rotate') }}</el-button>
      </div>
    </div>
    <ActionVerificationDialog ref="verification" />
  </div>
</template>

<style scoped>
.ssh-server { max-width: 720px; }
.segmented-control, .toolbar, .authentication { margin-bottom: 16px; }
.toolbar, .authentication { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 18px; }
.state { margin-left: auto; color: var(--oc-muted); }
.state.error { color: var(--oc-danger); }
.state.listening, .saved { color: var(--oc-success); }
.saved { margin-left: 12px; }
.addresses, .limits { display: grid; align-items: end; gap: 0 14px; }
.addresses { grid-template-columns: minmax(0, 2fr) minmax(0, 1fr); }
.limits { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.el-input-number { width: 100%; }
.el-form-item :deep(.el-form-item__label) { height: auto; line-height: 1.5; }
.authentication .el-checkbox { height: auto; margin-right: 0; }
.authentication :deep(.el-checkbox__label) { white-space: normal; line-height: 1.6; }
.identity { border-top: 1px solid var(--oc-border); margin-top: 20px; }
.identity > .el-button { margin-top: 10px; }
@media (max-width: 480px) {
  .limits { grid-template-columns: minmax(0, 1fr); }
}
</style>
