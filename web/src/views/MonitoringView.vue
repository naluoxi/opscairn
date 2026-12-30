<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref, shallowRef, useTemplateRef } from 'vue'
import { useRoute } from 'vue-router'
import { useMediaQuery } from '@/utils/viewport'
import { reportTime, resourceMetrics } from '@/publicMonitorMetrics'
import { useReveal } from '@/directives/reveal'
import { useMonitorCard } from '@/composables/useMonitorTransition'
import * as consoleRuntime from '@/consoleRuntime'
import { hostApi } from '@/apis/hosts'
import { bytes, diskUsagePercent, isPrimaryNetwork, networkRoleLabel, percent, monitoringApi, type HistoryPoint } from '@/apis/monitoring'
import { formatNetworkRates, networkTrafficChart } from '@/networkRates'
import type { Host } from '@/apis/types'
import MetricChart from '@/components/MetricChart.vue'
import NetworkHistoryChart from '@/components/NetworkHistoryChart.vue'
import AppIcon from '@/components/AppIcon.vue'
import HostIcon from '@/components/HostIcon.vue'
import DiskHealth from '@/components/DiskHealth.vue'

const route = useRoute()
const compact = useMediaQuery('(max-width: 900px)')
const detail = useTemplateRef<HTMLElement>('detail')
const initial = useMonitorCard()?.take()
const requests = initial?.controller ?? new AbortController()
let firstHosts = initial?.hosts
const host = ref<Host>()
const loading = ref(true)
const failed = ref(false)
const historyLoading = ref(false)
const historyFailed = ref(false)
const range = ref(1)
const displayedRange = ref(range.value)
const { vReveal, fadeOut, cancelFade } = useReveal()
let historyRequest = 0
const points = shallowRef<HistoryPoint[]>([])
const activeSample = shallowRef<HistoryPoint>()
const historyCharts = ref<HTMLElement>()
const start = ref(Date.now() - 3600000)
const end = ref(Date.now())
let timer: ReturnType<typeof setTimeout> | undefined
let stopped = false
const details = computed(() => host.value?.latest_metric?.details)
const usage = computed(() => {
  const metric = host.value?.latest_metric
  return {
    cpu: metric?.cpu_usage,
    memory: metric?.memory_usage,
    disk: diskUsagePercent(details.value?.disks) ?? metric?.disk_usage,
  }
})
const system = computed(() => details.value?.system)
const virtualization = computed(() => [system.value?.virtualization_system, system.value?.virtualization_role]
  .filter(item => item && item.toLowerCase() !== 'unknown').join(' '))
const totals = computed(() => details.value?.network_uplinks)
const showNetworkDetails = ref(false)
const interfaces = computed(() => details.value?.networks ?? [])
const diagnosticsCount = computed(() => interfaces.value.filter(network => !isPrimaryNetwork(network)).length)
const networkRows = computed(() => {
  const rows = showNetworkDetails.value ? interfaces.value : interfaces.value.filter(isPrimaryNetwork)
  return rows.map(network => ({ ...network, roleLabel: networkRoleLabel(network), rates: formatNetworkRates(network) }))
})
const uplinkRates = computed(() => formatNetworkRates(totals.value))
const networkChart = computed(() => networkTrafficChart(points.value, start.value, end.value))

const resources = [
  { key: 'cpu', name: 'CPU', color: '#4a7ec7' },
  { key: 'memory', get name() { return tr('monitoring.monitoringView.neiCun') }, color: '#3a9a82' },
  { key: 'disk', get name() { return tr('monitoring.monitoringView.ciPan') }, color: '#b28a4d' },
  { key: 'swap', name: 'Swap', color: '#9672be' },
]
const loads = [
  { key: 'load1', name: '1m load', color: '#4a7ec7' },
  { key: 'load5', name: '5m load', color: '#3a9a82' },
  { key: 'load15', name: '15m load', color: '#b28a4d' },
]

