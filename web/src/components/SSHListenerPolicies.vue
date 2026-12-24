<script setup lang="ts">
import { isAxiosError } from 'axios'
import { computed, onMounted, onScopeDispose, ref } from 'vue'
import { sshGatewayApi, type GatewayPorts, type SSHListenerPolicy } from '@/apis/sshGateway'
import { tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { sshChannelLabel } from '@/utils/sshServer'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import ResourceSelect from './ResourceSelect.vue'
import SegmentedControl from './SegmentedControl.vue'

const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const policies = ref<SSHListenerPolicy[]>([])
const selected = ref('')
const current = computed(() => policies.value.find(item => item.connection_id === selected.value))
const choices = computed(() => [
  { value: '', label: tr('settings.sshGateway.policyOff') },
  { value: 'no', label: 'no' },
  { value: 'clientspecified', label: 'clientspecified' },
] as const)
const loading = ref(false)
const saving = ref(false)
const needsReload = ref(false)
const saved = ref(false)
const error = ref('')
const controller = new AbortController()
const { signal } = controller

useSettingsDraft(() => false, () => saving.value)

async function load() {
  if (loading.value || signal.aborted) return
  loading.value = true
  error.value = ''
  saved.value = false
  try {
    const { items } = await sshGatewayApi.listenerPolicies(signal)
    if (signal.aborted) return
    policies.value = items ?? []
    if (!selected.value) selected.value = items?.[0]?.connection_id ?? ''
    else if (!current.value) selected.value = ''
    needsReload.value = false
  } catch {
    needsReload.value = true
    error.value = tr('common.forms.requestFailed')
  } finally {
    loading.value = false
  }
}

async function change(mode: GatewayPorts | '') {
  const item = current.value
  if (!item || loading.value || saving.value || needsReload.value || mode === (item.gateway_ports ?? '')) return
  saving.value = true
  saved.value = false
  error.value = ''
  try {
    const warning = mode ? tr('settings.sshGateway.policyRisk', { mode }) : tr('settings.sshGateway.policyRevoke')
    try {
      await confirmDialog(warning, sshChannelLabel(item), {
        tone: 'danger', type: 'warning', confirmButtonText: tr('settings.iconServiceSettings.save'),
      })
    } catch { return }
    if (signal.aborted) return
    const done = await verification.value?.run(async proof => {
      await sshGatewayApi.saveListenerPolicy(item.connection_id, item.version, mode, proof.ticket)
      return true
    })
    if (!done) return
    window.dispatchEvent(new Event('opscairn:ssh-updated'))
    await load()
    saved.value = !needsReload.value && current.value?.connection_id === item.connection_id && (current.value.gateway_ports ?? '') === mode
  } catch (cause) {
    const status = isAxiosError(cause) ? cause.response?.status : undefined
    needsReload.value = !status || status >= 500 || status === 409
    if (status === 409) error.value = tr('ai.reviewModelSettings.settingsYiGengGaiQingAgainHuiBaoLiu')
    else error.value = formError(cause, tr(needsReload.value ? 'common.forms.unknownOutcome' : 'common.forms.requestFailed'))
  } finally {
    saving.value = false
  }
}

onMounted(load)
onScopeDispose(() => controller.abort())
</script>

<template>
  <div class="policies" :aria-busy="loading || saving">
    <div class="target">
      <ResourceSelect
        v-model="selected" filterable :disabled="saving || loading || needsReload || !policies.length"
        :placeholder="tr('assets.hostsView.connectionFangShi')" :aria-label="tr('assets.hostsView.connectionFangShi')"
        @change="saved = false; error = ''"
      >
        <el-option v-for="item in policies" :key="item.connection_id" :label="sshChannelLabel(item)" :value="item.connection_id" />
      </ResourceSelect>
      <el-button link type="primary" :loading="loading" :disabled="saving" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <div v-if="current" class="policy">
      <h3>GatewayPorts</h3>
      <SegmentedControl
        :model-value="current.gateway_ports ?? ''" :options="choices" :disabled="saving || loading || needsReload"
        aria-label="GatewayPorts" @update:model-value="change"
      />
      <span v-if="saved" class="saved" role="status">{{ tr('common.feedback.saved') }}</span>
    </div>
    <p v-if="error" class="oc-state-error" role="alert">{{ error }}</p>
    <p v-else-if="!policies.length && !loading" class="empty">{{ tr('assets.hostsView.wuAvailableConnection') }}</p>
    <ActionVerificationDialog ref="verification" />
  </div>
</template>

<style scoped>
.target, .policy { display: flex; align-items: center; gap: 10px 14px; }
.oc-resource-select { flex: 1; min-width: 0; }
.policy { flex-wrap: wrap; margin-top: 16px; }
.policies { max-width: 620px; }
</style>
