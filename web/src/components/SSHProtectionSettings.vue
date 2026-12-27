<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { sshGatewayApi } from '@/apis/sshGateway'
import { tr } from '@/i18n'
import { protectionConfig, protectionError } from '@/utils/sshServer'
import { useSSHSettings } from '@/utils/useSSHSettings'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import AppIcon from './AppIcon.vue'
import SegmentedControl from './SegmentedControl.vue'
import SSHBans from './SSHBans.vue'

const bans = ref<InstanceType<typeof SSHBans>>()
const modes = computed(() => [
  { value: 'off', label: tr('settings.sshProtection.off'), hint: tr('settings.sshProtection.offHint') },
  { value: 'observe', label: tr('settings.sshProtection.observe'), hint: tr('settings.sshProtection.observeHint') },
  { value: 'enforce', label: tr('settings.sshProtection.enforce'), hint: tr('settings.sshProtection.enforceHint') },
] as const)
const limits = [
  ['window_minutes', 'settings.sshProtection.window', 1440],
  ['max_failures', 'settings.sshProtection.failures', 100],
  ['max_pending', 'settings.sshProtection.pending', 64],
  ['ban_minutes', 'settings.sshProtection.initial', 43200],
  ['max_ban_minutes', 'settings.sshProtection.maximum', 43200],
  ['repeat_days', 'settings.sshProtection.repeat', 365],
] as const
const { form, dirty, invalid, loading, action, busy, error, confirmed, needsReload, load, update } = useSSHSettings({
  project: protectionConfig, validate: protectionError,
  read: sshGatewayApi.protection, write: sshGatewayApi.saveProtection,
  warning(next, current) {
    const message = [
      next.mode !== current.mode && tr('settings.sshProtection.modeRisk'),
      next.proxy_enabled && (!current.proxy_enabled || next.trusted_proxies.join() !== current.trusted_proxies.join()) &&
        tr('settings.sshProtection.proxyRisk'),
      next.exemptions.some(item => !current.exemptions.includes(item)) && tr('settings.sshProtection.exemptRisk'),
    ].filter(Boolean).join('\n')
    if (message) return { title: tr('settings.sshProtection.confirm'), message }
  },
  changed() { void bans.value?.refresh() },
})
const modeHint = computed(() => modes.value.find(mode => mode.value === form.value?.mode)?.hint)
const receipt = ref<'check' | 'close'>()
watch([confirmed, error], ([ok, failure], _, onCleanup) => {
  receipt.value = ok ? 'check' : failure ? 'close' : undefined
  if (receipt.value) {
    const timer = setTimeout(() => { receipt.value = undefined }, 1500)
    onCleanup(() => clearTimeout(timer))
  }
})
defineExpose({ saving: computed(() => !!action.value || !!bans.value?.busy) })
</script>

<template>
  <div class="login-protection">
    <div class="ssh-form policy" :aria-busy="busy">
      <div class="ssh-heading">
        <h3>{{ tr('settings.sshProtection.mode') }}</h3>
        <el-button link type="primary" :loading="loading" :disabled="!!action || (dirty && !needsReload)" @click="load">
          {{ tr('account.usersView.refresh') }}
        </el-button>
      </div>
      <el-form v-if="form" label-position="top" :disabled="busy || needsReload" @submit.prevent="update('save')">
        <SegmentedControl v-model="form.mode" :options="modes" :aria-label="tr('settings.sshProtection.mode')" />
        <p class="hint">{{ modeHint }}</p>
        <div class="thresholds">
          <el-form-item v-for="[key, label, max] in limits" :key="key" :label="tr(label)">
            <el-input-number
              v-model="form[key]" :min="1" :max="max" :controls="false" :aria-label="tr(label)"
            />
          </el-form-item>
        </div>
        <p class="hint">{{ tr('settings.sshProtection.escalation') }}</p>
        <el-form-item class="networks" :label="tr('settings.sshProtection.exempt')">
          <el-input
            :model-value="form.exemptions.join('\n')" type="textarea" :autosize="{ minRows: 1, maxRows: 4 }"
            :placeholder="tr('settings.sshProtection.addressHint')" spellcheck="false" autocomplete="off"
            @update:model-value="form.exemptions = $event.split('\n')"
          />
        </el-form-item>
        <el-switch v-model="form.proxy_enabled" active-text="PROXY Protocol v1 / v2" aria-label="PROXY Protocol v1 / v2" />
        <template v-if="form.proxy_enabled || invalid === 'settings.sshProtection.invalidProxies'">
          <p class="hint">{{ tr('settings.sshProtection.proxyHint') }}</p>
          <el-form-item class="networks" :label="tr('settings.sshProtection.trusted')" :required="form.proxy_enabled">
            <el-input
              :model-value="form.trusted_proxies.join('\n')" type="textarea" :autosize="{ minRows: 1, maxRows: 4 }"
              :placeholder="tr('settings.sshProtection.addressHint')" spellcheck="false" autocomplete="off"
              @update:model-value="form.trusted_proxies = $event.split('\n')"
            />
          </el-form-item>
        </template>
        <p v-if="invalid" class="oc-state-error" role="alert">{{ tr(invalid) }}</p>
        <footer class="settings-form-actions">
          <el-button
            :type="receipt === 'close' ? 'danger' : 'primary'" native-type="submit" class="oc-save-feedback" :loading="action === 'save'"
            :disabled="!dirty || !!invalid" :aria-label="tr('settings.iconServiceSettings.save')"
          >
            <AppIcon v-if="receipt" :name="receipt" :size="16" />
            <template v-else>{{ tr('settings.iconServiceSettings.save') }}</template>
          </el-button>
          <span class="oc-visually-hidden" role="status">{{ receipt === 'check' ? tr('common.feedback.saved') : '' }}</span>
        </footer>
      </el-form>
      <p v-if="error" role="alert" class="oc-state-error">
        {{ error }}
        <el-button v-if="needsReload" link type="primary" :loading="loading" @click="load">
          {{ tr('settings.iconServiceSettings.reload') }}
        </el-button>
      </p>
    </div>
    <SSHBans ref="bans" />
    <ActionVerificationDialog ref="verification" />
  </div>
</template>

<style scoped>
.login-protection { container-type: inline-size; }
.ssh-form.policy, .ssh-form.policy > .el-form { max-width: 100%; }
.ssh-heading { margin: 0 0 10px; }
.hint { font-size: 13px; color: var(--oc-secondary); line-height: 1.55; margin: 6px 0 0; }
.thresholds {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px 16px;
  margin-top: 14px;
  align-items: end;
}
.thresholds .el-form-item { margin: 0; }
.networks { margin: 14px 0; }
.networks :deep(textarea) { font: 13px/1.65 var(--oc-mono); resize: vertical; }
.networks :deep(textarea::placeholder) { font-family: var(--el-font-family); }
@container (max-width: 550px) {
  .thresholds { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
}
@container (max-width: 315px) {
  .thresholds { grid-template-columns: minmax(0, 1fr); }
}
</style>
