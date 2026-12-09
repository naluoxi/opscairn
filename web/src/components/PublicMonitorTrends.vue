<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { isAxiosError } from 'axios'
import { tr } from '@/i18n'
import { percent, type ChartPoint } from '@/apis/monitoring'
import { publicMonitorApi, type PublicNode } from '@/apis/publicMonitor'
import { formatNetworkRates, networkRateChart } from '@/networkRates'
import { resourceMetrics } from '@/publicMonitorMetrics'
import { livePoint, trimMonitorHistory } from '@/publicMonitorHistory'
import MetricChart from './MetricChart.vue'

const props = defineProps<{ nodeKey: string; node?: PublicNode; revoked: boolean }>()
const emit = defineEmits<{ unavailable: [] }>()
const hours = ref(1)
const active = ref('cpu')
const windows = [
  [1, 'monitoring.monitoringView.value1XiaoShi'],
  [6, 'monitoring.monitoringView.value6XiaoShi'],
  [24, 'monitoring.monitoringView.value24XiaoShi'],
  [168, 'monitoring.monitoringView.value7Tian'],
  [720, 'monitoring.monitoringView.value30Tian'],
] as const
const points = shallowRef<ChartPoint[]>([])
const end = ref(0)
const ready = ref(false)
const error = ref(false)
const retry = ref(0)
let cutoff = 0
let disconnected = false
const start = computed(() => end.value - hours.value * 3600000)

watch(
  [() => props.nodeKey, hours, retry, () => props.revoked],
  async ([key, range, , revoked], _previous, cleanup) => {
    const request = new AbortController()
    cleanup(() => request.abort())
    points.value = []
    cutoff = 0
    ready.value = false
    error.value = false
    disconnected = false
    if (revoked) return
    try {
      const result = await publicMonitorApi.history(key, range, request.signal)
      if (request.signal.aborted) return
      cutoff = Date.parse(result.end)
      end.value = cutoff
      points.value = result.points.map((point, index, all) => ({
        ...point,
        break_before:
          !index || Date.parse(point.at) - Date.parse(all[index - 1].at) > point.resolution * 1500,
      }))
      ready.value = true
      append(props.node)
    } catch (cause) {
      if (request.signal.aborted) return
      error.value = true
      if (isAxiosError(cause) && cause.response?.status === 404) emit('unavailable')
    }
  },
  { immediate: true },
)

function append(node?: PublicNode) {
  if (!ready.value) return
  if (!node || !node.online) {
    disconnected = true
    return
  }
  if (!node.reported_at || Date.parse(node.reported_at) <= cutoff) return
  const last = points.value[points.value.length - 1]
  const point = livePoint(node, last, disconnected)
  if (!point) return
  disconnected = false
  end.value = Date.parse(point.at)
  points.value = trimMonitorHistory([...points.value, point], end.value, hours.value)
}
watch(() => props.node, append)
const networkChart = computed(() => networkRateChart(points.value, start.value, end.value))
const liveRates = computed(() => formatNetworkRates(props.node, networkChart.value.scale))
const charts = computed(() => [
  ...resourceMetrics.map((metric) => ({
    key: metric.key,
    name: metric.label(),
    value: percent(props.node?.[metric.key]),
    points: points.value.some(point => point.values[metric.key] !== undefined) ? points.value : [],
    series: [{ key: metric.key, name: metric.label(), color: metric.color }],
  })),
  {
    key: 'network',
    points: networkChart.value.points,
    name: tr('monitoring.public.network'),
    value: `↑ ${liveRates.value.send}　↓ ${liveRates.value.receive}`,
    series: [
      { key: 'net_uplink_send', name: tr('monitoring.public.upload'), color: 'var(--oc-primary)' },
      { key: 'net_uplink_recv', name: tr('monitoring.public.download'), color: 'var(--oc-success)' },
    ],
  },
])
</script>

<template>
  <section class="public-trends">
    <div class="section-heading">
      <h2>{{ tr('monitoring.monitoringView.liShiQuShi') }}</h2>
      <select
        v-model="hours"
        class="public-range"
        :aria-label="tr('monitoring.monitoringView.liShiTimeFanWei')"
      >
        <option v-for="[value, label] in windows" :key="value" :value="value">{{ tr(label) }}</option>
      </select>
    </div>
    <div class="metric-tabs" :aria-label="tr('monitoring.monitoringView.liShiQuShi')">
      <button
        v-for="chart in charts"
        :key="chart.key"
        type="button"
        :aria-pressed="active === chart.key"
        @click="active = chart.key"
      >
        {{ chart.name }}
      </button>
    </div>
    <div v-if="error" class="board-message" role="alert">
      {{ tr('monitoring.monitoringView.liShiShuJuLoadFailedQingZhongShi') }}
      <el-button @click="retry++">{{ tr('common.collectionState.retry') }}</el-button>
    </div>
    <div v-else-if="!ready" class="board-message" role="status">
      {{ tr('common.collectionState.loading') }}
    </div>
    <div v-else class="trend-grid">
      <article
        v-for="chart in charts"
        :key="chart.key"
        class="trend-panel"
        :class="{ active: active === chart.key, network: chart.key === 'network' }"
      >
        <MetricChart
          :points="chart.points"
          :series="chart.series"
          :start="start"
          :end="end"
          :percent="chart.key !== 'network'"
          :network-rate-scale="chart.key === 'network' ? networkChart.scale : undefined"
        >
          <template #title>
            <h3>{{ chart.name }}</h3>
          </template>
          <template #readout>
            <strong>{{ chart.value }}</strong>
          </template>
        </MetricChart>
      </article>
    </div>
  </section>
</template>
