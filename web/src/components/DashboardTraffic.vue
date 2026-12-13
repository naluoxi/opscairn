<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import type { DashboardTraffic } from '@/apis/dashboard'
import { bytes } from '@/apis/monitoring'
import type { Host } from '@/apis/types'
import { tr } from '@/i18n'
import { dashboardNetworkTrafficChart } from '@/networkRates'
import AppIcon from './AppIcon.vue'
import MetricChart from './MetricChart.vue'
import NetworkHistoryChart from './NetworkHistoryChart.vue'

const props = defineProps<{
  history?: DashboardTraffic
  hosts: Host[]
  failed: boolean
}>()
const start = computed(() => Date.parse(props.history?.start ?? ''))
const end = computed(() => Date.parse(props.history?.end ?? ''))
const chart = computed(() => dashboardNetworkTrafficChart(props.history?.points ?? [], start.value, end.value))
const series = computed(() => [
  { key: 'net_uplink_recv', name: tr('monitoring.public.download'), color: 'var(--oc-primary)' },
  { key: 'net_uplink_send', name: tr('monitoring.public.upload'), color: 'var(--oc-success)' },
])
const rows = computed(() => {
  const hosts = new Map(props.hosts.map(host => [host.host_id, host]))
  return (props.history?.ranking ?? []).flatMap(item => {
    const host = hosts.get(item.host_id)
    return host ? [{ ...item, host, total: Number(item.sent) + Number(item.received) }] : []
  })
})
const largest = computed(() => Math.max(rows.value[0]?.total ?? 0, 1))
const status = computed(() => props.failed
  ? tr('monitoring.dashboardView.networkUnavailable')
  : props.history ? tr('monitoring.monitoringView.ciShiDuanZanWuYiLianCaiYang') : tr('common.collectionState.loading'))
</script>

<template>
  <section class="oc-panel dashboard-network" aria-labelledby="dashboard-network-title">
    <NetworkHistoryChart
      v-if="chart.byteScale"
      :chart="chart"
      :rate-series="series"
      :start="start"
      :end="end"
      :wide-plot-height="210"
      connect-nulls
      match-tooltip-markers
      show-time-ticks
    >
      <template #title>
        <h2 id="dashboard-network-title">{{ tr('monitoring.dashboardView.networkTrend') }}</h2>
      </template>
    </NetworkHistoryChart>
    <MetricChart
      v-else-if="chart.points.length"
      :points="chart.points"
      :series="series"
      :start="start"
      :end="end"
      :network-rate-scale="chart.scale"
      :wide-plot-height="210"
      match-tooltip-markers
      show-time-ticks
    >
      <template #title>
        <h2 id="dashboard-network-title">{{ tr('monitoring.dashboardView.networkTrend') }}</h2>
      </template>
    </MetricChart>
    <template v-else>
      <header class="traffic-header">
        <h2 id="dashboard-network-title">{{ tr('monitoring.dashboardView.networkTrend') }}</h2>
      </header>
      <p class="traffic-empty" role="status">{{ status }}</p>
    </template>
  </section>
  <section class="oc-panel dashboard-ranking" aria-labelledby="dashboard-ranking-title">
    <header class="traffic-header">
      <h2 id="dashboard-ranking-title">{{ tr('monitoring.dashboardView.trafficRanking') }}</h2>
      <span>{{ tr('monitoring.dashboardView.last24Hours') }}</span>
    </header>
    <ol v-if="rows.length" class="ranking-list">
      <li v-for="(row, index) in rows" :key="row.host_id">
        <RouterLink class="ranking-link" :to="`/monitoring/${row.host_id}`">
          <span class="ranking-position" aria-hidden="true">{{ index + 1 }}</span>
          <span class="ranking-host">{{ row.host.name }}</span>
          <strong>{{ bytes(row.total) }}</strong>
          <div class="ranking-track" aria-hidden="true">
            <div class="ranking-fill oc-chart-grow" :style="{ animationDelay: index * 40 + 'ms' }">
              <span class="ranking-download" :style="{ width: (100 * Number(row.received) / largest) + '%' }" />
              <span class="ranking-upload" :style="{ width: (100 * Number(row.sent) / largest) + '%' }" />
            </div>
          </div>
          <div class="ranking-directions">
            <span><AppIcon name="arrowDown" :size="13" /><span class="oc-visually-hidden">{{ tr('monitoring.public.download') }}</span>{{ bytes(row.received) }}</span>
            <span><AppIcon name="arrowUp" :size="13" /><span class="oc-visually-hidden">{{ tr('monitoring.public.upload') }}</span>{{ bytes(row.sent) }}</span>
          </div>
        </RouterLink>
      </li>
    </ol>
    <p v-else class="traffic-empty" role="status">{{
      props.history ? tr('monitoring.networkHistory.unavailable') : status
    }}</p>
  </section>
</template>

<style scoped>
.dashboard-network,
.dashboard-ranking {
  --section-inset: 20px;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.traffic-header {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  justify-content: space-between;
  gap: 5px 12px;
  padding: 16px var(--section-inset) 12px;
}

.dashboard-network h2,
.traffic-header h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 650;
}

.traffic-header > span {
  color: var(--oc-secondary);
  font-size: 12px;
}

.dashboard-network :deep(.metric-chart) {
  padding: 16px var(--section-inset) 10px;
}

.dashboard-network :deep(.chart-header) {
  margin-bottom: 0;
}

.traffic-empty {
  display: grid;
  place-items: center;
  flex: 1;
  min-height: 180px;
  margin: 0;
  padding: var(--section-inset);
  color: var(--oc-muted);
  font-size: 13px;
  text-align: center;
}

.ranking-list {
  display: grid;
  gap: 2px;
  padding: 0 10px 10px;
  margin: 0;
  list-style: none;
}

.ranking-link {
  display: grid;
  grid-template-columns: 16px minmax(0, 1fr) auto;
  align-items: baseline;
  gap: 4px 8px;
  padding: 6px 10px;
  border-radius: var(--oc-radius-control);
  color: var(--oc-text);
  font-size: 12px;
  text-decoration: none;
}

.ranking-link:hover,
.ranking-link:focus-visible {
  background: var(--oc-hover);
}

.ranking-link:focus-visible {
  outline-offset: -2px;
}

.ranking-host {
  min-width: 0;
  overflow-wrap: anywhere;
  font-weight: 550;
}

.ranking-position,
.ranking-directions {
  color: var(--oc-muted);
  font-size: 11px;
}

.ranking-link strong {
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.ranking-track,
.ranking-directions {
  grid-column: 2 / -1;
  display: flex;
}

.ranking-track {
  height: 3px;
  background: var(--oc-hover);
  border-radius: 2px;
  overflow: hidden;
}

.ranking-fill {
  display: flex;
  width: 100%;
  --oc-grow-duration: 700ms;
}

.ranking-download {
  background: var(--oc-primary);
}

.ranking-upload {
  background: var(--oc-success);
}

.ranking-directions {
  flex-wrap: wrap;
  gap: 4px 12px;
  font-variant-numeric: tabular-nums;
}

.ranking-directions > span {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.ranking-directions > span:first-child svg {
  color: var(--oc-primary);
}

.ranking-directions > span:last-child svg {
  color: var(--oc-success);
}

@media (max-width: 600px) {
  .dashboard-network,
  .dashboard-ranking {
    --section-inset: 14px;
  }

  .ranking-list {
    padding-inline: 6px;
  }

  .ranking-link {
    padding-block: 9px;
  }
}
</style>
