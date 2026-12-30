<script setup lang="ts" generic="T extends ChartPoint">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { tr } from '@/i18n'
import type { ChartPoint } from '@/apis/monitoring'
import { cumulativeReceive, cumulativeSend, networkPeakScale, type NetworkRateScale } from '@/networkRates'
import SegmentedControl from './SegmentedControl.vue'
import MetricChart from './MetricChart.vue'

const props = defineProps<{
  chart: { points: T[]; scale: NetworkRateScale; byteScale?: NetworkRateScale }
  rateSeries: { key: string; name: string; color: string }[]
  start: number
  end: number
  detail?: boolean
  fixedHeight?: boolean
  matchTooltipMarkers?: boolean
  showTimeTicks?: boolean
  widePlotHeight?: number
}>()
const sample = defineModel<T>('sample')
const mode = ref('mean')
const mix = ref(0)
const duration = computed(() => props.end - props.start)
const peakScale = computed(() => duration.value >= 6 * 3600000 ? networkPeakScale(props.chart.points) : undefined)
let frame = 0
watch(duration, () => {
  cancelAnimationFrame(frame)
  mode.value = 'mean'
  mix.value = 0
})
onBeforeUnmount(() => cancelAnimationFrame(frame))

function switchMode(next: string) {
  cancelAnimationFrame(frame)
  mode.value = next
  const from = mix.value
  const to = next === 'peak' ? 1 : 0
  if (from === to || window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
    mix.value = to
    return
  }
  const start = performance.now()
  function step(now: number) {
    const t = Math.max(0, Math.min(1, (now - start) / 560))
    mix.value = t === 1 ? to : from + (to - from) * t * t * (3 - 2 * t)
    if (t < 1) frame = requestAnimationFrame(step)
  }
  frame = requestAnimationFrame(step)
}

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
    connect-nulls
    :peak-scale="peakScale"
    :peak-mix="peakScale ? mix : 0"
    :match-tooltip-markers="detail || matchTooltipMarkers"
    :show-time-ticks="showTimeTicks"
    :wide-plot-height="widePlotHeight"
  >
    <template v-if="$slots.title" #title><slot name="title" /></template>
    <template v-if="$slots.readout || peakScale" #readout>
      <div class="network-readout">
        <slot name="readout" />
        <SegmentedControl
          v-if="peakScale"
          class="network-mode"
          size="small"
          :model-value="mode"
          :aria-label="tr('monitoring.public.network')"
          :options="[
            { value: 'mean', label: tr('monitoring.networkHistory.mean') },
            { value: 'peak', label: tr('monitoring.networkHistory.peak') },
          ]"
          @update:model-value="switchMode"
        />
      </div>
    </template>
  </MetricChart>
  <p v-if="!chart.byteScale" class="oc-muted network-history-note">
    {{ tr('monitoring.networkHistory.unavailable') }}
  </p>
</template>

<style scoped>
.network-readout {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 4px 12px;
}

.network-history-note {
  margin: 0;
  padding: 0 18px 12px;
  font-size: 12px;
}
</style>
