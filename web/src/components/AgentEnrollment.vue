<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { locale, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  agentEnrollmentApi, agentUpdateActive, agentUpdateLocked,
  type AgentCommand, type AgentEnrollmentStatus, type AgentInstallPlatform, type InstallationCommand,
} from '@/apis/agentEnrollment'
import { confirmDialog, confirmWithCheckbox, useAlertDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { useAuth } from '@/stores/auth'
import CollectionState from './CollectionState.vue'
import AgentDownloadOptions from './AgentDownloadOptions.vue'
import { downloadCommand, downloadOptions, releaseTag } from '@/utils/agentDownload'
import AgentRemoteUpdate from './AgentRemoteUpdate.vue'
import AppIcon from './AppIcon.vue'
import { useCopyFeedback } from '@/utils/useCopyFeedback'

const props = defineProps<{ hostId: string; hostName?: string }>()
const emit = defineEmits<{ busy: [value: boolean]; changed: [] }>()
const showAlert = useAlertDialog()
const { user } = useAuth()
const allowed = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
const status = ref<AgentEnrollmentStatus>()
const platform = ref<AgentInstallPlatform>('linux')
const installation = ref<InstallationCommand>()
const updateCommand = ref<AgentCommand>()
const requestingUpdate = ref(false)
const forceFeedback = ref<'success' | 'failure'>()
const installationExpired = ref(false)
const enrollmentSection = ref<HTMLElement>()
const { state: copyState, copy, reset: resetCopy } = useCopyFeedback()
const loading = ref(false)
const failed = ref(false)
const issuing = ref(false)
const retiring = ref(false)
const clearing = ref(false)
const needsRefresh = ref(false)
const error = ref('')
const remoteBusy = ref(false)
const allowRemoteUpdate = ref(true)
const busy = computed(() => issuing.value || retiring.value || clearing.value || requestingUpdate.value || remoteBusy.value)
const updating = computed(() => agentUpdateActive(status.value?.update_task))
const updateLocked = computed(() => agentUpdateLocked(status.value?.update_task))
const supportsRemoteUpdate = computed(() => ['linux', 'darwin', 'windows'].includes(status.value?.agent_os ?? ''))
const firstUpgrade = computed(() => supportsRemoteUpdate.value && status.value?.update?.command_available &&
  ['unsupported', 'incompatible', 'offline'].includes(status.value.remote_update_state ?? ''))
const replacement = computed(() => !status.value?.bound && Boolean(status.value?.retired_agent_id))
const updateOffer = computed(() => status.value?.update ?? status.value?.force_update)
const download = ref(downloadOptions())
const isRelease = computed(() => releaseTag(status.value?.bound ? updateOffer.value?.version : status.value?.version))
const windows = computed(() => (status.value?.bound ? status.value.agent_os : platform.value) === 'windows')
const preview = computed(() => {
  const command = (updateCommand.value ?? installation.value)?.command ?? ''
  return isRelease.value ? downloadCommand(command, download.value, windows.value) : { command }
})
const forceCommandLabel = computed(() => {
  const offer = status.value?.force_update
  if (!offer) return ''
  return offer.action === 'downgrade'
    ? tr('assets.agentEnrollment.downgradeCommand', { from: status.value?.agent_version, to: offer.version })
    : tr('assets.agentEnrollment.reinstallCommand', { version: offer.version })
})
const windowsArchitectures = computed(() => (status.value?.windows_architectures ?? ['amd64']).map(arch => arch === 'arm64' ? 'ARM64' : 'x64').join(' / '))
const macOSArchitectures = computed(() => (status.value?.macos_architectures ?? []).map(arch => arch === 'arm64' ? 'Apple Silicon' : 'Intel').join(' / '))
const platformNotice = computed(() => {
  if (platform.value === 'darwin') {
    return macOSArchitectures.value ? '' : tr('assets.agentEnrollment.noPackage', { platform: 'macOS' })
  }
  if (platform.value === 'windows') {
    return status.value?.windows_available ? '' : tr('assets.agentEnrollment.noPackage', { platform: 'Windows' })
  }
  return status.value?.platforms.length ? '' : tr('assets.agentEnrollment.noPackage', { platform: 'Linux' })
})
const ready = computed(() => allowed.value && !needsRefresh.value && !failed.value && !preview.value.error && status.value?.configured && !status.value.bound && !platformNotice.value)
let timer: ReturnType<typeof setTimeout> | undefined
let expiryTimer: ReturnType<typeof setTimeout> | undefined
let forceFeedbackTimer: ReturnType<typeof setTimeout> | undefined
let disposed = false

function clearForceFeedback() {
  clearTimeout(forceFeedbackTimer)
  forceFeedback.value = undefined
}

function clearInstallation(expired = false) {
  clearTimeout(expiryTimer)
  installation.value = undefined
  installationExpired.value = expired
  resetCopy()
}

function checkInstallationExpiry(): boolean {
  const command = installation.value
  if (!command) return false
  const remaining = Date.parse(command.expires_at) - Date.now()
  if (!(remaining > 0)) {
    clearInstallation(true)
    return false
  }
  clearTimeout(expiryTimer)
  expiryTimer = setTimeout(checkInstallationExpiry, Math.min(remaining, 2_147_483_647))
  return true
}

async function load(automatic = false) {
  clearTimeout(timer)
  if (disposed || loading.value || !allowed.value || (automatic && needsRefresh.value)) return
  if (busy.value) {
    timer = setTimeout(() => load(true), 5000)
    return
  }
  loading.value = true
  failed.value = false
  try {
    const previous = status.value
    const result = await agentEnrollmentApi.status(props.hostId)
    if (disposed || !allowed.value) return
    const identityChanged = previous && (previous.agent_id !== result.agent_id || previous.retired_agent_id !== result.retired_agent_id)
    if (identityChanged) {
      allowRemoteUpdate.value = true
      download.value = downloadOptions()
    }
    const nextOffer = result.update ?? result.force_update
    if (identityChanged || previous?.remote_update_state !== result.remote_update_state || agentUpdateLocked(result.update_task) ||
      previous?.update?.sha256 !== result.update?.sha256 ||
      previous?.agent_version !== result.agent_version ||
      previous?.agent_os !== result.agent_os || previous?.agent_arch !== result.agent_arch ||
      previous?.force_update?.action !== result.force_update?.action || updateOffer.value?.version !== nextOffer?.version ||
      updateOffer.value?.macos_system_service !== nextOffer?.macos_system_service || !nextOffer?.command_available) {
      updateCommand.value = undefined
      clearForceFeedback()
      resetCopy()
    }
    status.value = result
    needsRefresh.value = false
    if (forceFeedback.value !== 'failure') error.value = ''
    if ((result.bound && installation.value) || identityChanged) {
      clearInstallation()
    } else if (installation.value && !result.pending) {
      clearInstallation(true)
    }
    if (identityChanged || (previous && previous.bound !== result.bound)) emit('changed')
  } catch (cause) {
    failed.value = true
    error.value = formError(cause, tr('assets.agentEnrollment.agentJieRuStatusLoadFailed'))
    const code = (cause as { response?: { status?: number } }).response?.status
    if (code === 401 || code === 403) {
      status.value = undefined
      updateCommand.value = undefined
      clearInstallation()
      needsRefresh.value = true
    }
  } finally {
    loading.value = false
    if (!disposed && !needsRefresh.value) timer = setTimeout(() => load(true), updating.value ? 2000 : 5000)
  }
}

function remotePending(value: boolean) {
  remoteBusy.value = value
  emit('busy', value)
  if (!value && !needsRefresh.value) void load(true)
}

function remoteChanged(change: Partial<AgentEnrollmentStatus>) {
  if (!status.value) return
  status.value = { ...status.value, ...change }
  error.value = ''
  updateCommand.value = undefined
}

async function issue() {
  if (!ready.value || busy.value || loading.value || !status.value) return
  const selected = platform.value
  const disableRemoteUpdate = !allowRemoteUpdate.value
  const replace = Boolean(status.value?.pending)
  const replaceAgentId = status.value.retired_agent_id || undefined
  if (replace) {
    try {
      await confirmDialog(tr('assets.agentEnrollment.againShengChengHouJiuDeJiangShiXiao'), tr('assets.agentEnrollment.againShengChengJieRuMingLing'), { confirmButtonText: tr('assets.agentEnrollment.againShengCheng'), type: 'warning' })
    } catch {
      return
    }
  }
  if (disposed || platform.value !== selected || !ready.value || busy.value || loading.value || status.value?.bound || status.value?.retired_agent_id !== (replaceAgentId ?? '')) return
  issuing.value = true
  emit('busy', true)
  error.value = ''
  clearInstallation()
  try {
    const result = await agentEnrollmentApi.issue(props.hostId, replace, replaceAgentId, selected, disableRemoteUpdate)
    if (disposed || !allowed.value || platform.value !== selected) return
    installation.value = result
    checkInstallationExpiry()
    if (status.value) status.value.pending = true
  } catch (failure) {
    mutationFailed(failure, tr('assets.agentEnrollment.jieRuMingLingShengChengStatusHeShi'))
  } finally {
    issuing.value = false
    emit('busy', false)
  }
}

function mutationFailed(cause: unknown, fallback: string) {
  const code = (cause as { response?: { status?: number } }).response?.status
  needsRefresh.value = true
  clearTimeout(timer)
  if (code === 409) error.value = tr('assets.agentEnrollment.agentStatusYiGengGaiQingHouHeShi')
  else if (!code || code >= 500) error.value = fallback
  else error.value = formError(cause)
  if (code === 401 || code === 403) {
    status.value = undefined
    clearInstallation()
    failed.value = true
  }
}

async function clearMonitoringData() {
  const agentId = status.value?.retired_agent_id
  if (!allowed.value || busy.value || loading.value || needsRefresh.value || !agentId ||
    status.value?.bound || !status.value?.retired_monitoring) return
  try {
    await confirmDialog(tr('assets.agentEnrollment.clearWarning'),
      tr('assets.agentEnrollment.clearTitle', { hostName: props.hostName || props.hostId }), {
        confirmButtonText: tr('assets.agentEnrollment.clearMonitoring'),
        tone: 'danger',
      })
  } catch {
    return
  }
  if (disposed || !allowed.value || busy.value || needsRefresh.value) return
  if (status.value?.bound || status.value?.retired_agent_id !== agentId || !status.value.retired_monitoring) {
    needsRefresh.value = true
    error.value = tr('assets.agentEnrollment.agentStatusYiGengGaiQingHouHeShi')
    return
  }
  clearing.value = true
  emit('busy', true)
  error.value = ''
  try {
    await agentEnrollmentApi.clearMonitoring(props.hostId, agentId)
    if (disposed) return
    status.value = { ...status.value, retired_monitoring: false }
    emit('changed')
  } catch (cause) {
    mutationFailed(cause, tr('assets.agentEnrollment.clearUnknown'))
  } finally {
    clearing.value = false
    emit('busy', false)
    if (!disposed && !needsRefresh.value) await load()
  }
}

async function retire() {
  if (!allowed.value || busy.value || loading.value || needsRefresh.value || updating.value || !status.value?.bound || !status.value.agent_id) return
  const agentId = status.value.agent_id
  const name = props.hostName ? tr('assets.agentEnrollment.de', { hostName: props.hostName }) : tr('assets.agentEnrollment.current')
  let clearMonitoring: boolean
  try {
    clearMonitoring = await confirmWithCheckbox(tr('assets.agentEnrollment.retireMessage'), tr('assets.agentEnrollment.tuiYiAgent', { name }), {
      confirmButtonText: tr('assets.agentEnrollment.tuiYiAgent2'),
      tone: 'danger',
      checkbox: {
        label: tr('assets.agentEnrollment.clearOnRetire'),
        warning: tr('assets.agentEnrollment.clearWarning'),
        confirmText: tr('assets.agentEnrollment.retireAndClear'),
      },
    })
  } catch {
    return
  }
  if (disposed || !allowed.value || busy.value || needsRefresh.value || updating.value) return
  if (status.value?.agent_id !== agentId) {
    needsRefresh.value = true
    error.value = tr('assets.agentEnrollment.agentStatusYiGengGaiQingHouHeShi')
    return
  }
  retiring.value = true
  emit('busy', true)
  error.value = ''
  try {
    await agentEnrollmentApi.retire(props.hostId, agentId, clearMonitoring)
    if (disposed) return
    clearInstallation()
    status.value = { ...status.value, bound: false, pending: false, agent_id: '', retired_agent_id: agentId }
    emit('changed')
  } catch (cause) {
    mutationFailed(cause, tr('assets.agentEnrollment.tuiYiResultWeiConfirmQingStatusHeShi'))
  } finally {
    retiring.value = false
    emit('busy', false)
    if (!disposed && !needsRefresh.value) await load()
  }
}

async function showUpdateCommand() {
  const current = status.value
  const offer = updateOffer.value
  if (!allowed.value || busy.value || updateLocked.value || needsRefresh.value || !current?.bound || !current.agent_version || !offer?.command_available) return
  requestingUpdate.value = true
  updateCommand.value = undefined
  emit('busy', true)
  error.value = ''
  clearForceFeedback()
  resetCopy()
  try {
    const result = await agentEnrollmentApi.updateCommand(
      props.hostId, current.agent_id, current.agent_version, offer.version,
      Boolean(current.force_update), Boolean(firstUpgrade.value && !allowRemoteUpdate.value),
    )
    if (!disposed && allowed.value && status.value === current) {
      updateCommand.value = result
      if (current.force_update) {
        forceFeedback.value = 'success'
        forceFeedbackTimer = setTimeout(clearForceFeedback, 1500)
      }
    }
  } catch (cause) {
    const code = (cause as { response?: { status?: number } }).response?.status
    if (code === 401 || code === 403) {
      status.value = undefined
      updateCommand.value = undefined
    }
    if (code === 409) {
      requestingUpdate.value = false
      await load()
    }
    error.value = formError(cause, tr('assets.agentEnrollment.updateCommandFailed'))
    if (!disposed && current.force_update && status.value === current) forceFeedback.value = 'failure'
  } finally {
    requestingUpdate.value = false
    emit('busy', false)
  }
}

async function copyCommand() {
  const command = updateCommand.value ?? installation.value
  if (!allowed.value || !command || !preview.value.command || (!updateCommand.value && !checkInstallationExpiry())) return
  await copy(preview.value.command, enrollmentSection.value)
  if (command === (updateCommand.value ?? installation.value) && copyState.value === 'failed') {
    void showAlert(tr('assets.agentEnrollment.keYiZaiMingLingYuShouDongCopy'), tr('assets.agentEnrollment.mingLingCopyFailed'))
  }
}

onMounted(() => load())
watch(platform, () => clearInstallation())
watch(() => preview.value.command, resetCopy)
watch(allowRemoteUpdate, () => {
  updateCommand.value = undefined
  clearInstallation()
})
watch(allowed, (permitted) => {
  if (!permitted) {
    download.value = downloadOptions()
    updateCommand.value = undefined
    clearForceFeedback()
    clearInstallation()
  }
})
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
  clearForceFeedback()
  clearInstallation()
})
</script>

