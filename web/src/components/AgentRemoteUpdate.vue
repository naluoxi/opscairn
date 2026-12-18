<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { agentEnrollmentApi, agentUpdateLocked, type AgentEnrollmentStatus } from '@/apis/agentEnrollment'
import { tr, type MessageKey } from '@/i18n'
import { confirmDialog } from '@/utils/dialogs'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  hostId: string
  hostName?: string
  status: AgentEnrollmentStatus
  disabled: boolean
}>()
const emit = defineEmits<{
  busy: [value: boolean]
  changed: [change: Partial<AgentEnrollmentStatus>]
  failure: [cause: unknown]
}>()

const task = computed(() => props.status.update_task)
const submitting = ref<'auto' | 'upgrade' | 'resolve'>()
const receipt = ref<'success' | 'failure'>()
let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false

const remote = computed(() => props.status.remote_update_state)
const locked = computed(() => agentUpdateLocked(task.value))
const preparingManual = computed(() => task.value?.source === 'manual' &&
  task.value.status === 'queued' && task.value.reason === 'preparing_package')
const canUpgrade = computed(() => remote.value === 'available' && !!props.status.update?.sha256 &&
  !!props.status.agent_version && !locked.value && !preparingManual.value)
const paused = computed(() => task.value?.status === 'queued' && task.value.reason === 'rollout_paused')
const reconciling = computed(() => task.value?.status === 'reconciling')
const running = computed(() => submitting.value === 'upgrade' || preparingManual.value || (locked.value && !reconciling.value))
const remoteHint = computed(() => {
  switch (remote.value) {
    case 'disabled': return tr('assets.agentEnrollment.disabledLocally')
    case 'incompatible': return tr('assets.agentEnrollment.templateRequired')
    case 'unsupported': return tr('assets.agentEnrollment.remoteUnsupported')
    case 'offline': return tr('assets.agentEnrollment.agentOffline')
    default: return ''
  }
})
const reasons: Record<string, MessageKey> = {
  offline: 'assets.agentEnrollment.agentOffline',
  busy: 'assets.agentEnrollment.agentBusy',
  download_interrupted: 'assets.agentEnrollment.interrupted',
  update_timeout: 'assets.agentEnrollment.timeout',
  authorization_revoked: 'assets.agentEnrollment.revoked',
  disabled: 'assets.agentEnrollment.disabledLocally',
  superseded: 'assets.agentEnrollment.superseded',
  trial_failed: 'assets.agentEnrollment.trialFailed',
  trial_interrupted: 'assets.agentEnrollment.trialInterrupted',
  checksum_mismatch: 'assets.agentEnrollment.packageInvalid',
  invalid_package: 'assets.agentEnrollment.packageInvalid',
  package_unavailable: 'assets.agentEnrollment.packageUnavailable',
  build_mismatch: 'assets.agentEnrollment.buildMismatch',
  insufficient_space: 'assets.agentEnrollment.insufficientSpace',
}
const taskText = computed(() => {
  const t = task.value
  if (!t) return ''
  if (paused.value) return tr('assets.agentEnrollment.rolloutPaused')
  switch (t.status) {
    case 'queued':
      if (t.reason === 'preparing_package') return tr('assets.agentEnrollment.preparingPackage')
      if (t.reason === 'package_unavailable') return tr('assets.agentEnrollment.packageRetry')
      return tr(t.source === 'automatic' ? 'assets.agentEnrollment.scheduled' : 'assets.agentEnrollment.queued')
    case 'waiting_idle': return tr(t.source === 'automatic' ? 'assets.agentEnrollment.busy' : 'assets.agentEnrollment.queued')
    case 'downloading': {
      const percent = t.size > 0 ? Math.min(100, Math.floor(100 * t.received / t.size)) : 0
      return tr('assets.agentEnrollment.downloading', { percent })
    }
    case 'applying': return tr('assets.agentEnrollment.applying')
    case 'trial': return tr('assets.agentEnrollment.trial')
    case 'committing': return tr('assets.agentEnrollment.committing')
    case 'reconciling': return tr('assets.agentEnrollment.reconciling')
    case 'cancelled': {
      if (t.reason === 'disabled') return ''
      const reason = t.reason && reasons[t.reason]
      return reason ? tr(reason) : tr('common.security.cancelled')
    }
    case 'rolled_back':
    case 'failed': {
      const label = t.status === 'rolled_back'
        ? tr('assets.agentEnrollment.rolledBack', { version: t.from_version })
        : tr('assets.agentEnrollment.upgradeFailed', { version: t.to_version })
      const reason = t.reason && reasons[t.reason]
      return reason ? `${label} ${tr(reason)}` : label
    }
    default: return ''
  }
})

function showReceipt(value: 'success' | 'failure') {
  clearTimeout(timer)
  receipt.value = value
  timer = setTimeout(() => { receipt.value = undefined }, 1500)
}

watch(task, (next, previous) => {
  if (next?.id === previous?.id && next?.status === previous?.status) return
  clearTimeout(timer)
  receipt.value = undefined
  if (!next || previous?.id !== next.id) return
  if (next.status === 'succeeded') {
    showReceipt('success')
  } else if (next.status === 'failed' || next.status === 'rolled_back' ||
    (next.status === 'cancelled' && next.reason === 'package_unavailable')) {
    showReceipt('failure')
  }
})

