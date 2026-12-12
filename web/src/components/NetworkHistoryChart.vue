<script setup lang="ts" generic="T extends ChartPoint">
import { computed } from 'vue'
import { tr } from '@/i18n'
import type { ChartPoint } from '@/apis/monitoring'
import { cumulativeReceive, cumulativeSend, type NetworkRateScale } from '@/networkRates'
import MetricChart from './MetricChart.vue'

const props = defineProps<{
  chart: { points: T[]; scale: NetworkRateScale; byteScale?: NetworkRateScale }
  rateSeries: { key: string; name: string; color: string }[]
  start: number
  end: number
  detail?: boolean
  fixedHeight?: boolean
  connectNulls?: boolean
  matchTooltipMarkers?: boolean
  showTimeTicks?: boolean
  widePlotHeight?: number
}>()
const sample = defineModel<T>('sample')
const series = computed(() => {
  if (!props.chart.byteScale) return props.rateSeries
  return [...props.rateSeries, ...props.rateSeries.map(line => {
    const upload = line.key === 'net_uplink_send'
    return {
      key: upload ? cumulativeSend : cumulativeReceive,
      name: tr(upload ? 'monitoring.networkHistory.sent' : 'monitoring.networkHistory.received'),
      color: line.color,
      dashed: true,
      byteAxis: true,
    }
  })]
})
</script>

<template>
  <MetricChart
    v-model:sample="sample"
    :points="chart.points"
    :series="series"
    :start="start"
    :end="end"
    :network-rate-scale="chart.scale"
    :byte-scale="chart.byteScale"
    :detail="detail"
    :fixed-height="fixedHeight"
    :connect-nulls="connectNulls"
    :match-tooltip-markers="detail || matchTooltipMarkers"
    :show-time-ticks="showTimeTicks"
    :wide-plot-height="widePlotHeight"
  >
    <template v-if="$slots.title" #title><slot name="title" /></template>
    <template v-if="$slots.readout" #readout><slot name="readout" /></template>
  </MetricChart>
  <p v-if="!chart.byteScale" class="oc-muted network-history-note">
    {{ tr('monitoring.networkHistory.unavailable') }}
  </p>
</template>

<style scoped>
.network-history-note {
  margin: 0;
  padding: 0 18px 12px;
  font-size: 12px;
}
</style>