<template>
  <CollectionState
    :loading="loading && !status"
    :error="failed ? error || tr('assets.agentEnrollment.agentJieRuStatusLoadFailed') : ''"
    :unavailable="!allowed ? tr('assets.agentEnrollment.wuQuanManageAgent') : ''"
    :count="1"
    @retry="load()"
  >
    <section v-if="status" ref="enrollmentSection" class="agent-enrollment">
      <header class="enrollment-heading">
        <h3 aria-live="polite">{{ status.bound ? tr('assets.agentEnrollment.yiBangDingAgent') : replacement ? tr('assets.agentEnrollment.agentYiTuiYi') : tr('assets.agentEnrollment.jieRuAgent') }}</h3>
        <el-button link type="primary" :loading="loading" :disabled="busy" @click="load()">{{ tr('assets.agentEnrollment.refreshStatus') }}</el-button>
      </header>
      <template v-if="status.bound">
        <p v-if="status.agent_version || (status.agent_os && status.agent_arch) || updating || updateOffer" class="agent-version">
          <span v-if="status.agent_version || (status.agent_os && status.agent_arch) || updating">
            <template v-if="status.agent_version">{{ tr('assets.agentEnrollment.versionReported', { version: status.agent_version }) }}</template>
            <strong v-if="updating && status.update_task">{{ status.agent_version ? ' → ' : '' }}{{ status.update_task.to_version }}</strong>
            <template v-if="status.agent_os && status.agent_arch">{{ status.agent_version || updating ? ' · ' : '' }}{{ status.agent_os }}/{{ status.agent_arch }}</template>
          </span>
          <strong v-if="!updating && status.update">
            {{ tr('assets.agentEnrollment.updateAvailable', { version: status.update.version }) }}
          </strong>
          <el-button
            v-if="status.force_update && !updating"
            class="oc-stable-loading"
            link
            type="primary"
            :loading="requestingUpdate"
            :aria-busy="requestingUpdate"
            :aria-label="forceCommandLabel"
            :disabled="busy || loading || needsRefresh"
            @click="showUpdateCommand"
          >
            <span :class="{ 'command-label-hidden': forceFeedback }">{{ forceCommandLabel }}</span>
            <AppIcon v-if="forceFeedback" :name="forceFeedback === 'success' ? 'check' : 'close'"
              :size="16" class="command-result" :class="{ 'oc-state-error': forceFeedback === 'failure' }" />
          </el-button>
        </p>
        <AgentRemoteUpdate
          v-if="supportsRemoteUpdate && status.remote_update_state"
          :key="status.agent_id"
          :host-id="hostId"
          :host-name="hostName"
          :status="status"
          :disabled="busy || loading || needsRefresh"
          @busy="remotePending"
          @changed="remoteChanged"
          @failure="mutationFailed($event, tr('assets.agentEnrollment.updateUnconfirmed'))"
        />
        <div v-if="status.update && !updateLocked && (firstUpgrade || !updateCommand)" class="manual-update">
          <el-checkbox v-if="firstUpgrade" v-model="allowRemoteUpdate" :disabled="busy || needsRefresh" class="allow-remote-update">
            {{ tr('assets.agentEnrollment.allowAfterUpdate') }}
          </el-checkbox>
          <el-button v-if="status.update.command_available && !updateCommand" type="primary" link :loading="requestingUpdate"
            :disabled="busy || loading || needsRefresh" @click="showUpdateCommand">{{ tr('assets.agentEnrollment.showUpdateCommand') }}</el-button>
          <template v-else-if="!status.update.command_available">{{ tr('assets.agentEnrollment.manualUpdate') }}</template>
        </div>
        <AgentDownloadOptions v-if="updateCommand && isRelease" v-model="download" :windows="windows" :error="preview.error" />
        <template v-if="updateCommand && preview.command">
          <div class="installation-actions">
            <span>{{ tr(!updateOffer?.macos_system_service ? 'assets.agentEnrollment.runUpdateOnHost' : isRelease ? 'assets.agentEnrollment.releaseMacSystemUpdate' : 'assets.agentEnrollment.runMacSystemUpdate') }}</span>
            <el-button type="primary" link class="copy-command" @click="copyCommand">
              <AppIcon v-if="copyState === 'copied'" name="check" :size="14" />
              <span aria-live="polite">{{ copyState === 'copied' ? tr('assets.agentEnrollment.copied') : tr('assets.agentEnrollment.copyUpdateCommand') }}</span>
            </el-button>
          </div>
          <pre class="installation-command" tabindex="0" :aria-label="forceCommandLabel || tr('assets.agentEnrollment.showUpdateCommand')">{{ preview.command }}</pre>
        </template>
        <div class="retire-action">
          <el-button type="danger" plain :loading="retiring" :disabled="busy || loading || needsRefresh || updating" @click="retire">
            {{ tr('assets.agentEnrollment.tuiYiAgent2') }}
          </el-button>
        </div>
      </template>
      <template v-else>
        <SegmentedControl
          v-model="platform"
          :aria-label="tr('assets.agentEnrollment.agentAnZhuangPingTai')"
          :disabled="busy"
          class="installation-platforms"
          :options="[
            { value: 'linux', label: 'Linux' },
            { value: 'windows', label: 'Windows' },
            { value: 'darwin', label: 'macOS' },
          ]"
        />
        <el-alert v-if="!status.configured" :title="status.configuration_error || tr('assets.agentEnrollment.qingXianConfigAnZhuangAddressChanWuDirectory')" type="warning" :closable="false" />
        <el-alert v-else-if="platformNotice" :title="platformNotice" type="warning" :closable="false" />
        <template v-else>
          <p v-if="platform === 'windows'">Windows {{ windowsArchitectures }} · {{ status.version }}<br>{{ tr('assets.agentEnrollment.zaiManageYuanWindowsPowershell5XingMingLing') }}</p>
          <p v-else-if="platform === 'darwin'">
            macOS · {{ macOSArchitectures }} · {{ status.version }}<br>
            {{ isRelease
                ? tr(replacement ? 'assets.agentEnrollment.releaseMacRecovery' : 'assets.agentEnrollment.releaseMacInstallation')
                : tr(replacement ? 'assets.agentEnrollment.runMacRecovery' : 'assets.agentEnrollment.runMacInstallation') }}
          </p>
          <p v-else>Linux · {{ status.platforms.join(' / ') }} · {{ status.version }}</p>
          <el-checkbox v-model="allowRemoteUpdate" :disabled="busy || needsRefresh" class="allow-remote-update">
            {{ tr('assets.agentEnrollment.allowRemoteUpdate') }}
          </el-checkbox>
          <AgentDownloadOptions v-if="isRelease" v-model="download" :windows="windows" :error="preview.error" />
          <el-button type="primary" :loading="issuing" :disabled="!ready || loading || busy" @click="issue">
            {{ status.pending ? tr('assets.agentEnrollment.againShengChengJieRuMingLing') : replacement ? tr('assets.agentEnrollment.shengChengAgainJieRuMingLing') : tr('assets.agentEnrollment.shengChengAnZhuangMingLing') }}
          </el-button>
        </template>
      </template>
      <el-alert v-if="error" :title="error" type="error" :closable="false" class="installation-error" />
      <el-alert v-if="installationExpired" :title="tr('assets.agentEnrollment.anZhuangMingLingYiExpiredAgainShengCheng')" type="warning" :closable="false" class="installation-notice" />
      <template v-if="installation && preview.command">
        <p v-if="replacement" class="replacement-action">{{ tr('assets.agentEnrollment.yunXingMingLingJiangBeiRuCiAsset') }}</p>
        <div class="installation-actions">
          <span>{{ tr('assets.agentEnrollment.youXiaoZhi', { date: new Date(installation.expires_at).toLocaleString(locale, { hour12: false }) }) }}</span>
          <el-button type="primary" link class="copy-command" @click="copyCommand">
            <AppIcon v-if="copyState === 'copied'" name="check" :size="14" />
            <span aria-live="polite">{{ copyState === 'copied' ? tr('assets.agentEnrollment.copied') : replacement ? tr('assets.agentEnrollment.copyAgainJieRuMingLing') : tr('assets.agentEnrollment.copyAnZhuangMingLing') }}</span>
          </el-button>
        </div>
        <pre class="installation-command" tabindex="0" :aria-label="replacement ? tr('assets.agentEnrollment.againJieRuMingLingYuLan') : tr('assets.agentEnrollment.anZhuangMingLingYuLan')">{{ preview.command }}</pre>
      </template>
      <div v-if="replacement && status.retired_monitoring" class="retire-action">
        <el-button type="danger" plain :loading="clearing" :disabled="busy || loading || needsRefresh" @click="clearMonitoringData">
          {{ tr('assets.agentEnrollment.clearMonitoring') }}
        </el-button>
      </div>
    </section>
  </CollectionState>
