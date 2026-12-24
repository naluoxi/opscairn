<script setup lang="ts">
import { computed, onMounted, onScopeDispose, reactive, ref, watch } from 'vue'
import { sshGatewayApi, type SSHTarget, type SSHTargets } from '@/apis/sshGateway'
import { tr, type MessageKey } from '@/i18n'
import {
  allowExternal, isExternalListener, jumpUsername, sshChannelLabel, sshConnection, sshForwardCommand, supportsReverse, type SSHForward,
} from '@/utils/sshServer'
import ResourceSelect from './ResourceSelect.vue'
import SSHCopyValue from './SSHCopyValue.vue'

const server = ref<SSHTargets>()
const login = ref('')
const current = computed(() => server.value?.items?.find(item => item.login === login.value))
const connection = computed(() => server.value && current.value && sshConnection(server.value, current.value))
const modes: Record<'terminal' | 'sftp' | SSHForward['kind'], MessageKey> = {
  terminal: 'account.usersView.terminal',
  sftp: 'settings.sshGateway.sftp',
  local: 'settings.sshGateway.local',
  reverse: 'settings.sshGateway.reverse',
  socks: 'settings.sshGateway.socks',
  stdio: 'settings.sshGateway.stdio',
  jump: 'settings.sshGateway.jump',
}
const mode = ref<keyof typeof modes>('terminal')
const forwarding = computed(() => mode.value !== 'terminal' && mode.value !== 'sftp')
const input = reactive({
  localPort: 15432, address: '127.0.0.1', port: 5432, username: '', listenAddress: '127.0.0.1', listenPort: 8080,
})
const external = computed(() => server.value && current.value && allowExternal(server.value, current.value))
const unavailable = computed(() => {
  const target = current.value
  if (!target || mode.value === 'terminal') return
  if (mode.value === 'sftp') return target.sftp_available ? undefined : 'settings.sshGateway.upgradeAgent'
  if (mode.value === 'reverse') {
    if (supportsReverse(target)) return
    return target.transport === 'agent' ? 'settings.sshGateway.upgradeAgent' : 'settings.sshGateway.needPolicy'
  }
  if (!target.forward_available) return target.transport === 'agent' ? 'settings.sshGateway.upgradeAgent' : 'settings.sshGateway.forwardUnavailable'
})
const command = computed(() => {
  if (!server.value || !current.value) return
  if (mode.value === 'terminal' || mode.value === 'sftp') return connection.value?.[mode.value]
  return sshForwardCommand(server.value, current.value, { ...input, kind: mode.value })
})

watch(login, () => { mode.value = 'terminal' })
watch(mode, kind => {
  input.localPort = kind === 'socks' ? 1080 : 15432
  input.address = '127.0.0.1'
  input.port = kind === 'local' ? 5432 : kind === 'reverse' ? 3000 : 22
  input.listenAddress = '127.0.0.1'
  input.listenPort = 8080
  input.username = ''
})

