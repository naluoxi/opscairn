<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { aiWorkspaceApi, type WorkspaceConfig, type WorkspaceStatus } from '@/apis/aiWorkspace'
import { bytes, percent } from '@/apis/monitoring'
import { locale, tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { workspaceInstallCommand } from '@/utils/aiWorkspace'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import CollectionState from './CollectionState.vue'

const route = useRoute()
const status = ref<WorkspaceStatus>()
const canRegister = computed(() => status.value && (!status.value.registered || !status.value.online || !status.value.compatible))
const form = ref<WorkspaceConfig>()
const loading = ref(false)
const issuing = ref(false)
const saving = ref(false)
const saved = ref(false)
const loadError = ref('')
const error = ref('')
const command = ref('')
const expires = ref('')
const commandPanel = ref<HTMLElement>()
const { copy, state, reset } = useCopyFeedback()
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
const dirty = computed(() => !!form.value && limits.some(([key]) => form.value![key] !== status.value?.config[key]))
const invalid = computed(() => {
  const draft = form.value
  if (!draft) return ''
  for (const [key, label, min, max] of limits) {
    const n = draft[key]
    if (!Number.isInteger(n) || n < min || n > max)
      return tr('settings.aiWorkspace.range', { label: tr(label), min, max })
  }
  return draft.total_disk_gib < draft.disk_gib ? tr('settings.aiWorkspace.lowBudget') : ''
})
useSettingsDraft(() => dirty.value, () => saving.value || issuing.value)

const health = computed(() => {
  const node = status.value
  if (node?.protocol && !node.compatible) return tr('settings.aiWorkspace.incompatible')
  if (!node?.online) return tr('assets.hostsView.offline')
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
  return [
    ['CPU', percent(r.cpu_percent)],
    [tr('monitoring.workspaceStatus.neiCun'), usage(r.memory_used_mib, r.memory_total_mib)],
    [tr('monitoring.workspaceStatus.ciPan'), usage(r.disk_used_mib, r.disk_total_mib)],
    [tr('settings.aiWorkspace.reserved'), `${r.reserved_gib} / ${node.config.total_disk_gib} GiB`],
    [tr('settings.aiWorkspace.tasks'), `${r.active_tasks} / ${node.config.max_concurrent}`],
    [tr('settings.aiWorkspace.running'), r.running],
    [tr('settings.aiWorkspace.volumes'), r.volumes],
  ]
})
watch(command, (_, _old, cleanup) => {
  reset()
  if (!command.value) return
  const timer = setTimeout(() => { command.value = '' }, Date.parse(expires.value) - Date.now())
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
    case 'setting_changed': return tr('settings.sshProtection.conflict')
    default: return formError(cause)
  }
}

async function load() {
  if (loading.value || saving.value || issuing.value) return
  loading.value = true
  try {
    const next = await aiWorkspaceApi.status()
    if (next.registered) {
      if (!status.value?.registered || (next.online && next.compatible)) command.value = ''
      if (!dirty.value && limits.some(([key]) => form.value?.[key] !== next.config[key]))
        form.value = { ...next.config }
    } else {
      form.value = undefined
    }
    status.value = next
    loadError.value = ''
  } catch (cause) {
    loadError.value = workspaceError(cause)
  } finally {
    loading.value = false
  }
}

async function register() {
  if (issuing.value || saving.value || loading.value || !canRegister.value) return
  if (location.protocol !== 'https:' && !['localhost', '127.0.0.1', '[::1]'].includes(location.hostname)) {
    error.value = tr('settings.aiWorkspace.https')
    return
  }
  issuing.value = true
  command.value = ''
  error.value = ''
  try {
    const registration = await aiWorkspaceApi.register()
    expires.value = registration.expires_at
    command.value = workspaceInstallCommand(registration, new URL(location.origin), !!status.value?.registered)
    if (!command.value) error.value = tr('common.forms.requestFailed')
  } catch (cause) {
    error.value = workspaceError(cause, true)
  } finally {
    issuing.value = false
  }
}

async function save() {
  if (!form.value || !status.value || !dirty.value || invalid.value || loading.value || saving.value || issuing.value) return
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
    status.value = await aiWorkspaceApi.save(form.value)
    form.value = { ...status.value.config }
    saved.value = true
    loadError.value = ''
  } catch (cause) {
    error.value = workspaceError(cause)
  } finally {
    saving.value = false
  }
}