</template>

<style scoped>
.agent-enrollment h3 {
  margin: 12px 0 16px;
  font-size: 16px;
}

.enrollment-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 16px;
  margin-bottom: 16px;
}

.enrollment-heading h3 {
  margin: 0;
}

.agent-version strong {
  color: var(--oc-text);
  font-weight: 600;
}

.manual-update {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 16px;
  margin-top: 12px;
  color: var(--oc-secondary);
  font-size: 14px;
}

.manual-update .allow-remote-update {
  margin: 0;
}

.retire-action {
  border-top: 1px solid var(--oc-border);
  margin-top: 20px;
  padding-top: 20px;
}

.allow-remote-update {
  display: flex;
  width: fit-content;
  margin-bottom: 8px;
}

.installation-platforms {
  margin-bottom: 16px;
}

.agent-enrollment .replacement-action {
  margin-top: 20px;
}

.agent-enrollment p {
  margin: 0 0 20px;
  overflow-wrap: anywhere;
  color: var(--oc-secondary);
}

.agent-version {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
}

.agent-version .el-button {
  position: relative;
  max-width: 100%;
  white-space: normal;
  text-align: start;
}

.command-label-hidden {
  visibility: hidden;
}

.command-result {
  position: absolute;
  inset: 0;
  margin: auto;
}

.command-result:not(.oc-state-error) {
  color: var(--oc-success);
}

.copy-command {
  min-width: 8em;
}
.installation-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 24px;
  font-size: 13px;
}

.installation-command {
  margin-top: 12px;
  padding: 16px;
  max-height: 240px;
  max-width: 100%;
  overflow: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  line-height: 1.6;
  font-size: 12px;
  background: var(--el-fill-color-light);
}

.installation-error,
.installation-notice {
  margin-top: 16px;
}

@media (max-width: 600px) {
  .enrollment-heading {
    gap: 8px;
  }

  .installation-actions {
    align-items: flex-start;
    flex-direction: column;
    gap: 6px;
  }

  .installation-command {
    padding: 12px;
    font-size: 13px;
  }
}
</style>