const loading = ref(false)
const failed = ref(false)
const availability: Record<SSHTarget['availability'], MessageKey> = {
  online: 'assets.hostsView.online',
  offline: 'assets.hostsView.offline',
  unavailable: 'monitoring.dashboardView.zanUnavailable',
  unknown: 'common.status.unknown',
}
let request: AbortController | undefined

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
    if (!external.value && isExternalListener(input.listenAddress)) input.listenAddress = '127.0.0.1'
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
        <el-option v-for="item in server?.items" :key="item.login" :value="item.login" :label="sshChannelLabel(item)" />
      </ResourceSelect>
      <span v-if="current" :class="{ online: current.availability === 'online' }">
        {{ tr(availability[current.availability] ?? 'common.status.unknown') }}
      </span>
      <ResourceSelect
        v-if="connection" v-model="mode" class="command-mode" :aria-label="tr('settings.sshGateway.mode')"
      >
        <el-option v-for="(key, kind) in modes" :key="kind" :value="kind" :label="tr(key)" />
      </ResourceSelect>
      <el-button link type="primary" :loading="loading" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <p v-if="failed" class="oc-state-error" role="alert">{{ tr('common.forms.requestFailed') }}</p>
    <p v-else-if="server && !server.enabled" class="empty">{{ tr('settings.sshGateway.unavailable') }}</p>
    <p v-else-if="server && !server.items?.length" class="empty">{{ tr('assets.hostsView.zanWuAvailableQieYiGrantDeConnection') }}</p>
    <template v-else-if="connection && server && current">
      <SSHCopyValue :label="tr('settings.sshGateway.login')" :value="connection.login" />
      <SSHCopyValue :label="tr('settings.sshGateway.fingerprint')" :value="server.fingerprint" />
      <p v-if="unavailable" role="alert" class="oc-state-error">{{ tr(unavailable) }}</p>
      <template v-else>
        <el-form v-if="forwarding" class="forward" label-position="top" @submit.prevent>
          <template v-if="mode === 'reverse'">
            <el-form-item :label="tr('settings.sshGateway.remoteAddress')">
              <el-input v-if="external" v-model="input.listenAddress" placeholder="127.0.0.1" autocomplete="off" spellcheck="false" />
              <ResourceSelect v-else v-model="input.listenAddress">
                <el-option value="127.0.0.1" />
                <el-option value="::1" />
              </ResourceSelect>
            </el-form-item>
            <el-form-item :label="tr('settings.sshGateway.remotePort')">
              <el-input-number v-model="input.listenPort" :min="1" :max="65535" :controls="false" />
            </el-form-item>
          </template>
          <el-form-item v-if="mode === 'local' || mode === 'socks'" :label="tr('settings.sshGateway.localPort')">
            <el-input-number v-model="input.localPort" :min="1" :max="65535" :controls="false" />
          </el-form-item>
          <el-form-item v-if="mode !== 'socks'" :label="tr(mode === 'reverse' ? 'settings.sshGateway.clientAddress' : 'settings.sshGateway.targetAddress')">
            <el-input v-model="input.address" placeholder="127.0.0.1" autocomplete="off" spellcheck="false" />
          </el-form-item>
          <el-form-item v-if="mode !== 'socks'" :label="tr(mode === 'reverse' ? 'settings.sshGateway.clientPort' : 'settings.sshGateway.targetPort')">
            <el-input-number v-model="input.port" :min="1" :max="65535" :controls="false" />
          </el-form-item>
          <el-form-item v-if="mode === 'jump'" :label="tr('settings.sshGateway.targetUser')" required>
            <el-input v-model="input.username" placeholder="user" autocomplete="off" spellcheck="false" />
          </el-form-item>
        </el-form>
        <p v-if="mode === 'reverse' && isExternalListener(input.listenAddress)" role="alert" class="oc-state-error">
          {{ tr('settings.sshGateway.exposeRisk') }}
        </p>
        <SSHCopyValue v-if="command" :label="tr('settings.sshGateway.command')" :value="command" />
        <p v-else-if="mode !== 'jump' || input.username" class="oc-state-error" role="alert">
          {{ tr(mode === 'jump' && !jumpUsername(input.username) ? 'settings.sshGateway.invalidUser' : 'settings.sshGateway.invalidForward') }}
        </p>
        <SSHCopyValue v-if="mode === 'terminal'" label="~/.ssh/config" :value="connection.config" />
      </template>
    </template>
    <p v-else-if="current" role="alert" class="oc-state-error">{{ tr('settings.sshGateway.invalidConnection') }}</p>
  </div>
</template>

<style scoped>
.targets { display: flex; align-items: center; gap: 12px; color: var(--oc-secondary); }
.targets .oc-resource-select { flex: 1; min-width: 0; }
.targets .command-mode { flex: 0 1 220px; }
.forward { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); align-items: end; gap: 12px; margin-top: 16px; }
.el-form-item { margin: 0; }
.el-form-item :deep(.el-form-item__label) { line-height: 1.5; height: auto; }
.el-input-number { width: 100%; }
.targets > span { max-width: 36%; overflow-wrap: anywhere; font-size: 13px; }
.online { color: var(--oc-success); }
@media (max-width: 750px) {
  .targets { flex-wrap: wrap; }
  .targets .command-mode { flex-basis: 100%; order: 1; }
  .forward { grid-template-columns: minmax(0, 1fr); }
}
</style>
