<script setup lang="ts">
import { onMounted, onScopeDispose, ref } from 'vue'
import { sshGatewayApi, type SSHSession } from '@/apis/sshGateway'
import { locale, tr } from '@/i18n'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ all?: boolean }>()
const rows = ref<SSHSession[]>([])
const loading = ref(false)
const disconnecting = ref('')
const error = ref('')
const controller = new AbortController()
const { signal } = controller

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
    await confirmDialog(details.filter(Boolean).join(' · '), title, {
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
    <div class="toolbar">
      <span>{{ tr('settings.sshGateway.sessionsCount', { count: rows.length }) }}</span>
      <el-button :loading="loading" :disabled="!!disconnecting" :aria-label="tr('account.usersView.refresh')" @click="load">
        <template #icon><AppIcon name="refresh" :size="15" /></template>
      </el-button>
    </div>
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <p v-else-if="!loading && !rows.length" class="empty">{{ tr('settings.sshGateway.emptySessions') }}</p>
    <div v-for="row in rows" :key="row.id" class="session">
      <div>
        <strong><bdi>{{ row.username }}</bdi></strong>
        <bdi dir="ltr">{{ row.source_ip }}</bdi>
        <div v-if="target(row)"><bdi>{{ target(row) }}</bdi></div>
        <div class="metadata">
          <time :datetime="row.connected_at">{{ new Date(row.connected_at).toLocaleString(locale) }}</time>
          <span>{{ tr(row.method === 'publickey' ? 'settings.sshGateway.keyAuth' : 'settings.sshGateway.interactive') }}</span>
        </div>
        <code v-if="row.fingerprint" dir="ltr">{{ row.fingerprint }}</code>
      </div>
      <el-button
        link type="danger" :loading="disconnecting === row.id" :disabled="!!disconnecting || loading || !!error"
        @click="disconnect(row)"
      >{{ tr('workspace.rdpSession.duanKaiConnection') }}</el-button>
    </div>
  </div>
</template>

<style scoped>
.toolbar, .session { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px 14px; }
.session { margin-top: 14px; overflow-wrap: anywhere; line-height: 1.65; }
.session + .session { padding-top: 14px; border-top: 1px solid var(--oc-border); }
.session > div { flex: 1 1 310px; min-width: 0; }
.session strong { margin-right: 12px; }
.metadata, .empty, code { color: var(--oc-muted); }
.metadata { display: flex; flex-wrap: wrap; gap: 0 12px; }
code { font: 13px/1.5 var(--oc-mono); }
</style>
