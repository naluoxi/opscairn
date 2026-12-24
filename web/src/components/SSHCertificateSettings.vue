<script setup lang="ts">
import { sshGatewayApi } from '@/apis/sshGateway'
import { tr } from '@/i18n'
import { certificateConfig, certificateConfigError } from '@/utils/sshServer'
import { useSSHSettings } from '@/utils/useSSHSettings'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import SSHCopyValue from './SSHCopyValue.vue'

const { saved, form, dirty, invalid, loading, action, busy, error, confirmed, needsReload, load, update } = useSSHSettings({
  project: certificateConfig, validate: certificateConfigError,
  read: sshGatewayApi.certificateSettings, write: sshGatewayApi.saveCertificateSettings, rotate: sshGatewayApi.rotateCA,
  warning(input, current, rotating) {
    if (rotating || (!input.enabled && current.enabled)) {
      return {
        title: tr(rotating ? 'settings.sshGateway.rotateCA' : 'settings.sshGateway.disableCA'),
        message: tr('settings.sshGateway.revokeAllCertificates'),
      }
    }
  },
  changed(current, previous) {
    if (current.version !== previous.version) window.dispatchEvent(new Event('opscairn:ssh-certificates-updated'))
  },
})

defineExpose({ saving: action })
</script>

<template>
  <div class="ssh-form certificate-settings" :aria-busy="busy">
    <div class="toolbar">
      <el-switch
        v-if="form" v-model="form.enabled" :active-text="tr('settings.sshGateway.enableCA')"
        :aria-label="tr('settings.sshGateway.enableCA')" :disabled="busy || needsReload"
      />
      <el-button link type="primary" :loading="loading" :disabled="!!action || (dirty && !needsReload)" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <el-form v-if="form" label-position="top" :disabled="busy || needsReload" @submit.prevent="update('save')">
      <div class="limits">
        <el-form-item :label="tr('settings.sshGateway.defaultMinutes')">
          <el-input-number v-model="form.default_minutes" :min="1" :max="1440" :controls="false" />
        </el-form-item>
        <el-form-item :label="tr('settings.sshGateway.maxMinutes')">
          <el-input-number v-model="form.max_minutes" :min="1" :max="1440" :controls="false" />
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
      <SSHCopyValue v-if="saved.fingerprint" :label="tr('settings.sshGateway.caFingerprint')" :value="saved.fingerprint" />
      <SSHCopyValue v-if="saved.public_key" :label="tr('settings.sshGateway.caPublicKey')" :value="saved.public_key" />
      <el-button
        type="danger" link :loading="action === 'rotate'" :disabled="dirty || busy || needsReload" @click="update('rotate')"
      >{{ tr('settings.sshGateway.rotateCA') }}</el-button>
    </div>
    <ActionVerificationDialog ref="verification" />
  </div>
</template>
