<script setup lang="ts">
import { locale, punctuation, tr } from '@/i18n'
import { useReveal } from '@/directives/reveal'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, onBeforeRouteLeave } from 'vue-router'
import { hostApi } from '@/apis/hosts'
import {
  DockerLogsPermissionError,
  dockerApi,
  dockerMessages,
  type DockerAction,
  type DockerContainer,
  type DockerResponse,
} from '@/apis/docker'
import type { Host } from '@/apis/types'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import { formError, isAgentUpdating } from '@/utils/forms'
import { useAlertDialog } from '@/utils/dialogs'
import ResourceSelect from '@/components/ResourceSelect.vue'
import FormDialog from '@/components/FormDialog.vue'
import CollectionState from '@/components/CollectionState.vue'
import AppIcon from '@/components/AppIcon.vue'

const alertDialog = useAlertDialog()
const route = useRoute()
const hosts = ref<Host[]>([])
const hostsLoading = ref(true)
const hostsError = ref('')
const allAssets = 'all'
const selected = ref(allAssets)
const hostChange = ref(0)
const { vReveal, fadeOut, cancelFade } = useReveal()
const host = computed(() => hosts.value.find(item => item.host_id === selected.value))
type DockerRow = DockerContainer & { target: Host; sampled_at?: string }
interface AssetContainers {
  containers: (DockerContainer & { sampled_at?: string })[]
  engine?: DockerResponse
  sampledAt?: string
  truncated?: boolean
  error?: string
  updating?: boolean
  loading?: boolean
}
const assetKey = (target: Host) => `${target.host_id}:${target.agent_id}`
const targetKey = (target: Host, id: string) => `${assetKey(target)}:${id}`
const rowKey = (row: DockerRow) => targetKey(row.target, row.id)
const results = ref<Record<string, AssetContainers>>({})
const assetResult = (target: Host) => results.value[assetKey(target)]
const loading = ref(false)
const busy = ref(false)
const uncertain = ref<Record<string, string>>({})
const controlStatus = ref<{ key: string; text: string }>()
const observations = ref<Record<string, { name: string; status: 'refreshing' | 'unknown' }>>({})
const observationRequests = new Map<string, AbortController>()
const search = ref('')
const confirmation = ref<{ target: Host; item: DockerContainer; action: DockerAction }>()
const confirmOpen = ref(false)
let confirmResult: ((approved: boolean) => void) | undefined
function finishConfirmation(approved: boolean) {
  confirmOpen.value = false
  confirmResult?.(approved)
  confirmResult = undefined
}
const detail = ref<DockerResponse>()
const detailOpen = ref(false)
const detailHost = ref<Host>()
const engineVersion = computed(() => detailHost.value && assetResult(detailHost.value)?.engine?.version)
const logsOpen = ref(false)
const logContainer = ref<DockerRow>()
const logText = ref('')
const logState = ref('')
const tail = ref(200)
const follow = ref(false)
const reading = ref(false)
let listing: AbortController | undefined
let inspecting: AbortController | undefined
let logRequest: AbortController | undefined
const canProbe = (target: Host) => target.online && target.docker_supported && !!target.agent_id
const ready = (target: Host) => {
  const result = assetResult(target)
  return canProbe(target) && !!result?.sampledAt && !result.loading && !result.error
}
const availableHosts = computed(() =>
  hosts.value.filter(target => assetResult(target)?.engine?.code !== 'socket_missing'),
)
async function selectHost(id: string) {
  if (id === selected.value) return cancelFade()
  if (!await fadeOut()) return
  if (busy.value || (id !== allAssets && !availableHosts.value.some(target => target.host_id === id))) return cancelFade()
  selected.value = id
  hostChange.value++
}

const selectedHosts = computed(() => host.value ? [host.value] : availableHosts.value)
const sampledAt = computed(() => selectedHosts.value.some(target => assetResult(target)?.sampledAt))
const truncatedHosts = computed(() => selectedHosts.value.filter(target => assetResult(target)?.truncated))
const assetIssue = (target: Host) =>
  !target.online ? tr('assets.hostsView.offline')
    : !target.docker_supported ? tr('docker.dockerView.agentUnsupported').replace(/^[（(]|[）)]$/g, '')
      : assetResult(target)?.error ?? ''
