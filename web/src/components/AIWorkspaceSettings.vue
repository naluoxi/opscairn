<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { aiWorkspaceApi, type WorkspaceConfig, type WorkspaceNetwork, type WorkspaceRegistration, type WorkspaceStatus } from '@/apis/aiWorkspace'
import { bytes, percent } from '@/apis/monitoring'
import { locale, tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { workspaceEndpoint, workspaceInstallCommand } from '@/utils/aiWorkspace'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import AIWorkspaceManager from './AIWorkspaceManager.vue'
import CollectionState from './CollectionState.vue'

const route = useRoute()
const status = ref<WorkspaceStatus>()
const form = ref<WorkspaceConfig>()
const draftRevision = ref('')
const loading = ref(false)
const issuing = ref(false)
const revoking = ref(false)
const saving = ref(false)
const busy = computed(() => issuing.value || revoking.value || saving.value)
const saved = ref(false)
const loadError = ref('')
const error = ref('')
const registration = ref<WorkspaceRegistration>()
const upgrade = ref(false)
const endpoint = ref('')
const command = computed(() => registration.value
  ? workspaceInstallCommand(registration.value.panel_tag, new URL(location.origin), upgrade.value, endpoint.value)
  : '')
const commandPanel = ref<HTMLElement>()
const { copy, state, reset } = useCopyFeedback()
const { copy: copyToken, state: tokenState, reset: resetToken } = useCopyFeedback()
const limits = [
  ['cpu', 'settings.aiWorkspace.cpu', 1, 64],
  ['memory_mib', 'settings.aiWorkspace.memory', 256, 131072],
  ['disk_gib', 'settings.aiWorkspace.disk', 1, 1024],
  ['task_timeout_seconds', 'settings.aiWorkspace.timeout', 10, 86400],
  ['max_concurrent', 'settings.aiWorkspace.concurrency', 1, 128],
  ['total_disk_gib', 'settings.aiWorkspace.budget', 1, 65536],
  ['idle_minutes', 'settings.aiWorkspace.idle', 1, 1440],
  ['retention_days', 'settings.aiWorkspace.retention', 0, 3650],
] as const
function networkOf(config?: WorkspaceConfig): WorkspaceNetwork {
  const n = config?.network
  return {
    mode: n?.mode ?? 'open',
    rules: (n?.rules ?? []).map(r => ({ ip: r.ip, protocol: r.protocol, ports: r.ports, note: r.note ?? '' })),
    variables: (n?.variables ?? []).map(v => ({ name: v.name, value: v.value })),
  }
}
function matches(config?: WorkspaceConfig) {
  return !!form.value?.sparse === !!config?.sparse
    && limits.every(([key]) => form.value?.[key] === config?.[key])
    && JSON.stringify(networkOf(form.value)) === JSON.stringify(networkOf(config))
}
const network = computed(() => form.value?.network)
const modes = ['open', 'restricted', 'offline'] as const
const dirty = computed(() => !!form.value && !matches(status.value?.config))
const conflict = computed(() => dirty.value && draftRevision.value !== status.value?.config_revision)
const pending = computed(() => status.value?.registered &&
  (status.value.resources.config_pending || status.value.applied_revision !== status.value.config_revision))
const appliedNetwork = computed(() => networkOf(status.value?.applied_config))
const changedAllocation = computed(() => status.value?.applied_config &&
  !!status.value.applied_config.sparse !== !!status.value.config.sparse)
const changedNetwork = computed(() => JSON.stringify(appliedNetwork.value) !== JSON.stringify(networkOf(status.value?.config)))
const changedLimits = computed(() => limits.filter(([key]) =>
  status.value?.applied_config && status.value.applied_config[key] !== status.value.config[key]))
const reserved = /^(?:(?:HOME|TMPDIR|PATH|PWD|SHELL|ENV|BASH_ENV|BASHOPTS|SHELLOPTS|IFS|GODEBUG|GOTRACEBACK)$|(?:EXECD|OPENSANDBOX|OPSCAIRN|LD|JUPYTER)_)/i
function validIP(ip: string) {
  if (/^[0-9a-f:]+$/i.test(ip) && ip.includes(':')) {
    try {
      const host = new URL('http://[' + ip + ']').hostname
      return !/^\[(?:::1?\]|::ffff:|fe[89ab]|ff)/i.test(host)
    } catch { return false }
  }
  const parts = ip.split('.')
  return parts.length === 4 && parts.every(v => String(Number(v)) === v && /^\d+$/.test(v) && Number(v) <= 255)
    && parts[0] !== '127' && !ip.startsWith('169.254.') && Number(parts[0]) < 224 && ip !== '0.0.0.0'
}
function validPorts(ports: string) {
  let previous = 0
  return ports.length <= 128 && ports.split(',').every(item => {
    if (!/^[1-9]\d{0,4}(-[1-9]\d{0,4})?$/.test(item)) return false
    const [low, high = low] = item.split('-').map(Number)
    const ok = low > previous && high >= low && high <= 65535 && ![53, 853].some(p => low <= p && high >= p)
    previous = high
    return ok
  })
}
const invalid = computed(() => {
  const draft = form.value
  if (!draft) return ''
  for (const [key, label, min, max] of limits) {
    const n = draft[key]
    if (!Number.isInteger(n) || n < min || n > max)
      return tr('settings.aiWorkspace.range', { label: tr(label), min, max })
  }
  const n = draft.network
  if (n) {
    if (n.mode === 'offline' && n.rules.length) return tr('settings.aiWorkspace.clearRules')
    for (const r of n.rules) {
      if (!validIP(r.ip) || !validPorts(r.ports) || r.note?.includes('\0') || new TextEncoder().encode(r.note).length > 256)
        return tr('settings.aiWorkspace.badRule')
    }
    const names = new Set(n.variables.map(v => v.name))
    if (names.size !== n.variables.length || n.variables.some(v =>
      !/^[a-zA-Z_][a-zA-Z0-9_]{0,63}$/.test(v.name) || reserved.test(v.name)
      || v.value.includes('\0') || new TextEncoder().encode(v.value).length > 4096)
      || new TextEncoder().encode(n.variables.map(v => v.name + v.value).join('')).length > 16384)
      return tr('settings.aiWorkspace.badEnv')
  }
  return draft.total_disk_gib < draft.disk_gib ? tr('settings.aiWorkspace.lowBudget') : ''
})
useSettingsDraft(() => dirty.value, () => busy.value)

const health = computed(() => {
  const node = status.value
  if (node?.protocol && !node.compatible) return tr('settings.aiWorkspace.incompatible')
  if (!node?.online) return tr('assets.hostsView.offline')
  if (node.resources.config_pending) return tr('settings.aiWorkspace.writeFailed')
  if (pending.value) return tr('settings.aiWorkspace.syncing')
  if (!node.resources.ready) return tr('settings.aiWorkspace.unavailable')
  return tr('assets.hostsView.online')
})
function usage(used: number, total: number) {
  return total > 0 ? `${bytes(used * 1048576)} / ${bytes(total * 1048576)}` : '—'
}
const metrics = computed(() => {
  const node = status.value
  if (!node?.online || !node.compatible) return []
  const r = node.resources
  const active = node.applied_config ?? node.config
  return [
    ['CPU', percent(r.cpu_percent)],
    [tr('monitoring.workspaceStatus.neiCun'), usage(r.memory_used_mib, r.memory_total_mib)],
    [tr('monitoring.workspaceStatus.ciPan'), usage(r.disk_used_mib, r.disk_total_mib)],
    [tr('settings.ws.free'), bytes((r.disk_total_mib - r.disk_used_mib) * 1048576)],
    [tr('settings.aiWorkspace.reserved'), `${r.reserved_gib} / ${active.total_disk_gib} GiB`],
    [tr('settings.aiWorkspace.tasks'), `${r.active_tasks} / ${active.max_concurrent}`],
    [tr('settings.aiWorkspace.running'), r.running],
    [tr('settings.aiWorkspace.volumes'), r.volumes],
  ]
})
watch(command, reset)
watch(registration, (next, _old, cleanup) => {
  resetToken()
  if (!next) return
  const timer = setTimeout(() => { registration.value = undefined }, Date.parse(next.expires_at) - Date.now())
  cleanup(() => clearTimeout(timer))
})
watch(form, () => {
  saved.value = false
  error.value = ''
}, { deep: true, flush: 'sync' })

function workspaceError(cause: unknown, registration = false) {
  const code = (cause as { response?: { data?: { code?: string } } }).response?.data?.code
  switch (code) {
    case 'access_denied': return tr('navigation.router.forbidden')
    case 'settings_unavailable': return tr(registration ? 'settings.aiWorkspace.mtls' : 'settings.aiWorkspace.unavailable')
    case 'invalid_setting': return tr('settings.sshProtection.invalidLimits')
    case 'setting_changed': return tr('settings.mcp.conflict')
    default: return formError(cause)
  }
}

function resetDraft(next: WorkspaceStatus) {
  draftRevision.value = next.config_revision
  form.value = next.registered ? { ...next.config, sparse: !!next.config.sparse, network: networkOf(next.config) } : undefined
}

async function load() {
  if (loading.value || busy.value) return
  loading.value = true
  try {
    const next = await aiWorkspaceApi.status()
    if (next.identity !== status.value?.identity || (next.online && !status.value?.online && next.compatible))
      registration.value = undefined
    // An incoming snapshot must never silently rebase a dirty retention policy.
    const changed = draftRevision.value !== next.config_revision || !!form.value !== next.registered
    if (changed && (!next.registered || !dirty.value || matches(next.config))) {
      resetDraft(next)
    }
    status.value = next
    loadError.value = ''
  } catch (cause) {
    loadError.value = workspaceError(cause)
  } finally {
    loading.value = false
  }
}

async function register(existing: boolean) {
  if (busy.value || loading.value) return
  if (location.protocol !== 'https:' && !['localhost', '127.0.0.1', '[::1]'].includes(location.hostname)) {
    error.value = tr('settings.aiWorkspace.https')
    return
  }
  issuing.value = true
  const startedOn = route.name
  upgrade.value = existing
  registration.value = undefined
  error.value = ''
  try {
    const next = await aiWorkspaceApi.register()
    endpoint.value = existing ? '' : workspaceEndpoint(next, new URL(location.origin))
    // A short section can be visible while the previous settings route is active.
    if (route.name === startedOn || route.name === 'ai-workspace-settings') registration.value = next
  } catch (cause) {
    error.value = workspaceError(cause, true)
  } finally {
    issuing.value = false
  }
}

async function revoke() {
  const identity = status.value?.identity
  if (!identity || busy.value || loading.value || dirty.value) return
  revoking.value = true
  error.value = ''
  try {
    const confirmed = await confirmDialog(tr('settings.aiWorkspace.revokeHint'), tr('settings.aiWorkspace.revoke'), {
      tone: 'danger', type: 'warning', closeOnClickModal: false, confirmButtonText: tr('settings.aiWorkspace.revoke'),
    }).then(() => true, () => false)
    if (!confirmed) return
    await aiWorkspaceApi.revoke(identity)
    registration.value = undefined
    status.value = undefined
    form.value = undefined
  } catch (cause) {
    error.value = workspaceError(cause)
  } finally {
    revoking.value = false
  }
  await load()
}

async function save() {
  if (!form.value || !status.value || !dirty.value || conflict.value || invalid.value || loading.value || busy.value) return
  saving.value = true
  error.value = ''
  try {
    const days = form.value.retention_days
    const current = status.value.config.retention_days
    if (days && (!current || days < current)) {
      const proceed = await confirmDialog(tr('settings.aiWorkspace.deleteWarning', { days }), tr('settings.aiWorkspace.retention'), {
        tone: 'danger', type: 'warning', closeOnClickModal: false, confirmButtonText: tr('settings.iconServiceSettings.save'),
      }).then(() => true, () => false)
      if (!proceed) return
    }
    status.value = await aiWorkspaceApi.save(form.value, draftRevision.value)
    resetDraft(status.value)
    saved.value = true
    loadError.value = ''
  } catch (cause) {
    error.value = workspaceError(cause)
    if ((cause as { response?: { status?: number } }).response?.status === 409) {
      saving.value = false
      await load()
    }
  } finally {
    saving.value = false
  }
}

onMounted(() => void load())
watch(() => route.name, (name, _, cleanup) => {
  if (name !== 'ai-workspace-settings') {
    registration.value = undefined
    return
  }
  const timer = setInterval(() => { if (!document.hidden) void load() }, 5000)
  cleanup(() => clearInterval(timer))
}, { immediate: true })
</script>

<template>
  <section class="workspace-settings" :aria-label="tr('settings.aiWorkspace.title')">
    <CollectionState :loading="loading && !status" :error="!status ? loadError : ''" :count="1" @retry="load">
      <div v-if="status && !status.registered" class="status-row">
        <el-button type="primary" :loading="issuing && !upgrade" :disabled="issuing || loading" @click="register(false)">
          {{ tr('settings.aiWorkspace.register') }}
        </el-button>
        <el-button link type="primary" :loading="issuing && upgrade" :disabled="issuing || loading" @click="register(true)">
          {{ tr('settings.aiWorkspace.reenroll') }}
        </el-button>
      </div>
      <div v-else-if="status" class="status-row">
        <strong role="status" :class="{ ready: status.online && status.compatible && status.resources.ready }">{{ health }}</strong>
        <span v-if="status.version">Sandbox Connector {{ status.version }}</span>
        <span v-if="status.protocol">{{ tr('settings.aiWorkspace.protocol', { version: status.protocol }) }}</span>
        <span v-if="!status.online && status.last_seen_at">
          {{ tr('monitoring.dashboardView.zuiHouZaiXian', { date: new Date(status.last_seen_at).toLocaleString(locale, { hour12: false }) }) }}
        </span>
        <AIWorkspaceManager :disabled="!status.online || !status.resources.ready || !status.compatible" @changed="load" />
        <el-button link type="primary" class="push" :disabled="loading || busy" @click="load">{{ tr('assets.agentEnrollment.refreshStatus') }}</el-button>
        <el-button link type="primary" :loading="issuing" :disabled="loading || busy" @click="register(true)">{{ tr('settings.aiWorkspace.reenroll') }}</el-button>
        <el-button link type="danger" :loading="revoking" :disabled="loading || busy || dirty || !status.identity" @click="revoke">{{ tr('settings.aiWorkspace.revoke') }}</el-button>
      </div>
      <div v-if="registration" ref="commandPanel" class="command">
        <div class="status-row">
          <strong>{{ tr(upgrade ? 'settings.aiWorkspace.reenroll' : 'settings.aiWorkspace.register') }}</strong>
          <span>{{ tr('assets.agentEnrollment.youXiaoZhi', { date: new Date(registration.expires_at).toLocaleString(locale, { hour12: false }) }) }}</span>
          <el-button link class="push" @click="registration = undefined">{{ tr('assets.assetEditor.close') }}</el-button>
        </div>
        <label class="endpoint">
          {{ tr('settings.aiWorkspace.endpoint') }}
          <el-input v-model="endpoint" dir="ltr" :placeholder="upgrade ? tr('settings.aiWorkspace.keepEndpoint') : 'agent.example.com:9091'" />
        </label>
        <pre v-if="command" dir="ltr" tabindex="0">{{ command }}</pre>
        <p v-else class="oc-state-error" role="alert">{{ tr('settings.aiWorkspace.invalidEndpoint') }}</p>
        <div class="status-row">
          <el-button type="primary" :disabled="!command" @click="copy(command, commandPanel)">
            {{ tr(state === 'copied' ? 'assets.agentEnrollment.copied' : 'assets.agentEnrollment.copyAnZhuangMingLing') }}
          </el-button>
          <el-button @click="copyToken(registration.token, commandPanel)">
            {{ tr(tokenState === 'copied' ? 'assets.agentEnrollment.copied' : 'settings.aiWorkspace.copyToken') }}
          </el-button>
          <span>{{ tr('settings.aiWorkspace.pasteToken') }}</span>
        </div>
        <p v-if="state === 'failed' || tokenState === 'failed'" class="oc-state-error" role="alert">{{ tr('settings.sshGateway.copyFailed') }}</p>
        <el-input v-if="tokenState === 'failed'" :model-value="registration.token" readonly type="password" show-password />
      </div>
      <template v-if="status?.registered && form">
        <dl v-if="metrics.length" class="metrics">
          <div v-for="[label, value] in metrics" :key="label">
            <dt>{{ label }}</dt>
            <dd>{{ value }}</dd>
          </div>
        </dl>
        <div v-if="pending" class="pending" role="status">
          {{ tr('settings.aiWorkspace.pending') }}
          <details v-if="status.applied_config && (changedLimits.length || changedNetwork || changedAllocation)">
            <summary>{{ tr('settings.aiWorkspace.applied') }}</summary>
            <div v-for="[key, label] in changedLimits" :key="key">{{ tr(label) }} · {{ status.applied_config[key] }}</div>
            <div v-if="changedAllocation">{{ tr('settings.ws.allocation') }} · {{ tr(status.applied_config.sparse ? 'settings.ws.sparse' : 'settings.ws.full') }}</div>
            <template v-if="changedNetwork">
              <div>{{ tr('settings.aiWorkspace.network') }} · {{ tr(`settings.aiWorkspace.${appliedNetwork.mode}`) }}</div>
              <div v-for="(rule, i) in appliedNetwork.rules" :key="i">{{ rule.ip }} · {{ rule.protocol.toUpperCase() }} · {{ rule.ports }}</div>
              <div>{{ tr('settings.aiWorkspace.env') }} · {{ appliedNetwork.variables.map(v => v.name).join(', ') || '—' }}</div>
            </template>
          </details>
        </div>
        <el-form label-position="top" :disabled="saving || revoking" @submit.prevent="save">
          <template v-for="(section, index) in [limits.slice(0, 4), limits.slice(4)]" :key="index">
            <h3>{{ tr(index === 0 ? 'settings.aiWorkspace.workspace' : 'settings.aiWorkspace.node') }}</h3>
            <div class="fields">
              <el-form-item v-for="[key, label, min, max] in section" :key="key" :label="tr(label)">
                <el-input-number v-model="form[key]" :min="min" :max="max" :precision="0" :controls="false" :aria-label="tr(label)" />
              </el-form-item>
            </div>
            <div v-if="!index && status.resources.backend === 'docker'" class="allocation">
              <strong>{{ tr('settings.ws.allocation') }}</strong>
              <el-radio-group v-model="form.sparse" :aria-label="tr('settings.ws.allocation')">
                <el-radio-button :value="false">{{ tr('settings.ws.full') }}</el-radio-button>
                <el-radio-button :value="true">{{ tr('settings.ws.sparse') }}</el-radio-button>
              </el-radio-group>
              <span>{{ tr('settings.ws.newOnly') }}</span>
            </div>
          </template>
          <section v-if="network" class="egress">
            <h3>{{ tr('settings.aiWorkspace.network') }}</h3>
            <el-radio-group v-model="network.mode" :aria-label="tr('settings.aiWorkspace.network')">
              <el-radio-button v-for="mode in modes" :key="mode" :value="mode">{{ tr(`settings.aiWorkspace.${mode}`) }}</el-radio-button>
            </el-radio-group>
            <p>{{ tr(`settings.aiWorkspace.${network.mode}Hint`) }}</p>
            <template v-if="network.mode !== 'offline' || network.rules.length">
              <div class="section-head">
                <h3>{{ tr('settings.aiWorkspace.exceptions') }}</h3>
                <el-button link type="primary" :disabled="network.rules.length >= 64 || network.mode === 'offline'" @click="network.rules.push({ ip: '', protocol: 'tcp', ports: '', note: '' })">+ {{ tr('settings.aiWorkspace.addRule') }}</el-button>
              </div>
              <p class="risk">{{ tr('settings.aiWorkspace.risk') }}</p>
              <div v-for="(rule, i) in network.rules" :key="i" class="rule-row">
                <el-input v-model.trim="rule.ip" placeholder="192.0.2.1" aria-label="IP" />
                <el-select v-model="rule.protocol" aria-label="TCP / UDP">
                  <el-option label="TCP" value="tcp" /><el-option label="UDP" value="udp" />
                </el-select>
                <el-input v-model.trim="rule.ports" placeholder="7890,8000-8010" :aria-label="tr('settings.aiWorkspace.ports')" />
                <el-input v-model="rule.note" :placeholder="tr('settings.aiWorkspace.note')" :aria-label="tr('settings.aiWorkspace.note')" />
                <el-button link type="danger" @click="network.rules.splice(i, 1)">{{ tr('settings.aiWorkspace.remove') }}</el-button>
              </div>
            </template>
            <div class="section-head">
              <h3>{{ tr('settings.aiWorkspace.env') }}</h3>
              <el-button link type="primary" :disabled="network.variables.length >= 64" @click="network.variables.push({ name: '', value: '' })">+ {{ tr('settings.aiWorkspace.addEnv') }}</el-button>
            </div>
            <p>{{ tr('settings.aiWorkspace.envHint') }}</p>
            <div v-for="(v, i) in network.variables" :key="i" class="env-row">
              <el-input v-model.trim="v.name" placeholder="HTTPS_PROXY" :aria-label="tr('settings.aiWorkspace.name')" />
              <el-input v-model="v.value" placeholder="http://192.0.2.1:7890" :aria-label="tr('settings.aiWorkspace.value')" />
              <el-button link type="danger" @click="network.variables.splice(i, 1)">{{ tr('settings.aiWorkspace.remove') }}</el-button>
            </div>
            <p>{{ tr('settings.aiWorkspace.recreate') }}</p>
          </section>
          <p v-if="invalid" class="oc-state-error" role="alert">{{ invalid }}</p>
          <p v-if="conflict" class="oc-state-error" role="alert">{{ tr('settings.mcp.conflict') }}</p>
          <footer class="settings-form-actions">
            <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="saving" :disabled="!dirty || conflict || !!invalid || loading || issuing">
              {{ tr(saved ? 'common.feedback.saved' : 'settings.iconServiceSettings.save') }}
            </el-button>
            <el-button v-if="dirty" @click="resetDraft(status)">{{ tr(conflict ? 'settings.aiWorkspace.reload' : 'workspace.terminalSettings.cancel') }}</el-button>
          </footer>
        </el-form>
      </template>
      <p v-if="(!conflict && error) || (status && loadError)" class="oc-state-error" role="alert">{{ loadError || error }}</p>
    </CollectionState>
  </section>
</template>

<style scoped>
.workspace-settings {
  container-type: inline-size;
  max-width: 1040px;
}
.command, .metrics, .pending {
  margin: 18px 0 0;
}
.command, .pending {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 12px;
  padding: 16px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  font-size: 14px;
}
.endpoint { display: grid; gap: 6px; max-width: 420px; }
.pending { overflow-wrap: anywhere; color: var(--oc-secondary); gap: 6px; line-height: 1.6; }
.pending summary { color: var(--oc-action-ink); cursor: pointer; }
.command pre {
  margin: 0;
  padding: 14px;
  background: var(--oc-bg);
  border-radius: var(--oc-radius-control);
  font: 13px/1.6 var(--oc-mono);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  user-select: all;
}
.status-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 16px;
  color: var(--oc-secondary);
  font-size: 14px;
}
.status-row strong { font-weight: 600; }
.ready { color: var(--oc-success); }
.status-row .el-button { margin-inline-start: 0; }
.status-row .push { margin-inline-start: auto; }
.metrics, .fields {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  align-items: end;
  gap: 16px;
}
.metrics {
  font-size: 13px;
  color: var(--oc-secondary);
}
.metrics dd {
  margin: 6px 0 0;
  font-size: 15px;
  font-variant-numeric: tabular-nums;
  color: var(--oc-text);
}
h3 {
  margin: 24px 0 14px;
  font-size: 15px;
  font-weight: 600;
}
.fields .el-form-item { margin: 0; }
.fields .el-input-number { width: 100%; }
@container (max-width: 800px) {
  .metrics, .fields { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@container (max-width: 340px) {
  .fields { grid-template-columns: minmax(0, 1fr); }
}
.allocation { display: flex; flex-wrap: wrap; gap: 12px; align-items: center; margin-top: 14px; color: var(--oc-secondary); font-size: 13px; }
.egress { margin-block: 24px; border-top: 1px solid var(--oc-border); }
.egress p { color: var(--oc-secondary); font-size: 13px; line-height: 1.65; margin: 8px 0; }
.egress .risk { border-inline-start: 3px solid var(--oc-warning, #d08417); padding-inline-start: 10px; }
.section-head { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; margin-top: 20px; }
.section-head h3 { margin: 0; }
.rule-row, .env-row { display: grid; gap: 10px; align-items: center; margin: 12px 0; }
.rule-row { grid-template-columns: minmax(0, 1.3fr) 96px minmax(0, 1fr) minmax(0, 1fr) auto; }
.env-row { grid-template-columns: minmax(0, 1fr) minmax(0, 2fr) auto; }
@container (max-width: 680px) {
  .rule-row { grid-template-columns: minmax(0, 1fr) minmax(96px, 40%); }
  .env-row { grid-template-columns: minmax(0, 1fr); }
  .rule-row .el-button, .env-row .el-button { justify-self: start; }
  .egress :deep(.el-radio-button__inner) { white-space: normal; padding-inline: 8px; }
}
</style>