onMounted(() => void load())
watch(() => route.name === 'ai-workspace-settings' || !!command.value, (active, _, cleanup) => {
  if (!active) return
  const timer = setInterval(() => { if (!document.hidden) void load() }, 5000)
  cleanup(() => clearInterval(timer))
}, { immediate: true })
</script>

<template>
  <section class="workspace-settings" :aria-label="tr('settings.aiWorkspace.title')">
    <CollectionState :loading="loading && !status" :error="!status ? loadError : ''" :count="1" @retry="load">
      <template v-if="canRegister">
        <el-button type="primary" :loading="issuing" :disabled="loading || saving" @click="register">
          {{ tr(command || status?.registered ? 'assets.agentEnrollment.againShengChengJieRuMingLing' : 'settings.aiWorkspace.register') }}
        </el-button>
        <div v-if="command" ref="commandPanel" class="command">
          <div class="status-row">
            <span>{{ tr('assets.agentEnrollment.youXiaoZhi', { date: new Date(expires).toLocaleString(locale, { hour12: false }) }) }}</span>
            <el-button link type="primary" @click="copy(command, commandPanel)">
              {{ tr(state === 'copied' ? 'assets.agentEnrollment.copied' : 'assets.agentEnrollment.copyAnZhuangMingLing') }}
            </el-button>
          </div>
          <pre dir="ltr" tabindex="0">{{ command }}</pre>
          <p v-if="state === 'failed'" class="oc-state-error" role="alert">{{ tr('settings.sshGateway.copyFailed') }}</p>
        </div>
      </template>
      <template v-if="status?.registered && form">
        <div class="status-row" :class="{ reconnect: canRegister }">
          <strong role="status" :class="{ ready: status.online && status.compatible && status.resources.ready }">{{ health }}</strong>
          <span v-if="status.version">Sandbox Connector {{ status.version }}</span>
          <span v-if="status.protocol">{{ tr('settings.aiWorkspace.protocol', { version: status.protocol }) }}</span>
          <span v-if="!status.online && status.last_seen_at">
            {{ tr('monitoring.dashboardView.zuiHouZaiXian', { date: new Date(status.last_seen_at).toLocaleString(locale, { hour12: false }) }) }}
          </span>
          <el-button link type="primary" :disabled="loading || saving" @click="load">{{ tr('assets.agentEnrollment.refreshStatus') }}</el-button>
        </div>
        <dl v-if="metrics.length" class="metrics">
          <div v-for="[label, value] in metrics" :key="label">
            <dt>{{ label }}</dt>
            <dd>{{ value }}</dd>
          </div>
        </dl>
        <el-form label-position="top" :disabled="saving" @submit.prevent="save">
          <template v-for="(section, index) in [limits.slice(0, 4), limits.slice(4)]" :key="index">
            <h3>{{ tr(index === 0 ? 'settings.aiWorkspace.workspace' : 'settings.aiWorkspace.node') }}</h3>
            <div class="fields">
              <el-form-item v-for="[key, label, min, max] in section" :key="key" :label="tr(label)">
                <el-input-number v-model="form[key]" :min="min" :max="max" :precision="0" :controls="false" :aria-label="tr(label)" />
              </el-form-item>
            </div>
          </template>
          <p v-if="invalid" class="oc-state-error" role="alert">{{ invalid }}</p>
          <footer class="settings-form-actions">
            <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="saving" :disabled="!dirty || !!invalid || loading || issuing">
              {{ tr(saved ? 'common.feedback.saved' : 'settings.iconServiceSettings.save') }}
            </el-button>
            <el-button v-if="dirty" @click="form = { ...status.config }">{{ tr('workspace.terminalSettings.cancel') }}</el-button>
          </footer>
        </el-form>
      </template>
      <p v-if="error || (status && loadError)" class="oc-state-error" role="alert">{{ error || loadError }}</p>
    </CollectionState>
  </section>
</template>

<style scoped>
.workspace-settings {
  container-type: inline-size;
  max-width: 1040px;
}
.command, .metrics, .reconnect {
  margin: 18px 0 0;
}
.command pre {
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
.status-row .el-button { margin-inline-start: auto; }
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
</style>