const selectedIssue = computed(() => {
  if (host.value) return assetIssue(host.value)
  const updating = availableHosts.value.filter(target => assetResult(target)?.updating)
  if (!updating.length) return ''
  return `${updating.map(target => target.name).join(punctuation.value.list)} · ${tr('common.forms.agentUpdating')}`
})
const hasAvailableResult = computed(() => selectedHosts.value.some(ready))
const rows = computed(() => selectedHosts.value.flatMap(target => {
  const result = assetResult(target)
  const list: DockerRow[] = (result?.containers ?? []).map(item => ({
    ...item, target, sampled_at: item.sampled_at ?? result?.sampledAt,
  }))
  for (const [key, observation] of Object.entries(observations.value)) {
    if (!key.startsWith(`${assetKey(target)}:`)) continue
    const id = key.slice(key.lastIndexOf(':') + 1)
    if (!list.some(item => item.id === id)) {
      list.push({ id, target, name: observation.name, image: '', state: 'unknown', health: 'unknown' })
    }
  }
  return list
}))
const visible = computed(() => {
  const query = search.value.trim().toLowerCase()
  return rows.value.filter(item => `${item.name} ${item.image} ${item.target.name}`.toLowerCase().includes(query))
})
const message = (result: DockerResponse) =>
  result.code ? (dockerMessages[result.code] ?? tr('docker.dockerView.dockerStatusCannotConfirmQingRefresh')) : ''
function health(value: string, previous = false) {
  const label = {
    healthy: tr('docker.dockerView.jianKang'),
    unhealthy: tr('docker.dockerView.buJianKang'),
    starting: tr('docker.dockerView.jianChaZhong'),
    not_configured: tr('docker.dockerView.weiConfig'),
  }[value]
  if (!label) return '—'
  return previous ? tr('docker.dockerView.shangCi', { health: label }) : label
}
const fullTime = (value: string) =>
  value
    ? new Date(value).toLocaleString(locale.value, {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      })
    : ''
const stateLabel = (value: string) =>
  ({
    running: tr('docker.dockerView.yunXingZhong'),
    exited: tr('docker.dockerView.yiTingZhi'),
    created: tr('docker.dockerView.yiChuangJian'),
    paused: tr('docker.dockerView.yiZanTing'),
    restarting: tr('docker.dockerView.zhongQiZhong'),
    removing: tr('docker.dockerView.yiChuZhong'),
    dead: tr('docker.dockerView.yiChangTuiChu'),
  })[value]
const stateTone = (value: string) =>
  value === 'running'
    ? 'success'
    : ['restarting', 'paused', 'removing'].includes(value)
      ? 'warning'
      : value === 'dead'
        ? 'danger'
        : 'neutral'
const primaryAction = (item: DockerContainer): DockerAction =>
  ['running', 'paused', 'restarting'].includes(item.state) ? 'stop' : 'start'
const actionLabel = (action: DockerAction) =>
  ({ start: tr('docker.dockerView.qiDong'), stop: tr('docker.dockerView.tingZhi'), restart: tr('docker.dockerView.zhongQi') })[action]
const actionColumnWidth = computed(() => ({
  'zh-CN': 144,
  'zh-TW': 164,
  'ja-JP': 160,
  'ko-KR': 148,
  'en-US': 172,
  'pt-BR': 188,
  'es-ES': 224,
  'de-DE': 244,
  'fr-FR': 252,
})[locale.value])
const controlReason = (item: DockerRow) =>
  !item.target.can_docker_control
    ? tr('docker.dockerView.meiYouContainerKongZhiPermission')
    : observations.value[targetKey(item.target, item.id)]
      ? observations.value[targetKey(item.target, item.id)]?.status === 'refreshing'
        ? tr('docker.dockerView.ongoingRefreshCurrentStatus')
        : tr('docker.dockerView.qingXianRefreshCurrentStatus')
      : busy.value
        ? tr('docker.dockerView.ongoingDengDaiActionResult')
        : !ready(item.target)
          ? tr('docker.dockerView.qingXianRefreshCurrentStatus')
          : ''
const pendingHost = (key: string) =>
  hosts.value.find((item) => key.startsWith(`${item.host_id}:${item.agent_id}:`))
async function refreshPending(key: string) {
  const target = pendingHost(key)
  const name = observations.value[key]?.name
  const id = key.split(':').slice(-1)[0]
  if (busy.value || !target?.agent_id || !name || !id) return
  await refreshCurrent(target, { id, name, image: '', state: 'unknown', health: 'unknown' })
}
async function refreshCurrent(target: Host, item: DockerContainer) {
  if (!target.agent_id) return
  const key = targetKey(target, item.id)
  observationRequests.get(key)?.abort()
  const request = new AbortController()
  observationRequests.set(key, request)
  observations.value[key] = { name: item.name, status: 'refreshing' }
  try {
    const result = await dockerApi.inspect(target.host_id, target.agent_id, item.id, request.signal)
    if (observationRequests.get(key) !== request) return
    if (result.code || result.container?.id !== item.id)
      throw new Error('Current state unavailable')
    const current = assetResult(target)
    if (current) {
      const index = current.containers.findIndex(row => row.id === item.id)
      const observed = { ...result.container, sampled_at: result.sampled_at }
      if (index >= 0) current.containers.splice(index, 1, observed)
      else current.containers.push(observed)
    }
    // This confirms a current observation only. An ambiguous command stays
    // ambiguous internally and is never automatically dispatched again.
    delete observations.value[key]
  } catch {
    if (observationRequests.get(key) === request) {
      observations.value[key] = { name: item.name, status: 'unknown' }
    }
  } finally {
    if (observationRequests.get(key) === request) observationRequests.delete(key)
  }
}

