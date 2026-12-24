<script setup lang="ts">
import { computed, onMounted, onScopeDispose, ref } from 'vue'
import { sshGatewayApi, type SSHTarget, type SSHTargets } from '@/apis/sshGateway'
import { tr, type MessageKey } from '@/i18n'
import { sshConnection } from '@/utils/sshServer'
import AppIcon from './AppIcon.vue'
import ResourceSelect from './ResourceSelect.vue'
import SSHCopyValue from './SSHCopyValue.vue'

const server = ref<SSHTargets>()
const login = ref('')
const current = computed(() => server.value?.items?.find(item => item.login === login.value))
const connection = computed(() => server.value && current.value && sshConnection(server.value, current.value))
const loading = ref(false)
const failed = ref(false)
const availability: Record<SSHTarget['availability'], MessageKey> = {
  online: 'assets.hostsView.online',
  offline: 'assets.hostsView.offline',
  unavailable: 'monitoring.dashboardView.zanUnavailable',
  unknown: 'common.status.unknown',
}
let request: AbortController | undefined

function label(target: SSHTarget) {
  const identity = target.transport === 'agent' ? 'Agent' : ['SSH', target.connection_name, target.remote_user].filter(Boolean).join(' · ')
  return `#${target.host_number}/${target.connection_number} · ${target.host_name} · ${identity}`
}

async function load() {
  request?.abort()
  request = new AbortController()
  const { signal } = request
  loading.value = true
  failed.value = false
  server.value = undefined
  try {
    const result = await sshGatewayApi.targets(signal)
    if (signal.aborted) return
    server.value = result
    if (!login.value) login.value = result.items?.[0]?.login ?? ''
    else if (!current.value) login.value = ''
  } catch {
    if (!signal.aborted) failed.value = true
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

onMounted(() => {
  window.addEventListener('opscairn:ssh-updated', load)
  void load()
})
onScopeDispose(() => {
  window.removeEventListener('opscairn:ssh-updated', load)
  request?.abort()
})
</script>

<template>
  <div :aria-busy="loading">
    <div class="targets">
      <ResourceSelect
        v-model="login" filterable :disabled="loading || !server?.enabled || !server.items?.length"
        :aria-label="tr('assets.hostsView.connectionFangShi')" :placeholder="tr('assets.hostsView.connectionFangShi')"
      >
        <el-option v-for="item in server?.items" :key="item.login" :value="item.login" :label="label(item)" />
      </ResourceSelect>
      <span v-if="current" :class="{ online: current.availability === 'online' }">
        {{ tr(availability[current.availability] ?? 'common.status.unknown') }}
      </span>
      <el-button :loading="loading" :aria-label="tr('account.usersView.refresh')" @click="load">
        <template #icon><AppIcon name="refresh" :size="15" /></template>
      </el-button>
    </div>
    <p v-if="failed" class="oc-state-error" role="alert">{{ tr('common.forms.requestFailed') }}</p>
    <p v-else-if="server && !server.enabled" class="empty">{{ tr('settings.sshGateway.unavailable') }}</p>
    <p v-else-if="server && !server.items?.length" class="empty">{{ tr('assets.hostsView.zanWuAvailableQieYiGrantDeConnection') }}</p>
    <template v-else-if="connection && server">
      <SSHCopyValue :label="tr('settings.sshGateway.login')" :value="connection.login" />
      <SSHCopyValue :label="tr('settings.sshGateway.fingerprint')" :value="server.fingerprint" />
      <SSHCopyValue :label="tr('settings.sshGateway.command')" :value="connection.terminal" />
      <SSHCopyValue label="~/.ssh/config" :value="connection.config" />
    </template>
    <p v-else-if="current" role="alert" class="oc-state-error">{{ tr('settings.sshGateway.invalidConnection') }}</p>
  </div>
</template>

<style scoped>
.targets { display: flex; align-items: center; gap: 12px; color: var(--oc-muted); }
.targets .oc-resource-select { flex: 1; min-width: 0; }
.targets span { max-width: 36%; overflow-wrap: anywhere; }
.online { color: var(--oc-success); }
.empty { color: var(--oc-muted); }
</style>
