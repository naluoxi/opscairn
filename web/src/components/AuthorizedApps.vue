<script setup lang="ts">
import { onMounted, onScopeDispose, ref } from 'vue'
import { mcpApi, type AuthorizedApp, type AuthorizedApps } from '@/apis/mcp'
import { useMCPResources } from '@/composables/useMCPResources'
import { locale, tr } from '@/i18n'
import { useAuth } from '@/stores/auth'
import { confirmDialog } from '@/utils/dialogs'
import { scopeLabels } from '@/utils/mcp'
import MCPSetup from './MCPSetup.vue'

const { user } = useAuth()
const { hosts, databases } = useMCPResources()
const grants = ref<AuthorizedApps>()
const loading = ref(false)
const revoking = ref('')
const error = ref('')
let request: AbortController | undefined

function date(value: string) {
  return new Date(value).toLocaleString(locale.value, { hour12: false })
}

function showTargets(event: Event, app: AuthorizedApp) {
  if (!(event.target as HTMLDetailsElement).open) return
  if (app.host_ids.length) void hosts.load()
  if (app.database_ids.length) void databases.load()
}

async function load() {
  request?.abort()
  request = new AbortController()
  const { signal } = request
  loading.value = true
  error.value = ''
  try {
    const result = await mcpApi.grants(signal)
    if (!signal.aborted) grants.value = result
  } catch {
    if (!signal.aborted) error.value = tr('common.forms.requestFailed')
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

async function revoke(app: AuthorizedApp) {
  if (revoking.value || loading.value) return
  const hasCertificates = app.scopes?.includes('ssh.certificates')
  try {
    const message = [tr('settings.mcp.revokeHint')]
    if (hasCertificates) message.push(tr('settings.mcp.revokeCertificates'))
    await confirmDialog(message.join(' '), tr('settings.mcp.revokeTitle', { name: app.client_name }), {
      type: 'warning', tone: 'danger', confirmButtonText: tr('settings.mcp.revoke'),
    })
  } catch { return }
  revoking.value = app.id
  error.value = ''
  try {
    await mcpApi.revoke(app.id)
    if (hasCertificates) window.dispatchEvent(new Event('opscairn:ssh-certificates-updated'))
    if (grants.value) grants.value.items = grants.value.items.filter(item => item.id !== app.id)
  } catch (cause) {
    const status = (cause as { response?: { status: number } }).response?.status
    error.value = status && status < 500 ? tr('common.forms.requestFailed') : tr('common.forms.unknownOutcome')
  } finally {
    revoking.value = ''
  }
}

onMounted(() => {
  window.addEventListener('opscairn:mcp-updated', load)
  void load()
})
onScopeDispose(() => {
  request?.abort()
  window.removeEventListener('opscairn:mcp-updated', load)
})
</script>

<template>
  <div class="authorized-apps">
    <div class="intro">
      <p>{{ tr('settings.mcp.appsHint') }}</p>
      <el-button :loading="loading" :disabled="!!revoking" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <p v-else-if="grants && !grants.items.length" class="empty">{{ tr('settings.mcp.empty') }}</p>
    <div v-for="app in grants?.items" :key="app.id" class="grant">
      <details @toggle="showTargets($event, app)">
        <summary>
          <strong><bdi>{{ app.client_name }}</bdi></strong>
          <span v-if="app.last_used_at">{{ tr('account.accountSecurityView.lastUsed') }} {{ date(app.last_used_at) }}</span>
          <span v-else>{{ tr('account.accountSecurityView.notYetShiYong') }}</span>
          <span>{{ tr('settings.mcp.expires') }} {{ date(app.expires_at) }}</span>
        </summary>
        <dl>
          <dt>{{ tr('settings.mcp.clientID') }}</dt>
          <dd><bdi dir="ltr">{{ app.client_id }}</bdi> · {{ app.registration.toUpperCase() }}</dd>
          <dt>{{ tr('settings.mcp.granted') }}</dt>
          <dd>{{ date(app.created_at) }}</dd>
          <dt>{{ tr('settings.mcp.scopes') }}</dt>
          <dd>
            <span v-for="scope in app.scopes" :key="scope">{{ scopeLabels[scope] ? tr(scopeLabels[scope]) : scope }}</span>
          </dd>
          <template v-if="app.all_resources">
            <dt>{{ tr('settings.mcp.resources') }}</dt>
            <dd>{{ tr('settings.mcp.all') }}</dd>
          </template>
          <template v-if="app.host_ids.length">
            <dt>{{ tr('settings.mcp.hosts') }}</dt>
            <dd>
              <span v-for="id in app.host_ids" :key="id">{{ hosts.state.labels?.get(id) }} #{{ id }}</span>
            </dd>
          </template>
          <template v-if="app.database_ids.length">
            <dt>{{ tr('settings.mcp.databases') }}</dt>
            <dd>
              <span v-for="id in app.database_ids" :key="id">{{ databases.state.labels?.get(id) }} #{{ id }}</span>
            </dd>
          </template>
        </dl>
      </details>
      <el-button type="danger" :loading="revoking === app.id" :disabled="loading || !!revoking" @click="revoke(app)">
        {{ tr('settings.mcp.revoke') }}
      </el-button>
    </div>
    <MCPSetup v-if="!error && user?.role !== 'admin' && grants?.ready && grants.origin" :origin="grants.origin" />
  </div>
</template>

<style scoped>
.authorized-apps { max-width: 780px; }
.intro, .grant { display: flex; justify-content: space-between; gap: 14px; }
.intro { align-items: center; }
p { margin: 0; }
.intro p, .empty, summary span, dt { color: var(--oc-muted); }
.intro p { line-height: 1.55; }
.empty, .oc-state-error { margin-top: 12px; }
.grant { padding: 14px 0; border-bottom: 1px solid var(--oc-border); }
details { flex: 1; min-width: 0; overflow-wrap: anywhere; }
summary { cursor: pointer; line-height: 1.8; }
summary::marker { color: var(--oc-muted); }
summary span { display: inline-block; margin-left: 14px; font-size: 13px; }
dl { display: grid; grid-template-columns: fit-content(36%) 1fr; gap: 8px 16px; margin: 12px 0 0 16px; font-size: 13px; }
dd { margin: 0; }
dd span { display: inline-block; margin: 0 6px 4px 0; padding: 2px 6px; border-radius: 4px; background: var(--oc-bg); }
@media (max-width: 640px) {
  .grant { flex-wrap: wrap; }
  details { flex-basis: 100%; }
  summary span { display: block; }
  dl { grid-template-columns: 1fr; gap: 4px; }
}
</style>
