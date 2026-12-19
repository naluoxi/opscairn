<script setup lang="ts">
import { locale, punctuation, tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref, useId, watch } from 'vue'
import { sshApi, type SSHStatus } from '@/apis/ssh'
import { hostApi } from '@/apis/hosts'
import { bytes, isPrimaryNetwork, networkRoleLabel, percent } from '@/apis/monitoring'
import { formatNetworkRates } from '@/networkRates'
import type { Host } from '@/apis/types'
import { isAgentUpdating } from '@/utils/forms'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ hostId: string; connectionId?: string; active: boolean; disconnected?: boolean }>()
const host = ref<Host>()
const failed = ref<'updating' | 'failed'>()
const sshStatus = ref<SSHStatus>()
const metric = computed(() => props.connectionId ? sshStatus.value : host.value?.latest_metric)
const details = computed(() => metric.value?.details)
const showDiagnosticNetworks = ref(false)
const networkTableId = useId()
const networks = computed(() => details.value?.networks ?? [])
const primaryNetworks = computed(() => networks.value.filter(isPrimaryNetwork))
const networkRows = computed(() => (showDiagnosticNetworks.value ? networks.value : primaryNetworks.value)
  .map(network => ({ network, roleLabel: networkRoleLabel(network), rates: formatNetworkRates(network) })))
const system = computed(() => details.value?.system)
const stale = computed(
  () =>
    (!props.connectionId && !host.value?.online) ||
    !metric.value ||
    Date.now() - Date.parse(metric.value.sampled_at) > 15000,
)
const emptyState = computed(() => {
  if (!props.active)
    return { icon: 'pause', message: props.disconnected ? tr('monitoring.workspaceStatus.connectionYiDuanKaiYiZanTingCaiJi') : tr('monitoring.workspaceStatus.sessionWeiJiHuoYiZanTingCaiJi') }
  if (failed.value === 'updating') return { icon: 'warning', message: tr('common.forms.agentUpdating') }
  if (failed.value)
    return { icon: 'warning', message: tr('monitoring.workspaceStatus.statusCaiJiFailedYiTingZhiRefresh') }
  if (!host.value && !sshStatus.value)
    return { icon: 'refresh', message: tr('monitoring.workspaceStatus.ongoingReadStatus') }
  if (!props.connectionId && !host.value?.agent_id)
    return { icon: 'chart', message: tr('monitoring.workspaceStatus.ciAssetWeiJieRuAgentMonitoringShuJu') }
  if (!metric.value)
    return { icon: 'chart', message: host.value?.online ? tr('monitoring.workspaceStatus.dengDaiXinDeMonitoringCaiYang') : tr('monitoring.monitoringView.agentLiXianZanWuCaiYang') }
  return undefined
})
const statusHint = computed(() => {
  const messages: string[] = []
  if (stale.value) {
    messages.push(
      props.connectionId
        ? tr('monitoring.workspaceStatus.sshStatusYiExpiredQingAgainCaiJi')
        : host.value?.online
          ? tr('monitoring.workspaceStatus.dengDaiXinDeMonitoringCaiYang')
          : tr('monitoring.monitoringView.agentLiXianXianShiZuiCiCaiYang'),
    )
  }
  const items = details.value?.unavailable?.map(unavailableLabel).filter(Boolean).join(punctuation.value.list)
  if (items) messages.push(tr('monitoring.workspaceStatus.buFenZhiBiaoUnavailableHuoXiaoChaZhi', { items }))
  return messages.join(punctuation.value.semicolon)
})
const memory = computed(() => {
  const stats = details.value?.memory
  if (!stats || !Number(stats.total)) return undefined
  const total = Number(stats.total)
  const cached = stats.cached === undefined ? undefined : Number(stats.cached)
  const free = stats.free === undefined ? undefined : Number(stats.free)
  // For a three-part physical-memory chart, used excludes free and cache.
  // Preserve the existing platform usage metric when cache is unavailable.
  const used = cached !== undefined && free !== undefined
    ? Math.max(0, total - free - cached)
    : Number(stats.used ?? 0)
  const usedPercent = Math.min(100, used / total * 100)
  const freePercent = Math.min(100 - usedPercent, (free ?? total - used) / total * 100)
  const end = usedPercent + freePercent
  return {
    used,
    free,
    cached,
    total,
    background: `conic-gradient(#ef6268 0% ${usedPercent}%, #49bb91 ${usedPercent}% ${end}%, #778395 ${end}% 100%)`,
  }
})