async function refresh() {
  try {
    const request = firstHosts ?? hostApi.list(requests.signal)
    firstHosts = undefined
    host.value = (await request).find((item) => item.host_id === route.params.hostId)
    failed.value = !host.value
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

async function loadHistory() {
  const request = ++historyRequest
  const hours = range.value
  cancelFade()
  activeSample.value = undefined
  historyLoading.value = true
  historyFailed.value = false
  const until = Date.now()
  const from = until - hours * 3600000
  try {
    const result = await monitoringApi.history(String(route.params.hostId), new Date(from), new Date(until))
    if (stopped || request !== historyRequest) return
    if (hours !== displayedRange.value && !await fadeOut()) return
    points.value = result.points
    displayedRange.value = hours
    start.value = from
    end.value = until
  } catch {
    if (stopped || request !== historyRequest) return
    points.value = []
    historyFailed.value = true
  } finally {
    if (request === historyRequest) {
      activeSample.value = undefined
      historyLoading.value = false
    }
  }
}

function dismissHistorySample(event: PointerEvent) {
  if (event.target instanceof Node && !historyCharts.value?.contains(event.target)) {
    activeSample.value = undefined
  }
}

async function poll() {
  await refresh()
  if (!stopped) timer = setTimeout(poll, 3000)
}
onMounted(() => {
  const main = detail.value?.closest('.app-main')
  if (main) main.scrollTop = 0
  document.addEventListener('pointerdown', dismissHistorySample, { passive: true })
  void poll()
  void loadHistory()
})
onUnmounted(() => {
  document.removeEventListener('pointerdown', dismissHistorySample)
  stopped = true
  requests.abort()
  clearTimeout(timer)
})
</script>

<template>
  <section ref="detail" v-loading="loading" :aria-busy="loading" class="oc-page monitor-detail">
    <header v-if="host" class="oc-page-header oc-panel monitor-heading" :data-monitor-id="host.host_id">
      <div class="oc-cell-identity">
        <HostIcon :icon-key="host.icon_key" framed />
        <h2 class="monitor-host-title">{{ host.name }}</h2>
        <span v-if="compact && host.agent_id" class="host-state" :class="{ online: host.online }">
          {{ tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') }}
        </span>
      </div>
      <template v-if="compact && host.latest_metric">
        <div class="last-report">
          {{ tr('monitoring.public.lastReport') }}
          <time :datetime="host.latest_metric.sampled_at">{{ reportTime(host.latest_metric.sampled_at) }}</time>
        </div>
        <dl class="metric-summary">
          <div v-for="metric in resourceMetrics" :key="metric.key">
            <dt>{{ metric.label() }}</dt>
            <dd>{{ percent(usage[metric.key]) }}</dd>
          </div>
        </dl>
        <dl class="rate-summary">
          <div>
            <dt>↓ {{ tr('monitoring.public.download') }}</dt>
            <dd>{{ uplinkRates.receive }}</dd>
          </div>
          <div>
            <dt>↑ {{ tr('monitoring.public.upload') }}</dt>
            <dd>{{ uplinkRates.send }}</dd>
          </div>
        </dl>
      </template>
      <consoleRuntime.HostMonitoringActions v-if="consoleRuntime.HostMonitoringActions" :host="host" />
    </header>
    <el-alert
      v-if="failed"
      :title="tr('monitoring.monitoringView.assetBuKeFangWenHuoHouZhongShi')"
      type="error"
      :closable="false"
    />
    <template v-if="host">
      <el-alert
        v-if="!host.online || !host.latest_metric"
        :title="
          host.latest_metric
            ? tr('monitoring.monitoringView.agentLiXianXianShiZuiCiCaiYang')
            : !host.agent_id ? tr('monitoring.monitoringView.buShuAgentHouKeCaiMonitoringShuJu')
            : host.online ? tr('monitoring.monitoringView.agentYiShangXianDengDaiCaiYang') : tr('monitoring.monitoringView.agentLiXianZanWuCaiYang')
        "
        type="info"
        :closable="false"
      />
      <div v-if="host.latest_metric" class="detail-grid">
        <div class="oc-panel info-panel">
          <h2>
            <AppIcon name="server" />
            {{ tr('monitoring.monitoringView.systemYuYingJian') }}
          </h2>
          <dl>
            <dt>{{ tr('monitoring.monitoringView.actionSystem') }}</dt>
            <dd>{{ system?.platform || system?.os || '—' }} {{ system?.platform_version }}</dd>
            <dt>{{ tr('monitoring.monitoringView.neiHeVersion') }}</dt>
            <dd>{{ system?.kernel_version || '—' }}</dd>
            <dt>{{ tr('monitoring.monitoringView.jiaGou') }}</dt>
            <dd>{{ system?.architecture || '—' }}</dd>
            <dt>{{ tr('monitoring.monitoringView.hostMing') }}</dt>
            <dd>{{ system?.hostname || '—' }}</dd>
            <template v-if="virtualization">
              <dt>{{ tr('monitoring.monitoringView.xuNiHua') }}</dt>
              <dd>{{ virtualization }}</dd>
            </template>
            <dt>{{ tr('monitoring.monitoringView.cpuXingHao') }}</dt>
            <dd>{{ system?.cpu_model || '—' }}</dd>
            <dt>{{ tr('monitoring.monitoringView.cpuHeShu') }}</dt>
            <dd>
              {{ tr('monitoring.monitoringView.wuLiLuoJi', { description: system?.physical_cpus ?? '—', description2: system?.logical_cpus ?? '—' }) }}
            </dd>
            <dt>{{ tr('monitoring.monitoringView.yunXingShiZhang') }}</dt>
            <dd>
              {{
                host.latest_metric
                  ? tr('monitoring.monitoringView.tian', { amount: (Number(host.latest_metric.uptime_seconds) / 86400).toFixed(1) })
                  : '—'
              }}
            </dd>
          </dl>
        </div>
        <div class="oc-panel info-panel">
          <h2>
            <AppIcon name="chart" />
            {{ tr('monitoring.monitoringView.ziYuanYuYunXingStatus') }}
          </h2>
          <dl>
            <dt>{{ tr('monitoring.monitoringView.cpuShiYongLu') }}</dt>
            <dd>{{ percent(host.latest_metric?.cpu_usage) }}</dd>
            <dt>{{ tr('monitoring.monitoringView.neiCun') }}</dt>
            <dd>
              {{ bytes(details?.memory?.used ?? (details?.memory ? 0 : undefined)) }} /
              {{ bytes(details?.memory?.total) }} · {{ percent(host.latest_metric?.memory_usage) }}
            </dd>
            <dt>Swap</dt>
            <dd>
              {{
                details?.swap
                  ? `${bytes(details.swap.used ?? 0)} / ${bytes(details.swap.total ?? 0)} · ${percent(details.swap.used_percent ?? 0)}`
                  : '—'
              }}
            </dd>
            <dt>{{ tr('monitoring.monitoringView.fuZai1m5m15m') }}</dt>
            <dd>
              {{
                details?.load
                  ? `${(details.load.load1 ?? 0).toFixed(2)} / ${(details.load.load5 ?? 0).toFixed(2)} / ${(details.load.load15 ?? 0).toFixed(2)}`
                  : '—'
              }}
            </dd>
            <dt>{{ tr('monitoring.monitoringView.jinChengShu') }}</dt>
            <dd>{{ details?.process_count ?? '—' }}</dd>
            <template v-if="details?.connection_count != null || details?.unavailable?.includes('connection_count')">
              <dt>{{ tr('monitoring.monitoringView.connectionShu') }}</dt>
              <dd>{{ details?.connection_count ?? '—' }}</dd>
            </template>
            <template v-else>
              <dt>{{ tr('monitoring.monitoringView.protocolConnections', { protocol: 'TCP / UDP' }) }}</dt>
              <dd>{{ details?.tcp_connection_count ?? '—' }} / {{ details?.udp_connection_count ?? '—' }}</dd>
            </template>
            <dt>{{ tr('monitoring.monitoringView.shangLianLeiJiJieShouFaSong') }}</dt>
            <dd>{{ bytes(totals && (totals.bytes_recv ?? '0')) }} / {{ bytes(totals && (totals.bytes_sent ?? '0')) }}</dd>
            <dt>{{ tr('monitoring.monitoringView.shangLianJieShouFaSongSuLu') }}</dt>
            <dd>
              {{ uplinkRates.receive }} /
              {{ uplinkRates.send }}
            </dd>
          </dl>
        </div>
      </div>
      <div class="history-heading">
        <div>
          <h2>{{ tr('monitoring.monitoringView.liShiQuShi') }}</h2>
        </div>
        <SegmentedControl
          v-model="range"
          class="history-range"
          size="small"
          :aria-label="tr('monitoring.monitoringView.liShiTimeFanWei')"
          :options="[
            { value: 1, label: tr('monitoring.monitoringView.value1XiaoShi') },
            { value: 6, label: tr('monitoring.monitoringView.value6XiaoShi') },
            { value: 24, label: tr('monitoring.monitoringView.value24XiaoShi') },
            { value: 168, label: tr('monitoring.monitoringView.value7Tian') },
            { value: 720, label: tr('monitoring.monitoringView.value30Tian') },
          ]"
          @change="loadHistory"
        />
        <el-button :loading="historyLoading" @click="loadHistory">
        <template #icon>
          <AppIcon name="refresh" :size="15" />
        </template>
          {{ tr('monitoring.monitoringView.refreshLiShi') }}
        </el-button>
      </div>
      <div v-reveal:content.change="{ key: displayedRange }" class="history-content" :aria-busy="historyLoading">
        <el-alert
          v-if="historyFailed"
          :title="tr('monitoring.monitoringView.liShiShuJuLoadFailedQingZhongShi')"
          type="error"
          :closable="false"
        />
        <p v-else-if="!points.length" class="history-empty" role="status">
          {{ historyLoading && range === displayedRange ? tr('monitoring.monitoringView.ongoingReadLiShiCaiYang') : tr('monitoring.monitoringView.ciTimeDuanZanWuCaiYang') }}
        </p>
        <div v-else ref="historyCharts">
          <div class="oc-panel data-panel">
            <MetricChart v-model:sample="activeSample" detail :points="points" :series="resources" :start="start" :end="end" percent />
          </div>
          <div class="oc-panel data-panel">
            <MetricChart v-model:sample="activeSample" detail :points="points" :series="loads" :start="start" :end="end" />
          </div>
          <div class="oc-panel data-panel">
            <NetworkHistoryChart
              v-if="networkChart.points.length"
              v-model:sample="activeSample"
              :chart="networkChart"
              detail
              :rate-series="[
                { key: 'net_uplink_send', name: tr('monitoring.monitoringView.shangLianFaSong'), color: 'var(--oc-network-upload)' },
                { key: 'net_uplink_recv', name: tr('monitoring.monitoringView.shangLianJieShou'), color: 'var(--oc-network-download)' },
              ]"
              :start="start"
              :end="end"
            />
            <p v-else class="oc-collection-state">{{ tr('monitoring.monitoringView.ciShiDuanZanWuYiLianCaiYang') }}</p>
          </div>
        </div>
      </div>
      <div v-if="host.latest_metric" class="oc-panel data-panel">
        <div class="oc-toolbar"><strong>{{ tr('monitoring.monitoringView.ciPanYuFileSystem') }}</strong></div>
        <el-table v-responsive-table :data="details?.disks ?? []" :show-header="!!details?.disks?.length" :empty-text="tr('monitoring.monitoringView.zanWuCiPanCaiYang')">
          <el-table-column prop="mountpoint" :label="tr('monitoring.monitoringView.guaZaiDian')" min-width="160" />
          <el-table-column prop="filesystem" :label="tr('monitoring.monitoringView.fileSystem')" width="130" />
          <el-table-column :label="tr('monitoring.monitoringView.yiYongZongLiang')" min-width="200">
            <template #default="{ row }">
              {{ bytes(row.used ?? 0) }} / {{ bytes(row.total ?? 0) }}
            </template>
          </el-table-column>
          <el-table-column :label="tr('monitoring.monitoringView.shiYongLu')" width="130">
            <template #default="{ row }">{{ percent(row.used_percent ?? 0) }}</template>
          </el-table-column>
        </el-table>
      </div>
      <div v-if="host.latest_metric" class="oc-panel data-panel">
        <div class="oc-toolbar">
          <strong>{{ tr('monitoring.monitoringView.wangLuoJieKou') }}</strong>
          <el-button v-if="diagnosticsCount" link :aria-expanded="showNetworkDetails" aria-controls="monitor-network-interfaces" @click="showNetworkDetails = !showNetworkDetails">
            {{ showNetworkDetails ? tr('monitoring.monitoringView.shouQiZhenDuanJieKou') : tr('monitoring.monitoringView.zhanKaiZhenDuanJieKou', { diagnosticsCount }) }}
          </el-button>
        </div>
        <el-table id="monitor-network-interfaces" v-responsive-table :data="networkRows" :show-header="!!networkRows.length" :empty-text="interfaces.length ? tr('monitoring.monitoringView.zanWuYiConfirmShangLian') : tr('monitoring.monitoringView.zanWuWangLuoCaiYang')">
          <el-table-column :label="tr('monitoring.monitoringView.jieKou')" min-width="160">
            <template #default="{ row }">
              <div>{{ row.name }}</div>
              <div v-if="row.roleLabel" class="oc-muted">{{ row.roleLabel }}</div>
            </template>
          </el-table-column>
          <el-table-column class-name="oc-mobile-full" :label="tr('monitoring.monitoringView.address')" min-width="230">
            <template #default="{ row }">
              <div v-for="address in row.addresses" :key="address" class="mono">
                {{ address }}
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="tr('monitoring.monitoringView.leiJiJieShouFaSong')" min-width="210">
            <template #default="{ row }">
              {{ bytes(row.bytes_recv ?? 0) }} / {{ bytes(row.bytes_sent ?? 0) }}
            </template>
          </el-table-column>
          <el-table-column :label="tr('monitoring.monitoringView.jieShouFaSongSuLu')" min-width="210">
            <template #default="{ row }">
              {{ row.rates.receive }} / {{ row.rates.send }}
            </template>
          </el-table-column>
        </el-table>
      </div>
      <DiskHealth
        v-if="host.host_id === route.params.hostId && host.smart_enabled !== false"
        :key="host.host_id"
        :host-id="host.host_id"
        :online="host.online"
        :device-id="typeof route.query.device === 'string' ? route.query.device : undefined"
      />
    </template>
  </section>
</template>

<style scoped>
.monitor-detail[aria-busy="true"] {
  min-height: 96px;
}

.monitor-heading {
  padding: 16px 20px;
}

.monitor-heading .oc-cell-identity {
  min-width: 0;
  gap: 10px;
}

.monitor-heading .host-icon {
  width: 38px;
  height: 38px;
  --host-icon-size: 27px;
}

.monitor-host-title {
  font-size: 18px;
  line-height: 1.5;
  overflow-wrap: anywhere;
}
.detail-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 20px;
  margin: 20px 0;
}

.info-panel {
  min-width: 0;
  padding: 22px;
}

.oc-page-header h1 {
  overflow-wrap: anywhere;
}

h2 {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}

dl {
  display: grid;
  grid-template-columns: 145px minmax(0, 1fr);
  gap: 15px 12px;
  font-size: 12px;
  margin: 24px 0 0;
}

dt {
  color: var(--oc-muted);
}

dd {
  margin: 0;
  overflow-wrap: anywhere;
}

.history-empty {
  padding: 18px 0;
  margin: 0;
  color: var(--oc-secondary);
  font-size: 13px;
}
.data-panel {
  margin-bottom: 20px;
}

.history-heading {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  margin: 32px 0 18px;
}

.history-heading > div:first-child {
  flex: 1;
}

@media (max-width: 1000px) {
  .detail-grid {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 900px) {
  .monitor-detail {
    display: flex;
    flex-direction: column;
  }

  .monitor-detail > :is(.monitor-heading, .el-alert, .history-heading, .history-content) {
    order: -1;
  }

  .monitor-heading {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 10px;
    padding: 16px;
    margin-bottom: 0;
  }

  .host-state {
    flex-shrink: 0;
    margin-inline-start: auto;
    color: var(--oc-muted);
    font-size: 13px;
  }

  .host-state.online {
    color: var(--oc-success);
  }

  .last-report {
    color: var(--oc-muted);
    font-size: 12px;
  }

  .monitor-heading dl {
    grid-template-columns: repeat(3, minmax(0, 1fr));
    margin: 0;
    gap: 10px;
    font-size: 13px;
  }

  .monitor-heading dt {
    overflow-wrap: anywhere;
  }

  .metric-summary dd {
    font-size: 18px;
    font-weight: 600;
  }

  .monitor-heading .rate-summary {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    padding-top: 10px;
    border-top: 1px solid var(--oc-border);
  }

  .rate-summary dd {
    font-weight: 600;
  }

  .monitor-detail > .el-alert {
    margin-top: 12px;
  }

  .monitor-detail .history-heading {
    gap: 8px;
    margin: 12px 0;
  }

  .history-heading .el-button {
    min-height: 44px;
  }

  .monitor-detail .detail-grid {
    margin-top: 0;
  }
}

@media (max-width: 600px) {
  .detail-grid {
    gap: 16px;
    margin: 16px 0;
  }

  .info-panel {
    padding: 16px;
  }

  dl {
    grid-template-columns: minmax(0, 2fr) minmax(0, 3fr);
    gap: 16px 12px;
    margin-top: 20px;
    font-size: 13px;
    line-height: 1.6;
  }

  .history-range {
    --segment-inline-padding: 4px;
    display: grid;
    grid-template-columns: repeat(5, minmax(0, 1fr));
    order: 1;
    width: 100%;
  }

  .history-heading .el-button {
    margin-left: 0;
  }

  .data-panel {
    margin-bottom: 16px;
  }
}
</style>