async function loadAsset(target: Host, signal: AbortSignal, refresh: boolean) {
  const key = assetKey(target)
  let engine: DockerResponse | undefined
  try {
    if (!refresh) {
      engine = await dockerApi.status(target.host_id, target.agent_id!, signal)
      if (signal.aborted) return
      if (engine.code) {
        results.value[key] = { engine, containers: [], error: message(engine) }
        if (engine.code === 'socket_missing' && selected.value === target.host_id) selected.value = allAssets
        return
      }
    }
    // List rechecks the socket even when a cached probe reported it missing.
    const result = await dockerApi.list(target.host_id, target.agent_id!, signal)
    if (signal.aborted) return
    if (result.code) {
      const socketMissing = result.code === 'socket_missing'
      results.value[key] = { engine: socketMissing ? result : engine, containers: [], error: message(result) }
      if (socketMissing && selected.value === target.host_id) selected.value = allAssets
      return
    }
    results.value[key] = {
      engine, containers: result.containers ?? [], sampledAt: result.sampled_at, truncated: result.truncated,
    }
    if (refresh) {
      // The list already established availability. Status here only supplies the version.
      const status = await dockerApi.status(target.host_id, target.agent_id!, signal).catch(() => undefined)
      if (!signal.aborted && status?.version) results.value[key]!.engine = status
    }
  } catch (cause) {
    if (signal.aborted) return
    results.value[key] = {
      engine,
      containers: [],
      error: formError(cause, tr('docker.dockerView.dockerReadFailed')),
      updating: isAgentUpdating(cause),
    }
  }
}

async function load(signal: AbortSignal, refresh: boolean) {
  const targets = hosts.value.filter(canProbe)
  for (const target of targets) {
    const key = assetKey(target)
    results.value[key] = { ...(results.value[key] ?? { containers: [] }), loading: true }
  }
  let next = 0
  await Promise.all(Array.from({ length: Math.min(4, targets.length) }, async () => {
    while (!signal.aborted && next < targets.length) {
      await loadAsset(targets[next++]!, signal, refresh)
    }
  }))
}
watch(selected, () => {
  inspecting?.abort()
  logRequest?.abort()
  detailOpen.value = logsOpen.value = false
})