let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false
let controller: AbortController | undefined
let generation = 0

function unavailableLabel(field: string) {
  const labels: Record<string, string> = {
    cpu: 'CPU', cpu_rate: tr('monitoring.workspaceStatus.cpuShiYongLu'), cpu_core_usage: tr('monitoring.workspaceStatus.meiHeXinShiYongLu'),
    uptime: tr('monitoring.workspaceStatus.yunXingTime'), memory: tr('monitoring.workspaceStatus.neiCun'), load: tr('monitoring.workspaceStatus.systemFuZai'), networks: tr('monitoring.workspaceStatus.wangLuo'), disks: tr('monitoring.workspaceStatus.ciPan'),
    system: tr('monitoring.workspaceStatus.system'), memory_cached: tr('monitoring.workspaceStatus.huanCun'), swap: 'Swap',
    process_count: tr('monitoring.monitoringView.jinChengShu'), connection_count: tr('monitoring.monitoringView.connectionShu'),
    tcp_connection_count: tr('monitoring.monitoringView.protocolConnections', { protocol: 'TCP' }),
    udp_connection_count: tr('monitoring.monitoringView.protocolConnections', { protocol: 'UDP' }),
    network_limit: tr('monitoring.workspaceStatus.wangKaListChaoChu128Xiang'), disk_limit: tr('monitoring.workspaceStatus.ciPanListChaoChu64Xiang'),
  }
  if (field.startsWith('network_rate:')) return tr('monitoring.workspaceStatus.wangLuoSuLu', { count: field.slice('network_rate:'.length) })
  return Object.prototype.hasOwnProperty.call(labels, field) ? labels[field] : ''
}

function stop() {
  generation++
  clearTimeout(timer)
  controller?.abort()
  controller = undefined
}

async function refresh() {
  if (controller || disposed || !props.active || document.hidden) return
  const current = generation
  const request = new AbortController()
  controller = request
  failed.value = undefined
  try {
    if (props.connectionId) {
      const result = await sshApi.status(props.hostId, props.connectionId, request.signal)
      if (current !== generation) return
      if (result.connection_id !== props.connectionId) throw new Error(tr('monitoring.workspaceStatus.statusLaiYuanBuPiPei'))
      sshStatus.value = result
    } else {
      const result = await hostApi.list(request.signal)
      if (current !== generation) return
      host.value = result.find((item) => item.host_id === props.hostId)
      if (!host.value) throw new Error(tr('monitoring.workspaceStatus.assetUnavailable'))
    }
  } catch (cause) {
    if (current === generation && !request.signal.aborted) {
      failed.value = isAgentUpdating(cause) ? 'updating' : 'failed'
      sshStatus.value = undefined
      host.value = undefined
    }
  } finally {
    if (current === generation) {
      controller = undefined
      // An authorization/audit/transport failure requires explicit retry.
      if (!failed.value && !disposed && props.active && !document.hidden) {
        timer = setTimeout(refresh, props.connectionId ? 5000 : 3000)
      }
    }
  }
}

function restart() {
  stop()
  sshStatus.value = undefined
  host.value = undefined
  failed.value = undefined
  void refresh()
}

function visibilityChanged() {
  stop()
  if (!document.hidden && !failed.value) restart()
}

watch(() => [props.active, props.hostId, props.connectionId], restart)
onMounted(() => {
  document.addEventListener('visibilitychange', visibilityChanged)
  void refresh()
})
onUnmounted(() => {
  disposed = true
  stop()
  document.removeEventListener('visibilitychange', visibilityChanged)
})
</script>