async function mutate(action: NonNullable<typeof submitting.value>, request: () => Promise<Partial<AgentEnrollmentStatus>>) {
  if (disposed || props.disabled || submitting.value) return
  submitting.value = action
  emit('busy', true)
  try {
    const result = await request()
    if (!disposed) emit('changed', result)
  } catch (cause) {
    if (!disposed) {
      if (action === 'upgrade') showReceipt('failure')
      emit('failure', cause)
    }
  } finally {
    submitting.value = undefined
    if (!disposed) emit('busy', false)
  }
}

function setAutoUpdate(enabled: boolean) {
  if (locked.value) return
  return mutate('auto', () => agentEnrollmentApi.autoUpdate(props.hostId, enabled))
}

async function upgrade() {
  const { agent_id: id, agent_version: from, update } = props.status
  if (!canUpgrade.value || !from || !update?.sha256 || props.disabled) return
  const { version, sha256 } = update
  try {
    await confirmDialog(tr('assets.agentEnrollment.interruptWarning'), tr('assets.agentEnrollment.confirmUpgrade', {
      name: props.hostName || props.hostId, version,
    }), { confirmButtonText: tr('assets.agentEnrollment.updateNow'), type: 'warning', tone: 'danger', closeOnClickModal: false })
  } catch {
    return
  }
  if (!canUpgrade.value || props.status.agent_id !== id || props.status.agent_version !== from ||
    props.status.update?.sha256 !== sha256 || props.status.update.version !== version) return
  receipt.value = undefined
  await mutate('upgrade', async () => ({
    update_task: await agentEnrollmentApi.updateNow(props.hostId, id, from, version, sha256),
  }))
}

async function resolve() {
  const id = props.status.agent_id
  const taskId = task.value?.id
  if (!taskId || !reconciling.value || props.disabled) return
  try {
    await confirmDialog(tr('assets.agentEnrollment.resolveWarning'), tr('assets.agentEnrollment.resolve'), {
      confirmButtonText: tr('assets.agentEnrollment.resolve'), type: 'warning', tone: 'danger', closeOnClickModal: false,
    })
  } catch {
    return
  }
  if (!reconciling.value || props.status.agent_id !== id || task.value?.id !== taskId) return
  await mutate('resolve', async () => ({
    update_task: await agentEnrollmentApi.resolveUpdate(props.hostId, id, taskId),
  }))
}

onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
})
</script>

<template>
  <div class="remote-update">
    <div class="remote-actions">
      <label class="auto-update">
        <el-switch
          :aria-label="tr('assets.agentEnrollment.autoUpdate')"
          :model-value="status.auto_update_enabled"
          :loading="submitting === 'auto'"
          :disabled="disabled || locked"
          @change="setAutoUpdate(Boolean($event))"
        />
        {{ tr('assets.agentEnrollment.autoUpdate') }}
      </label>
      <el-button
        v-if="canUpgrade || running || receipt === 'success'"
        class="oc-stable-loading upgrade-button"
        :plain="!!receipt"
        :type="receipt === 'failure' ? 'danger' : receipt === 'success' ? 'success' : 'primary'"
        :aria-label="tr('assets.agentEnrollment.updateNow')"
        :aria-busy="running"
        :loading="running"
        :disabled="!running && (disabled || !canUpgrade)"
        @click="upgrade"
      >
        <span :class="{ hidden: receipt }">{{ tr('assets.agentEnrollment.updateNow') }}</span>
        <AppIcon v-if="receipt" :name="receipt === 'success' ? 'check' : 'close'" :size="16" class="receipt"
          :class="{ 'oc-state-error': receipt === 'failure' }" />
      </el-button>
      <el-button
        v-if="reconciling" link type="danger" class="oc-stable-loading"
        :loading="submitting === 'resolve'" :disabled="disabled" @click="resolve"
      >{{ tr('assets.agentEnrollment.resolve') }}</el-button>
    </div>
    <div v-if="taskText" role="status" :class="{ 'oc-state-error': paused || task?.status === 'failed' || task?.status === 'rolled_back' }">
      {{ taskText }}
    </div>
    <div v-if="remoteHint && remoteHint !== taskText && !locked">{{ remoteHint }}</div>
  </div>
</template>

<style scoped>
.remote-update {
  display: grid;
  gap: 8px;
  font-size: 13px;
  color: var(--oc-secondary);
  overflow-wrap: anywhere;
}

.remote-actions,
.auto-update {
  display: flex;
  align-items: center;
  gap: 8px;
}

.remote-actions {
  flex-wrap: wrap;
  justify-content: space-between;
  color: var(--oc-text);
  font-size: 14px;
}

.upgrade-button {
  position: relative;
}

.hidden {
  visibility: hidden;
}

.receipt:not(.oc-state-error) {
  color: var(--oc-success);
}

.receipt {
  position: absolute;
  inset: 0;
  margin: auto;
}
</style>