async function inspect(item: DockerRow) {
  const target = item.target
  if (!ready(target) || !target.agent_id) return
  detailHost.value = target
  inspecting?.abort()
  const current = new AbortController()
  inspecting = current
  detail.value = undefined
  detailOpen.value = true
  try {
    const result = await dockerApi.inspect(target.host_id, target.agent_id, item.id, current.signal)
    if (inspecting === current && !current.signal.aborted) detail.value = result
  } catch (cause) {
    if (!current.signal.aborted) {
      detail.value = { code: isAgentUpdating(cause) ? 'agent_updating' : 'unavailable', sampled_at: '' }
    }
  }
}
async function control(item: DockerRow, action: DockerAction) {
  const target = item.target
  if (
    !ready(target) ||
    !target.agent_id ||
    !target.can_docker_control ||
    busy.value ||
    observations.value[targetKey(item.target, item.id)]
  )
    return
  const label = actionLabel(action)
  const key = targetKey(item.target, item.id)
  const title = tr('docker.dockerView.container', { label, name: item.name })
  busy.value = true
  try {
    confirmation.value = { target, item, action }
    confirmOpen.value = true
    const confirmed = await new Promise<boolean>((resolve) => {
      confirmResult = resolve
    })
    if (
      !confirmed ||
      !hosts.value.some(item => assetKey(item) === assetKey(target) && item.can_docker_control)
    )
      return
    controlStatus.value = { key, text: tr('docker.dockerView.ongoingSubmit', { label }) }
    const result = await dockerApi.control(target.host_id, target.agent_id, item.id, action)
    if (result.code === 'outcome_unknown') {
      uncertain.value[key] = item.name
      void alertDialog(tr('docker.docker.actionResultDaiConfirmQingRefreshZhongFuAction'), title)
    } else if (result.code) {
      void alertDialog(message(result), title)
    } else {
      delete uncertain.value[key]
      controlStatus.value = { key, text: tr('docker.dockerView.yiFaQi', { label }) }
    }
    if (result.code) controlStatus.value = undefined
    await refreshCurrent(target, item)
  } catch (cause) {
    controlStatus.value = undefined
    const response = (cause as { response?: { data?: { code?: string } } }).response
    if (!response || response.data?.code === 'outcome_unknown') {
      uncertain.value[key] = item.name
      void alertDialog(tr('docker.docker.actionResultDaiConfirmQingRefreshZhongFuAction'), title)
      await refreshCurrent(target, item)
    } else {
      const code = response.data?.code
      void alertDialog((code && dockerMessages[code]) || formError(cause, tr('docker.dockerView.requestFailed', { label })), title)
    }
  } finally {
    controlStatus.value = undefined
    busy.value = false
  }
}
function openLogs(item: DockerRow) {
  if (!ready(item.target) || !item.target.can_docker_logs) return
  logRequest?.abort()
  logRequest = undefined
  reading.value = false
  logContainer.value = item
  logText.value = ''
  logState.value = ''
  logsOpen.value = true
}
async function readLogs() {
  const item = logContainer.value
  const target = item?.target
  if (!target?.agent_id || !item || reading.value || !target.can_docker_logs || !ready(target)) return
  if (!Number.isInteger(tail.value) || tail.value < 1 || tail.value > 1000) {
    logState.value = tr('docker.dockerView.enter11000xing')
    return
  }
  logRequest?.abort()
  const current = new AbortController()
  logRequest = current
  logText.value = ''
  logState.value = ''
  const following = follow.value
  reading.value = true
  try {
    await dockerApi.logs(
      target.host_id,
      target.agent_id,
      item.id,
      tail.value,
      following,
      current.signal,
      (result) => {
        if (logRequest !== current || current.signal.aborted) return
        if (result.chunk) logText.value += result.chunk
        if (result.done)
          logState.value = result.code
            ? message(result)
            : result.truncated
              ? tr('docker.dockerView.yiDaDao1mibShangXianReadTingZhi')
              : following ? tr('docker.dockerView.shiShiGenSuiYiJieShu') : logText.value ? '' : tr('docker.dockerView.meiYouRiZhi')
      },
    )
  } catch (cause) {
    if (logRequest === current)
      logState.value = current.signal.aborted
        ? tr('docker.dockerView.yiTingZhiRead')
        : cause instanceof DockerLogsPermissionError
          ? cause.message
          : formError(cause, tr('docker.dockerView.riZhiReadZhongDuan'))
  } finally {
    if (logRequest === current) reading.value = false
  }
}
watch(logsOpen, (open) => {
  if (!open) {
    logRequest?.abort()
    logRequest = undefined
    reading.value = false
    logText.value = ''
  }
})
async function loadHosts(initial = false) {
  listing?.abort()
  const request = new AbortController()
  listing = request
  hostsLoading.value = initial
  loading.value = true
  hostsError.value = ''
  try {
    const items = (await hostApi.list(request.signal)).filter(item => item.can_docker_view && item.agent_id)
    if (request.signal.aborted) return
    hosts.value = items
    const keys = new Set(items.filter(canProbe).map(assetKey))
    results.value = Object.fromEntries(Object.entries(results.value).filter(([key]) => keys.has(key)))
    const requested = initial && typeof route.query.host === 'string' ? route.query.host : selected.value
    selected.value = items.some(item => item.host_id === requested) ? requested : allAssets
    hostsLoading.value = false
    await load(request.signal, !initial)
  } catch (cause) {
    if (!request.signal.aborted) hostsError.value = formError(cause, tr('docker.dockerView.assetReadFailed'))
  } finally {
    if (listing === request) hostsLoading.value = loading.value = false
  }
}
onMounted(() => loadHosts(true))
onBeforeRouteLeave(() => !busy.value)
function beforeUnload(event: BeforeUnloadEvent) {
  if (busy.value) {
    event.preventDefault()
    event.returnValue = ''
  }
}
onMounted(() => window.addEventListener('beforeunload', beforeUnload))
onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload))
onBeforeUnmount(() => {
  finishConfirmation(false)
  listing?.abort()
  inspecting?.abort()
  logRequest?.abort()
  for (const request of observationRequests.values()) request.abort()
})
</script>