<template>
  <el-scrollbar class="workspace-status">
    <div v-if="emptyState" class="status-empty" role="status">
      <el-tooltip :content="emptyState.message" :trigger="['hover', 'focus']" placement="left">
        <span
          class="status-symbol"
          :class="{ warning: active && failed, loading: emptyState.icon === 'refresh' }"
          role="img"
          :aria-label="emptyState.message"
          tabindex="0"
        >
          <AppIcon :name="emptyState.icon" :size="36" />
        </span>
      </el-tooltip>
      <p class="status-mobile-message">{{ emptyState.message }}</p>
      <el-tooltip v-if="active && failed" :content="tr('monitoring.workspaceStatus.againCaiJi')" :trigger="['hover', 'focus']" placement="bottom">
        <button type="button" class="status-retry" :aria-label="tr('monitoring.workspaceStatus.againCaiJi')" @click="restart">
          <AppIcon name="refresh" :size="18" />
        </button>
      </el-tooltip>
    </div>
    <template v-else>
      <section class="status-section">
        <h3>
          {{ tr('monitoring.workspaceStatus.system') }}
          <el-tooltip v-if="statusHint" :content="statusHint" :trigger="['hover', 'focus']" placement="left" :popper-style="{ maxWidth: '280px' }">
            <span class="status-warning" role="img" :aria-label="statusHint" tabindex="0">
              <AppIcon name="warning" :size="16" />
            </span>
          </el-tooltip>
        </h3>
        <p v-if="statusHint" class="status-mobile-message" role="status">{{ statusHint }}</p>
        <dl class="system-grid">
          <div>
            <dt>{{ tr('monitoring.workspaceStatus.hostName') }}</dt>
            <dd :title="system?.hostname || host?.name">{{ system?.hostname || host?.name || '—' }}</dd>
          </div>
          <div>
            <dt>{{ tr('monitoring.workspaceStatus.yunXingTime') }}</dt>
            <dd>{{ metric?.uptime_seconds !== undefined ? tr('monitoring.workspaceStatus.tian', { amount: (Number(metric.uptime_seconds) / 86400).toFixed(1) }) : '—' }}</dd>
          </div>
          <div>
            <dt>{{ tr('monitoring.workspaceStatus.actionSystem') }}</dt>
            <dd :title="[system?.platform || system?.os, system?.platform_version].filter(Boolean).join(' ')">
              {{ system?.platform || system?.os || '—' }}
              <span class="status-platform-version">{{ system?.platform_version }}</span>
            </dd>
          </div>
          <div>
            <dt>{{ tr('monitoring.workspaceStatus.systemJiaGou') }}</dt>
            <dd>{{ system?.architecture || '—' }}</dd>
          </div>
        </dl>
      </section>
      <section class="status-section">
        <h3>{{ tr('monitoring.workspaceStatus.systemFuZai') }}</h3>
        <div class="load-values">
          <span
            >1m <b>{{ details?.load?.load1?.toFixed(2) ?? '—' }}</b></span
          >
          <span
            >5m <b>{{ details?.load?.load5?.toFixed(2) ?? '—' }}</b></span
          >
          <span
            >15m <b>{{ details?.load?.load15?.toFixed(2) ?? '—' }}</b></span
          >
        </div>
      </section>
      <section class="status-section">
        <h3>
          CPU <span>{{ percent(metric?.cpu_usage) }}</span>
        </h3>
        <p>{{ system?.cpu_model || '—' }}</p>
        <div v-if="details?.cpu_core_usage?.length" class="cpu-cores">
          <div
            v-for="(usage, index) in details.cpu_core_usage"
            :key="index"
            class="cpu-core"
          >
            <span class="core-number">{{ index + 1 }}</span>
            <div
              class="core-track"
              role="meter"
              :aria-label="tr('monitoring.workspaceStatus.luoJiHeXin', { index: index + 1 })"
              :aria-valuenow="usage"
              :aria-valuemin="0"
              :aria-valuemax="100"
            >
              <div class="core-fill oc-chart-grow" :style="{ width: `${Math.max(0, Math.min(100, usage))}%` }" />
            </div>
            <span class="core-value">{{ percent(usage) }}</span>
          </div>
        </div>
        <div v-else class="metric-empty" role="img" :aria-label="tr('monitoring.workspaceStatus.zanWuMeiHeXinCaiYang')" :title="tr('monitoring.workspaceStatus.zanWuMeiHeXinCaiYang')">
          <AppIcon name="chart" :size="24" />
        </div>
      </section>
      <section class="status-section">
        <h3>
          {{ tr('monitoring.workspaceStatus.neiCun') }}
          <span>{{ bytes(memory?.used) }} / {{ bytes(memory?.total) }}</span>
        </h3>
        <div class="memory-layout">
          <div class="memory-values">
            <div class="memory-value">
              <span><i class="memory-dot used" />{{ tr('monitoring.workspaceStatus.yiShiYong') }}</span>
              <b>{{ bytes(memory?.used) }}</b>
            </div>
            <div class="memory-value" :title="tr('monitoring.workspaceStatus.systemIdleWuLiNeiCunHanHuanCun')">
              <span><i class="memory-dot free" />{{ tr('monitoring.workspaceStatus.shengYu') }}</span>
              <b>{{ bytes(memory?.free) }}</b>
            </div>
            <div class="memory-value" :title="tr('monitoring.workspaceStatus.linuxYeHuanCunHanKeTaiXianShi')">
              <span><i class="memory-dot cached" />{{ tr('monitoring.workspaceStatus.huanCun') }}</span>
              <b>{{ bytes(memory?.cached) }}</b>
            </div>
          </div>
          <div
            v-if="memory"
            class="memory-ring oc-chart-sweep"
            :style="{ background: memory.background }"
            role="img"
            :aria-label="tr('monitoring.workspaceStatus.neiCunYiShiYongShengYuHuanCun', { bytes: bytes(memory.used), bytes2: bytes(memory.free), bytes3: bytes(memory.cached) })"
          />
        </div>
        <dl>
          <dt>Swap</dt>
          <dd>
            {{ bytes(details?.swap?.used) }} / {{ bytes(details?.swap?.total) }}
          </dd>
        </dl>
      </section>
      <section class="status-section">
        <div class="network-heading">
          <h3>{{ tr('monitoring.workspaceStatus.wangLuo') }}</h3>
          <button
            v-if="networks.length > primaryNetworks.length"
            type="button"
            class="network-toggle"
            :aria-expanded="showDiagnosticNetworks"
            :aria-controls="networkTableId"
            @click="showDiagnosticNetworks = !showDiagnosticNetworks"
          >
            <span>{{ showDiagnosticNetworks ? tr('monitoring.workspaceStatus.shouQiZhenDuanJieKou') : tr('monitoring.workspaceStatus.zhanKaiZhenDuanJieKou') }}</span>
            <AppIcon name="chevronDown" :size="14" />
          </button>
        </div>
        <div :id="networkTableId" class="network-table">
          <div class="network-row muted">
            <span>{{ tr('monitoring.workspaceStatus.wangKa') }}</span><span>{{ tr('monitoring.workspaceStatus.send') }}</span><span>{{ tr('monitoring.workspaceStatus.receive') }}</span>
          </div>
          <div
            v-for="{ network, roleLabel, rates } in networkRows"
            :key="network.name"
            class="network-row"
          >
            <span class="network-name" :title="network.addresses?.join(punctuation.list)">
              {{ network.name }}
              <small v-if="roleLabel" class="network-addresses">{{ roleLabel }}</small>
              <small v-if="network.addresses?.length" class="network-addresses">{{ network.addresses.join(punctuation.list) }}</small>
            </span>
            <span class="network-rate" :data-label="tr('monitoring.workspaceStatus.send')">{{ rates.send }}</span>
            <span class="network-rate" :data-label="tr('monitoring.workspaceStatus.receive')">{{ rates.receive }}</span>
          </div>
        </div>
      </section>
      <section class="status-section">
        <h3>{{ tr('monitoring.workspaceStatus.ciPan') }}</h3>
        <div
          v-for="disk in details?.disks"
          :key="disk.mountpoint"
          class="disk-entry"
        >
          <div class="disk-caption">
            <span>{{ disk.mountpoint }}</span
            ><span>{{ percent(disk.used_percent) }}</span>
          </div>
          <el-progress
            class="oc-chart-meter"
            :percentage="Math.max(0, Math.min(100, disk.used_percent ?? 0))"
            :show-text="false"
            :stroke-width="4"
          />
          <p>{{ bytes(disk.used) }} / {{ bytes(disk.total) }}</p>
        </div>
      </section>
      <div class="sample-time">
        {{ tr('monitoring.workspaceStatus.caiYangTime', { date: metric ? new Date(metric.sampled_at).toLocaleTimeString(locale) : '—' }) }}
      </div>
    </template>
  </el-scrollbar>
