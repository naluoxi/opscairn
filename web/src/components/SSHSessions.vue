<script setup lang="ts">
import { onMounted, onScopeDispose, ref } from 'vue'
import { sshGatewayApi, type SSHSession } from '@/apis/sshGateway'
import { locale, tr } from '@/i18n'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { hostPort } from '@/utils/sshServer'

const props = defineProps<{ all?: boolean }>()
const rows = ref<SSHSession[]>([])
const loading = ref(false)
const disconnecting = ref('')
const error = ref('')
const controller = new AbortController()
const { signal } = controller

function authentication(method: SSHSession['method']) {
  switch (method) {
    case 'publickey': return tr('settings.sshGateway.keyAuth')
    case 'keyboard-interactive': return tr('settings.sshGateway.interactive')
    case 'certificate': return tr('settings.sshGateway.certificates')
  }
}

function target(session: SSHSession) {
  const transport = session.transport === 'agent' ? 'Agent' : session.transport === 'ssh' ? 'SSH' : ''
  return [
    session.host_number && `#${session.host_number}`, session.host_name,
    session.connection_number && `#${session.connection_number}`, transport, session.remote_user,
  ].filter(Boolean).join(' · ')
}

async function load() {
  if (loading.value || signal.aborted) return
  loading.value = true
  error.value = ''
  try {
    const result = await sshGatewayApi.sessions(signal, !!props.all)
    if (!signal.aborted) rows.value = result.items ?? []
  } catch {
    if (!signal.aborted) error.value = tr('common.forms.requestFailed')
  } finally {
    loading.value = false
  }
}

async function disconnect(session: SSHSession) {
  if (disconnecting.value || loading.value) return
  const title = tr('settings.sshGateway.disconnect', { name: session.username })
  const details = [target(session), session.source_ip, new Date(session.connected_at).toLocaleString(locale.value)]
  try {
    const warning = session.listeners?.length ? tr('settings.sshGateway.disconnectRisk') : ''
    await confirmDialog([details.filter(Boolean).join(' · '), warning].filter(Boolean).join('\n'), title, {
      tone: 'danger', confirmButtonText: tr('workspace.rdpSession.duanKaiConnection'),
    })
  } catch { return }
  if (signal.aborted) return
  disconnecting.value = session.id
  try {
    await sshGatewayApi.disconnect(session.id)
    await load()
  } catch (cause) {
    error.value = formError(cause, tr('common.forms.unknownOutcome'))
  } finally {
    disconnecting.value = ''
  }
}

onMounted(load)
onScopeDispose(() => controller.abort())
</script>

<template>
  <div class="sessions" :aria-busy="loading || !!disconnecting">
    <div class="ssh-heading">
      <h3>{{ tr('settings.sshGateway.sessionsCount', { count: rows.length }) }}</h3>
      <el-button link type="primary" :loading="loading" :disabled="!!disconnecting" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <p v-else-if="!loading && !rows.length" class="empty">{{ tr('settings.sshGateway.emptySessions') }}</p>
    <div v-for="row in rows" :key="row.id" class="ssh-row session">
      <div>
        <strong><bdi>{{ row.username }}</bdi></strong>
        <bdi dir="ltr">{{ row.source_ip }}</bdi>
        <div v-if="target(row)"><bdi>{{ target(row) }}</bdi></div>
        <div class="ssh-meta">
          <time :datetime="row.connected_at">{{ new Date(row.connected_at).toLocaleString(locale) }}</time>
          <span>{{ authentication(row.method) }}</span>
        </div>
        <code v-if="row.fingerprint" dir="ltr">{{ row.fingerprint }}</code>
        <div v-if="row.listeners?.length" class="ssh-meta">
          <span>{{ tr('settings.sshGateway.listeners') }}</span>
          <code v-for="listener in row.listeners" :key="hostPort(listener.address, listener.port)" dir="ltr">
            {{ hostPort(listener.address, listener.port) }}
          </code>
        </div>
      </div>
      <el-button
        link type="danger" :loading="disconnecting === row.id" :disabled="!!disconnecting || loading || !!error"
        @click="disconnect(row)"
      >{{ tr('workspace.rdpSession.duanKaiConnection') }}</el-button>
    </div>
  </div>
</template>

<style scoped>
.session strong { margin-right: 12px; }
.session code { color: var(--oc-secondary); }
</style>