<template>
  <section class="oc-page docker-page">
    <div class="docker-toolbar oc-list-toolbar">
      <ResourceSelect
        :model-value="selected"
        class="docker-host"
        @update:model-value="selectHost"
        :aria-label="tr('docker.dockerView.dockerAsset')"
        filterable
        :placeholder="tr('docker.dockerView.chooseLinuxAgentAsset')"
        :disabled="busy"
      >
        <el-option :value="allAssets" :label="tr('assets.hostsView.quanBuAsset')" />
        <el-option
          v-for="item in availableHosts"
          :key="item.host_id"
          :value="item.host_id"
          :label="item.name"
        >
          {{ item.name }}<span v-if="assetIssue(item)"> · {{ assetIssue(item) }}</span>
        </el-option>
      </ResourceSelect>
      <el-input
        v-model="search"
        class="docker-search"
        :aria-label="tr('docker.dockerView.shaiXuanContainer')"
        :placeholder="tr('docker.dockerView.shaiXuanContainerNameHuoJingXiang')"
        clearable
      >
        <template #prefix><AppIcon name="search" :size="16" /></template>
      </el-input>
      <span v-if="sampledAt" class="docker-count">
        {{ tr('docker.dockerView.geContainer', { count: rows.length, description: truncatedHosts.length ? '+' : '' }) }}
      </span>
      <el-button class="docker-refresh" :loading="loading" :disabled="busy || loading" @click="loadHosts()">
        <template #icon>
          <AppIcon name="refresh" :size="15" />
        </template>
        {{ tr('docker.dockerView.refresh') }}
      </el-button>
    </div>
    <el-alert
      v-if="selectedIssue && visible.length"
      class="docker-warning"
      :title="`${selectedIssue}${host && rows.length ? tr('docker.dockerView.xiaFangWeiShangCiReadYiJinYong') : ''}`"
      type="warning"
      :closable="false"
      show-icon
    />
    <p v-for="target in truncatedHosts" :key="target.host_id" class="oc-help" role="status">
      {{ target.name }} · {{ tr('docker.dockerView.jinLieChuQian200GeQiYuContainer') }}
    </p>
    <CollectionState
      v-reveal:content.change="{ key: hostChange }"
      :loading="hostsLoading || loading"
      :error="hostsError"
      :unavailable="!visible.length ? selectedIssue : ''"
      :count="visible.length"
      :empty-text="search ? tr('docker.dockerView.meiYouPiPeiDeContainer') : hasAvailableResult ? tr('docker.dockerView.ciEngineMeiYouContainer') : tr('docker.dockerView.dockerCurrentUnavailable')"
      @retry="loadHosts"
    >
      <el-table v-responsive-table :data="visible" :row-key="rowKey" class="docker-table oc-list-surface"
        :style="{ '--docker-image-label': JSON.stringify(tr('docker.dockerView.jingXiang')) }">
        <el-table-column :label="tr('docker.dockerView.container2')" min-width="245" class-name="docker-cell-name oc-mobile-primary">
          <template #default="{ row }">
            <button class="docker-name" :title="row.name" :disabled="!ready(row.target)" @click="inspect(row)">
              {{ row.name }}
            </button>
            <div class="docker-name-meta">
              <span class="docker-id" :title="row.id">{{ row.id.slice(0, 12) }}</span>
            </div>
          </template>
        </el-table-column>
        <el-table-column
          prop="target.name"
          :label="tr('audit.auditPresentation.suoShuAsset')"
          min-width="120"
          show-overflow-tooltip
          class-name="docker-cell-asset"
        />
        <el-table-column
          prop="image"
          :label="tr('docker.dockerView.jingXiang')"
          min-width="210"
          show-overflow-tooltip
          class-name="docker-cell-image"
        >
          <template #default="{ row }">{{ row.image || '—' }}</template>
        </el-table-column>
        <el-table-column :label="tr('docker.dockerView.status')" min-width="158" class-name="docker-cell-state">
          <template #default="{ row }">
            <div class="docker-observation" role="status"
              :title="observations[targetKey(row.target, row.id)] && stateLabel(row.state) && row.sampled_at ? tr('docker.dockerView.shangCiRead', { stateLabel: stateLabel(row.state), time: fullTime(row.sampled_at) }) : undefined">
              <el-button
                v-if="observations[targetKey(row.target, row.id)]?.status === 'unknown'"
                link
                size="small"
                :disabled="busy"
                :aria-label="tr('docker.dockerView.currentStatusDaiHeShiRefreshStatus', { name: row.name })"
                @click="refreshPending(targetKey(row.target, row.id))"
              >{{ tr('docker.dockerView.daiHeShiRefresh') }}</el-button>
              <span v-else-if="controlStatus?.key === targetKey(row.target, row.id)" class="docker-state">{{ controlStatus.text }}</span>
              <span v-else-if="observations[targetKey(row.target, row.id)]" class="docker-state">
                <AppIcon name="refresh" :size="12" class="docker-spin" />{{ tr('docker.dockerView.ongoingRefresh') }}
              </span>
              <span v-else class="docker-state" :class="`tone-${stateTone(row.state)}`">
                <i v-if="stateLabel(row.state)" :class="{ 'oc-status-ripple': row.state === 'running' && ready(row.target) }" aria-hidden="true" />
                {{ stateLabel(row.state) || '—' }}
              </span>
            </div>
          </template>
        </el-table-column>
        <el-table-column :label="tr('docker.dockerView.jianKangJianCha')" width="125" class-name="docker-cell-health">
          <template #default="{ row }">
            <span v-if="observations[targetKey(row.target, row.id)]" class="docker-health oc-muted">
              {{ health(row.health, true) }}
            </span>
            <span
              v-else
              class="docker-health"
              :class="
                row.health === 'healthy'
                  ? 'tone-success'
                  : row.health === 'unhealthy'
                    ? 'tone-danger'
                    : 'tone-neutral'
              "
            >
              {{ health(row.health) }}
            </span>
          </template>
        </el-table-column>
        <el-table-column :label="tr('docker.dockerView.actions')" :width="actionColumnWidth" class-name="docker-cell-actions oc-action-cell">
          <template #default="{ row }">
            <div class="docker-actions">
              <el-tooltip
                :content="!row.target.can_docker_logs ? tr('docker.dockerView.meiYouContainerRiZhiPermission') : tr('docker.dockerView.chaKanContainerRiZhi')"
                placement="top"
              >
                <span>
                  <el-button
                    text
                    size="small"
                    class="docker-logs-action"
                    :disabled="!ready(row.target) || !row.target.can_docker_logs"
                    @click="openLogs(row)"
                  >
                    {{ tr('docker.dockerView.riZhi') }}
                  </el-button>
                </span>
              </el-tooltip>
              <template v-if="row.target.can_docker_control">
                <el-tooltip
                  v-for="action in [primaryAction(row), 'restart'] as const"
                  :key="action"
                  :content="controlReason(row)"
                  :disabled="!controlReason(row)"
                  placement="top"
                >
                  <span>
                    <el-button
                      text
                      size="small"
                      :type="action === 'start' ? 'default' : 'danger'"
                      :disabled="!!controlReason(row)"
                      @click="control(row, action)"
                    >
                      {{ actionLabel(action) }}
                    </el-button>
                  </span>
                </el-tooltip>
              </template>
              <span v-else class="docker-permission">{{ tr('docker.dockerView.wuKongZhiPermission') }}</span>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </CollectionState>
    <ConfirmDialog
      v-model="confirmOpen"
      :title="tr('docker.dockerView.containerDescription', { description: confirmation ? actionLabel(confirmation.action) : '' })"
      :confirm-text="confirmation ? actionLabel(confirmation.action) : tr('docker.dockerView.confirm')"
      :tone="confirmation?.action === 'start' ? 'primary' : 'danger'"
      @confirm="finishConfirmation(true)"
      @cancel="finishConfirmation(false)"
    >
      <template v-if="confirmation">
        <p
          v-if="confirmation.action !== 'start' && confirmation.item.agent_self"
          class="docker-confirm-risk tone-danger"
        >
          {{ tr('docker.dockerView.ciContainerYunXingCurrentAgentDuanManageConnection') }}
        </p>
        <strong class="docker-confirm-name">{{ confirmation.item.name }}</strong>
        <p class="docker-confirm-host">{{ confirmation.target.name }}</p>
        <details class="docker-confirm-id">
          <summary>ID {{ confirmation.item.id.slice(0, 12) }}</summary>
          <code>{{ confirmation.item.id }}</code>
        </details>
        <p
          v-if="
            uncertain[
              `${confirmation.target.host_id}:${confirmation.target.agent_id}:${confirmation.item.id}`
            ]
          "
          class="docker-confirm-risk"
        >
          {{ tr('docker.dockerView.shangCiActionResultRengWeiConfirm') }}
        </p>
        <p v-if="confirmation.action !== 'start'" class="docker-confirm-risk">
          {{ tr('docker.dockerView.zuiDuoDengDai10MiaoShuJinCheng', { actionLabel: actionLabel(confirmation.action) }) }}
        </p>
      </template>
    </ConfirmDialog>
    <FormDialog v-model="detailOpen" :title="tr('docker.dockerView.containerXiangQing')" width="600px">
      <p v-if="!detail" role="status">{{ tr('docker.dockerView.readZhong') }}</p>
      <p v-else-if="detail.code" role="alert">{{ message(detail) }}</p>
      <template v-else-if="detail.container">
        <h2 class="docker-detail-name">{{ detail.container.name }}</h2>
        <p class="docker-detail-id">{{ detail.container.id }}</p>
        <dl class="docker-detail">
          <dt>{{ tr('docker.dockerView.status') }}</dt>
          <dd>
            <span class="docker-state" :class="`tone-${stateTone(detail.container.state)}`">
              <i v-if="stateLabel(detail.container.state)" aria-hidden="true" />
              {{ stateLabel(detail.container.state) || '—' }}
            </span>
          </dd>
          <dt>{{ tr('docker.dockerView.jianKangJianCha') }}</dt>
          <dd
            class="docker-health"
            :class="
              detail.container.health === 'healthy'
                ? 'tone-success'
                : detail.container.health === 'unhealthy'
                  ? 'tone-danger'
                  : 'tone-neutral'
            "
          >
            {{ health(detail.container.health) }}
          </dd>
          <dt>{{ tr('docker.dockerView.jingXiang') }}</dt>
          <dd>{{ detail.container.image || '—' }}</dd>
          <dt>{{ tr('docker.dockerView.caiJiTime') }}</dt>
          <dd>{{ fullTime(detail.sampled_at) }}</dd>
          <template v-if="engineVersion">
            <dt>Engine</dt>
            <dd>{{ engineVersion }}</dd>
          </template>
        </dl>
      </template>
    </FormDialog>
    <FormDialog v-model="logsOpen" :title="logContainer ? tr('docker.dockerView.containerRiZhi', { name: logContainer.name }) : tr('docker.dockerView.containerRiZhi2')" width="900px">
      <div class="docker-log-controls">
        <label>
          {{ tr('docker.dockerView.weiBuXingShu') }}
          <el-input-number
            v-model="tail"
            :min="1"
            :max="1000"
            :controls="false"
            :disabled="reading"
            :aria-label="tr('docker.dockerView.riZhiXingShu')"
          />
        </label>
        <el-checkbox v-model="follow" :disabled="reading">{{ tr('docker.dockerView.shiShiGenSui') }}</el-checkbox>
        <el-button v-if="reading" @click="logRequest?.abort()">{{ tr('docker.dockerView.tingZhiRead') }}</el-button>
        <el-button v-else @click="readLogs">{{ tr('docker.dockerView.readRiZhi') }}</el-button>
        <el-tooltip :content="tr('docker.dockerView.weiBuZuiDuo1000xingDanCiZuiDuo1mibHuo60miao')" placement="top">
          <el-button text class="docker-log-info" :aria-label="tr('docker.dockerView.riZhiReadXianZhi')">
            <AppIcon name="info" :size="16" />
          </el-button>
        </el-tooltip>
        <span v-if="logState" class="docker-log-state" role="status">{{ logState }}</span>
      </div>
      <pre
        v-if="logText || reading"
        class="docker-log"
        :class="{ 'docker-log-empty': !logText }"
        tabindex="0"
        :aria-label="tr('docker.dockerView.containerRiZhiContent')"
      >{{ logText || tr('docker.dockerView.dengDaiRiZhi') }}</pre>
    </FormDialog>
  </section>