</template>

<style scoped>
.workspace-status {
  height: 100%;
  min-height: 0;
}
.status-mobile-message,
.status-platform-version,
.network-addresses {
  display: none;
}
.workspace-status :deep(.el-scrollbar__view) {
  padding: 0 18px 14px;
}
.workspace-status :deep(.el-scrollbar__thumb) {
  background: var(--oc-scrollbar-thumb);
}
.status-section {
  padding: 18px 0;
  border-bottom: 1px solid var(--oc-border);
}
.status-section h3 {
  display: flex;
  justify-content: space-between;
  margin: 0 0 14px;
  font-size: 13px;
  font-weight: 600;
}
.status-section h3 span {
  color: #8ab7ee;
  font-weight: 500;
}
.status-section p {
  margin: 10px 0;
  color: var(--oc-muted);
  font-size: 11px;
  overflow-wrap: anywhere;
}
.status-section dl {
  display: grid;
  grid-template-columns: 84px minmax(0, 1fr);
  gap: 10px 12px;
  margin: 14px 0 0;
  font-size: 12px;
}
.status-section dt,
.muted,
.sample-time {
  color: var(--oc-muted);
}
.status-section dd {
  margin: 0;
  text-align: right;
  overflow-wrap: anywhere;
}
.status-section .system-grid {
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px 18px;
}
.system-grid > div {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.system-grid dt {
  flex-shrink: 0;
  font-size: 11px;
}
.system-grid dd {
  min-width: 0;
  padding: 3px 7px;
  border-radius: 4px;
  background: color-mix(in srgb, #252a31 var(--wallpaper-strong, 100%), transparent);
  color: #8ab7ee;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.load-values,
.disk-caption {
  display: flex;
  justify-content: space-between;
  gap: 10px;
  font-size: 12px;
}
.load-values b {
  color: #8ab7ee;
  margin-left: 4px;
  font-weight: 500;
}
.network-heading {
  display: flex;
  align-items: baseline;
  gap: 8px;
  margin-bottom: 14px;
  font-size: 13px;
  line-height: 1.4;
}
.network-heading h3 {
  display: block;
  margin: 0;
}
.network-toggle {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  margin-inline-start: auto;
  padding: 4px 6px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  text-align: end;
  overflow-wrap: anywhere;
  cursor: pointer;
}
.network-toggle:hover {
  background: var(--oc-hover);
  color: var(--oc-text);
}
.network-toggle:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 2px;
}
.network-toggle svg {
  flex: none;
}
.network-toggle[aria-expanded='true'] svg {
  transform: rotate(180deg);
}
.network-row {
  display: grid;
  grid-template-columns: minmax(40px, 1fr) 90px 90px;
  gap: 8px;
  padding: 9px 0;
  border-bottom: 1px solid var(--oc-border);
  font-size: 11px;
}
.network-row span:not(:first-child) {
  text-align: right;
}
.network-row:last-child {
  border-bottom: 0;
}
.disk-entry + .disk-entry {
  margin-top: 16px;
}
.disk-caption {
  margin-bottom: 8px;
}
.disk-caption > span:first-child {
  min-width: 0;
  overflow-wrap: anywhere;
}
.disk-caption > span:last-child {
  flex-shrink: 0;
}
.sample-time {
  text-align: right;
  font-size: 11px;
  padding-top: 14px;
}
.status-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  min-height: 220px;
  gap: 14px;
}
.status-symbol,
.metric-empty {
  display: flex;
  color: var(--oc-muted);
}
.status-symbol {
  cursor: help;
}
.status-symbol.warning,
.status-section h3 .status-warning {
  color: #d9ad68;
}
.status-warning {
  display: inline-flex;
  cursor: help;
}
.status-symbol:focus-visible,
.status-warning:focus-visible,
.status-retry:focus-visible {
  outline: 2px solid #8ab7ee;
  outline-offset: 4px;
}
.status-retry {
  display: inline-flex;
  padding: 6px;
  border: 0;
  border-radius: 5px;
  color: var(--oc-secondary);
  background: transparent;
  cursor: pointer;
}
.status-retry:hover {
  background: var(--oc-hover);
}
.metric-empty {
  justify-content: center;
  padding: 12px 0;
}
.status-symbol.loading {
  animation: status-spin 1.2s linear infinite;
}
@keyframes status-spin {
  to {
    transform: rotate(360deg);
  }
}
@media (prefers-reduced-motion: reduce) {
  .status-symbol.loading {
    animation: none;
  }
}
.cpu-cores {
  display: grid;
  gap: 10px;
  margin-top: 14px;
}
.cpu-core {
  display: grid;
  grid-template-columns: 24px minmax(0, 1fr) 48px;
  align-items: center;
  gap: 10px;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}
.core-number {
  color: var(--oc-muted);
  text-align: right;
}
.core-value {
  text-align: right;
}
.core-track {
  height: 10px;
  background: repeating-linear-gradient(to right, #343a40 0 3px, transparent 3px 5px);
}
.core-fill {
  height: 100%;
  background: repeating-linear-gradient(to right, #65bd75 0 3px, transparent 3px 5px);
}
.memory-layout {
  display: flex;
  align-items: center;
  gap: 14px;
  margin: 20px 0;
}
.memory-values {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  flex: 1;
  gap: 10px;
}
.memory-value {
  display: grid;
  gap: 10px;
  font-size: 11px;
  white-space: nowrap;
}
.memory-value span {
  display: flex;
  align-items: center;
  gap: 5px;
  color: var(--oc-muted);
}
.memory-value b {
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}
.memory-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
}
.memory-dot.used {
  background: #ef6268;
}
.memory-dot.free {
  background: #49bb91;
}
.memory-dot.cached {
  background: #778395;
}
.memory-ring {
  width: 66px;
  height: 66px;
  border-radius: 50%;
  flex-shrink: 0;
  position: relative;
}
.memory-ring::after {
  content: '';
  position: absolute;
  inset: 9px;
  border-radius: 50%;
  background: var(--oc-bg);
}

@media (max-width: 900px) {
  .workspace-status :deep(.el-scrollbar__view) {
    padding: 0 max(16px, env(safe-area-inset-right)) max(16px, env(safe-area-inset-bottom)) max(16px, env(safe-area-inset-left));
  }

  .status-section h3 {
    flex-wrap: wrap;
    gap: 8px;
  }

  .status-section p,
  .sample-time {
    font-size: 12px;
    line-height: 1.6;
  }

  .status-mobile-message {
    display: block;
    max-width: 100%;
    margin: 0;
    color: var(--oc-muted);
    overflow-wrap: anywhere;
    line-height: 1.6;
  }

  .status-platform-version {
    display: inline;
  }

  .system-grid > div {
    display: grid;
    align-content: start;
    gap: 8px;
  }

  .system-grid dt {
    font-size: 12px;
  }

  .system-grid dd {
    overflow: visible;
    white-space: normal;
    text-align: left;
    line-height: 1.6;
  }

  .load-values {
    flex-wrap: wrap;
  }

  .memory-layout {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 66px;
  }

  .memory-values {
    grid-template-columns: minmax(0, 1fr);
    gap: 12px;
  }

  .memory-value {
    display: flex;
    justify-content: space-between;
    gap: 8px;
    white-space: normal;
    font-size: 12px;
  }

  .network-row {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 12px;
    padding: 14px 0;
    font-size: 12px;
  }

  .network-row.muted {
    display: none;
  }

  .network-name {
    grid-column: 1 / -1;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .network-addresses {
    display: block;
    margin-top: 6px;
    color: var(--oc-muted);
    font-size: 12px;
    line-height: 1.6;
  }

  .network-row span.network-rate {
    text-align: left;
    overflow-wrap: anywhere;
  }

  .network-rate::before {
    display: block;
    margin-bottom: 6px;
    color: var(--oc-muted);
    content: attr(data-label);
  }

  .status-retry {
    align-items: center;
    justify-content: center;
    min-width: 40px;
    min-height: 40px;
  }
}
</style>
