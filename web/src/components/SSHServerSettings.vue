<script setup lang="ts">
import { computed, ref } from 'vue'
import { sshGatewayApi } from '@/apis/sshGateway'
import { tr } from '@/i18n'
import { useSSHSettings } from '@/utils/useSSHSettings'
import { serverConfig, serverConfigError } from '@/utils/sshServer'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import '@/styles/ssh-settings.css'
import SegmentedControl from './SegmentedControl.vue'
import SSHCertificateSettings from './SSHCertificateSettings.vue'
import SSHCopyValue from './SSHCopyValue.vue'
import SSHListenerPolicies from './SSHListenerPolicies.vue'
import SSHProtectionSettings from './SSHProtectionSettings.vue'
import SSHSessions from './SSHSessions.vue'

const section = ref('config')
const sections = computed(() => [
  { value: 'config', label: tr('settings.sshGateway.configuration') },
  { value: 'protection', label: tr('settings.sshProtection.title') },
  { value: 'policies', label: tr('settings.sshGateway.policies') },
  { value: 'certificates', label: tr('settings.sshGateway.certificates') },
  { value: 'sessions', label: tr('settings.sshGateway.allSessions') },
])
const certificates = ref<InstanceType<typeof SSHCertificateSettings>>()
const protection = ref<InstanceType<typeof SSHProtectionSettings>>()
const { saved, form, dirty, invalid, loading, action, busy, error, confirmed, needsReload, load, update } = useSSHSettings({
  project: serverConfig, validate: serverConfigError,
  read: sshGatewayApi.settings, write: sshGatewayApi.saveSettings, rotate: sshGatewayApi.rotateHostKey,
  warning(input, current, rotating) {
    if (rotating) return { title: tr('settings.sshGateway.rotate'), message: tr('settings.sshGateway.rotateRisk') }
    const message = [
      input.allow_external_listen && !current.allow_external_listen && tr('settings.sshGateway.exposeRisk'),
      current.enabled && tr('settings.sshGateway.updateRisk'),
    ].filter(Boolean).join(' ')
    if (message) return { title: tr('settings.sshGateway.confirmUpdate'), message }
  },
  changed(current, previous) {
    if (current.version !== previous.version || current.state !== previous.state) {
      window.dispatchEvent(new Event('opscairn:ssh-updated'))
    }
  },
})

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
</script>

<template>
  <div class="ssh-settings ssh-server">
    <div class="server-tabs">
      <SegmentedControl
        v-model="section" :options="sections" :aria-label="tr('settings.sshGateway.server')"
        :disabled="!!action || !!certificates?.saving || !!protection?.saving"
      />
    </div>
    <KeepAlive>
      <SSHCertificateSettings v-if="section === 'certificates'" ref="certificates" />
      <SSHProtectionSettings v-else-if="section === 'protection'" ref="protection" />
    </KeepAlive>
    <SSHSessions v-if="section === 'sessions'" all />
    <SSHListenerPolicies v-else-if="section === 'policies'" />
    <div v-else-if="section === 'config'" class="ssh-form" :aria-busy="busy">
      <div class="toolbar">
        <el-switch
          v-if="form" v-model="form.enabled" :active-text="tr('settings.sshGateway.enable')"
          :aria-label="tr('settings.sshGateway.enable')" :disabled="busy || needsReload"
        />
        <span :class="['state', saved?.state]" role="status">{{ state }}</span>
        <el-button link type="primary" :loading="loading" :disabled="!!action || (dirty && !needsReload)" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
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
          <el-checkbox v-model="form.public_key_auth">{{ tr('settings.sshGateway.keyAuth') }}</el-checkbox>
          <el-checkbox v-model="form.keyboard_interactive">{{ tr('settings.sshGateway.interactive') }}</el-checkbox>
          <el-checkbox v-model="form.allow_external_listen">{{ tr('settings.sshGateway.allowExternal') }}</el-checkbox>
        </div>
        <div class="limits">
          <el-form-item :label="tr('settings.sshGateway.idle')">
            <el-input-number v-model="form.idle_minutes" :min="1" :max="1440" :controls="false" />
          </el-form-item>
          <el-form-item :label="tr('settings.sshGateway.maxConnections')">
            <el-input-number v-model="form.max_connections_per_user" :min="1" :max="100" :controls="false" />
          </el-form-item>
        </div>
        <p v-if="invalid" class="oc-state-error" role="alert">{{ tr(invalid) }}</p>
        <footer class="settings-form-actions">
          <el-button class="oc-stable-loading" type="primary" native-type="submit" :loading="action === 'save'" :disabled="!dirty || !!invalid">
            {{ tr('settings.iconServiceSettings.save') }}
          </el-button>
          <span v-if="confirmed" class="saved" role="status">{{ tr('common.feedback.saved') }}</span>
        </footer>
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
.state { color: var(--oc-secondary); font-size: 13px; }
.state.error { color: var(--oc-danger); }
.state.listening { color: var(--oc-success); }
.addresses { display: grid; grid-template-columns: minmax(0, 2fr) minmax(0, 1fr); align-items: end; gap: 0 12px; }
.authentication { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 16px; margin-bottom: 18px; }
.authentication .el-checkbox { height: auto; margin-right: 0; }
.authentication :deep(.el-checkbox__label) { white-space: normal; line-height: 1.6; }
.server-tabs { container-type: inline-size; margin-bottom: 16px; }
@container (max-width: 570px) {
  .server-tabs > .segmented-control { width: 100%; --segment-inline-padding: 3px; }
  /* Keep the first three labels at their natural widths and share the second row equally. */
  .server-tabs :deep(.el-radio-button) { flex: 1 1 auto; min-width: 20%; }
  .server-tabs :deep(.el-radio-button:nth-last-child(-n + 2)) { flex-basis: calc(50% - 2px); }
}
</style>