</template>

<style scoped>
.docker-warning :deep(.el-alert__title) {
  color: var(--oc-text);
}

.docker-count {
  color: var(--oc-secondary);
  font-size: 12px;
}
.docker-toolbar {
  flex-wrap: wrap;
  display: flex;
  align-items: center;
  gap: 10px;
}
.docker-toolbar .docker-host {
  width: 320px;
  flex: 0 0 320px;
}
.docker-search {
  flex: 1 1 160px;
  min-width: 160px;
  max-width: 420px;
}
.docker-count {
  margin-inline-start: auto;
}
.docker-refresh {
  flex: none;
  margin-inline-start: auto;
}
.docker-count + .docker-refresh {
  margin-inline-start: 0;
}
.docker-table {
  --el-table-header-bg-color: color-mix(in srgb, var(--oc-hover) 60%, var(--oc-surface));
  --el-table-row-hover-bg-color: var(--oc-hover);
}
.docker-table :deep(th.el-table__cell) {
  height: 38px;
  padding: 0;
  font-size: 12px;
  font-weight: 500;
}
.docker-table :deep(td.el-table__cell) {
  height: 68px;
  padding: 8px 0;
  box-sizing: border-box;
}
.docker-table :deep(.cell) {
  padding: 0 14px;
}
.docker-name {
  display: block;
  max-width: 100%;
  padding: 0;
  border: 0;
  background: transparent;
  font: inherit;
  font-weight: 600;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  line-height: 20px;
  text-align: left;
  color: var(--oc-text);
  overflow-wrap: anywhere;
  cursor: pointer;
}
.docker-name:hover:not(:disabled) {
  color: var(--oc-primary);
}
.docker-name:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 3px;
}
.docker-name:disabled {
  cursor: default;
}
.docker-name-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  min-height: 20px;
}
.docker-id {
  display: inline-block;
  color: var(--oc-secondary);
  font-family: var(--oc-mono);
  font-size: 11px;
  line-height: 16px;
}
.docker-state {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  font-size: 12px;
  white-space: nowrap;
}
.docker-state i {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
}
.docker-health {
  font-size: 12px;
}
.tone-success {
  color: var(--oc-success);
}
.tone-danger {
  color: var(--oc-danger);
  font-weight: 500;
}
.tone-warning {
  color: var(--el-color-warning);
}
.tone-neutral {
  color: var(--oc-secondary);
}
.docker-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}
.docker-actions > span {
  display: inline-flex;
  align-items: center;
}
.docker-actions :deep(.el-button) {
  margin-left: 0;
  padding: 6px;
}
.docker-actions :deep(.docker-logs-action) {
  padding-inline-start: 0;
}
.docker-permission {
  color: var(--oc-secondary);
  font-size: 11px;
}
.docker-observation {
  display: flex;
  align-items: center;
  min-height: 24px;
}
.docker-observation :deep(.el-button) {
  font-size: 12px;
}
.docker-spin {
  animation: docker-spin 1s linear infinite;
}
@keyframes docker-spin {
  to {
    transform: rotate(360deg);
  }
}
.docker-detail {
  display: grid;
  grid-template-columns: 70px minmax(0, 1fr);
  gap: 10px;
}
.docker-detail dd {
  margin: 0;
  overflow-wrap: anywhere;
}
.docker-log-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.docker-log {
  height: 360px;
  max-height: 45dvh;
  overflow: auto;
  padding: 12px;
  border: 1px solid var(--oc-border);
  background: var(--oc-surface);
  color: var(--oc-text);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-family: var(--oc-mono);
  font-size: 12px;
}
@media (max-width: 1024px) {
  .docker-table :deep(td.el-table__cell) {
    height: auto;
  }
}
@media (max-width: 700px) {
  .docker-name {
    white-space: normal;
    overflow-wrap: anywhere;
  }
  .docker-toolbar {
    flex-wrap: wrap;
    gap: 8px;
  }
  .docker-toolbar .docker-host {
    width: auto;
    min-width: 0;
    flex: 1;
  }
  .docker-refresh {
    order: 1;
  }
  .docker-host {
    order: 0;
  }
  .docker-search {
    order: 2;
    flex: 1 1 100%;
    min-width: 0;
    max-width: none;
  }
  .docker-actions :deep(.el-button),
  .docker-log-controls :deep(.el-button) {
    min-height: 44px;
  }
}
@media (prefers-reduced-motion: reduce) {
  .docker-spin {
    animation: none;
  }
}

.docker-detail-name,
.docker-confirm-name {
  display: block;
  margin: 0 0 6px;
  font-size: 14px;
  font-weight: 600;
  color: var(--oc-text);
  overflow-wrap: anywhere;
}
.docker-detail-id,
.docker-confirm-id {
  font-family: var(--oc-mono);
  font-size: 11px;
  color: var(--oc-secondary);
  overflow-wrap: anywhere;
}
.docker-detail-id {
  margin: 0 0 22px;
  line-height: 1.7;
}
.docker-detail dt {
  color: var(--oc-secondary);
}
.docker-confirm-host {
  margin: 0 0 6px;
  font-size: 12px;
  color: var(--oc-secondary);
}
.docker-confirm-id summary {
  cursor: pointer;
  padding: 5px 0;
}
.docker-confirm-id code {
  display: block;
  font: inherit;
  padding: 6px 0;
}
.docker-confirm-risk {
  margin: 12px 0 0;
  font-size: 13px;
  line-height: 1.6;
  color: var(--oc-secondary);
}
.docker-log-controls label {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}
.docker-log-controls :deep(.el-input-number) {
  width: 76px;
}
.docker-log-controls :deep(.el-checkbox) {
  margin-right: 0;
}
.docker-log-info {
  width: 28px;
  padding: 0;
}
.docker-log-state {
  color: var(--oc-secondary);
  font-size: 12px;
}
.docker-log {
  margin: 12px 0 0;
  line-height: 1.65;
}
.docker-log-empty {
  color: var(--oc-secondary);
}
@media (max-width: 1024px) {
  .docker-table[data-responsive-table] :deep(.el-table__body tr) {
    grid-template-columns: 8em minmax(0, 1fr);
    grid-template-areas: 'name name' 'asset asset' 'image image' 'state health' 'actions actions';
    gap: 4px 14px;
    padding: 14px 12px;
  }
  .docker-table[data-responsive-table] :deep(td.el-table__cell) {
    height: auto;
    padding: 0;
  }
  .docker-table[data-responsive-table] :deep(td::before) {
    display: none;
  }
  .docker-table[data-responsive-table] :deep(td .cell) {
    padding: 0;
    line-height: 20px;
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-name) {
    grid-area: name;
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-asset) {
    grid-area: asset;
    color: var(--oc-secondary);
    font-size: 12px;
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-image) {
    grid-area: image;
    color: var(--oc-secondary);
    font-size: 12px;
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-image .cell)::before {
    content: var(--docker-image-label);
    margin-right: 6px;
    color: var(--oc-secondary);
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-state) {
    grid-area: state;
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-health) {
    grid-area: health;
    display: flex;
    align-items: center;
  }
  .docker-table[data-responsive-table] :deep(td.docker-cell-actions) {
    grid-area: actions;
  }
  .docker-actions :deep(.el-button) {
    min-height: 44px;
    min-width: 44px;
  }
  .docker-name-meta {
    min-height: 20px;
  }
  .docker-observation,
  .docker-observation :deep(.el-button) {
    min-height: 40px;
  }
}
@media (max-width: 700px) {
  .docker-log {
    height: 42dvh;
    max-height: 42dvh;
    font-size: 11px;
  }
  .docker-log-controls {
    gap: 6px 10px;
  }
  .docker-log-controls label {
    font-size: 12px;
  }
  .docker-log-controls :deep(.el-input-number) {
    width: 64px;
  }
  .docker-log-state {
    flex: 1;
  }
  .docker-confirm-id summary {
    min-height: 40px;
    box-sizing: border-box;
    display: flex;
    align-items: center;
  }
}
</style>
