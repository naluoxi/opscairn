<script setup lang="ts" generic="T extends Omit<ChartPoint, 'values'> & { values: Record<string, number | null | undefined> }">
import { locale, punctuation, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref, useId, watch, watchPostEffect } from 'vue'
import type { ChartPoint } from '@/apis/monitoring'
import { formatNetworkRate, isNetworkRate, type NetworkRateScale } from '@/networkRates'

const props = defineProps<{
  points: T[]
  series: { key: string; name: string; color: string; dashed?: boolean }[]
  start: number
  end: number
  percent?: boolean
  unit?: string
  networkRateScale?: NetworkRateScale
  divisor?: number
  signed?: boolean
  connectNulls?: boolean
}>()
const hovering = defineModel<T>('sample')
const chartId = useId()
const plot = ref<HTMLElement>()
const tooltipY = ref<number>()
const chartWidth = ref(980)
const compact = computed(() => chartWidth.value < 520)
const chartHeight = computed(() => compact.value ? 232 : 215)
const tooltip = ref<HTMLElement>()
const tooltipPosition = ref({ left: '0px', top: '0px' })
const unit = computed(() => props.networkRateScale?.unit ?? props.unit)
const divisor = computed(() => props.networkRateScale?.divisor ?? props.divisor ?? 1)
const dashPattern = '6 4'
const header = ref<HTMLElement>()
const title = ref<HTMLElement>()
const legend = ref<HTMLElement>()
const readout = ref<HTMLElement>()
const wrapLegend = ref(false)

watchPostEffect((onCleanup) => {
  if (!header.value || !legend.value) return
  const row = header.value
  const items = [title.value, legend.value, readout.value].filter(item => item !== undefined)
  const observer = new ResizeObserver(() => {
    // Observe the legend's contents so moving the legend to a new row does not change its measured width.
    const widths = items.map(item => item.getBoundingClientRect().width).filter(width => width > 0)
    const gap = parseFloat(getComputedStyle(row).columnGap)
    wrapLegend.value = widths.length > 1
      && widths.reduce((sum, width) => sum + width, 0) + gap * (widths.length - 1) > row.getBoundingClientRect().width
  })
  for (const item of [row, ...items]) observer.observe(item)
  onCleanup(() => observer.disconnect())
})

function sampleValue(point: T, key: string) {
  const value = point.values[key]
  if (value == null) return undefined
  return props.networkRateScale && !isNetworkRate(value) ? undefined : value
}

const ticks = [0, 0.5, 1]
const bounds = computed(() => {
  if (props.percent) return { low: 0, high: 100 }
  let low = 0
  let peak = 0
  for (const point of props.points) {
    for (const { key } of props.series) {
      const raw = sampleValue(point, key)
      if (raw === undefined) continue
      const value = raw / divisor.value
      if (!Number.isFinite(value)) continue
      if (props.signed && value < low) low = value
      if (value > peak) peak = value
    }
  }
  if (low === 0 && peak === 0) return { low: 0, high: unit.value ? 0.01 : 1 }
  return { low: low < 0 ? -roundedBound(-low) : 0, high: peak > 0 ? roundedBound(peak) : 0 }
})

function roundedBound(peak: number) {
  // Leave headroom and round the grid interval up to a readable decimal.
  const interval = (peak * 1.05) / 2
  const magnitude = 10 ** Math.floor(Math.log10(interval))
  return Math.ceil(interval / magnitude) * magnitude * 2
}

function valueY(value: number) {
  const { low, high } = bounds.value
  return 180 - ((Math.min(high, Math.max(low, value / divisor.value)) - low) / (high - low)) * 150
}

const zeroY = computed(() => valueY(0))
const zeroOffset = computed(() => (zeroY.value - 30) / 150)

const tickLabels = computed(() =>
  ticks.map((tick) => {
    const { low, high } = bounds.value
    const value = Number((low + (high - low) * tick).toPrecision(2))
    if (props.percent) return `${value}%`
    const label = value > 0 && (high - low) / 2 < 1e-6 ? value.toExponential() : String(value)
    return props.networkRateScale ? `${label} ${props.networkRateScale.unit}` : label
  }),
)
const plotLeft = computed(() =>
  Math.max(45, 12 + 7 * Math.max(...tickLabels.value.map((label) => label.length))),
)
const plotWidth = computed(() => chartWidth.value - plotLeft.value - (compact.value ? 12 : 35))
let observer: ResizeObserver | undefined
let touchOrigin: { x: number; y: number; pointerId: number } | undefined
const hoverX = computed(() =>
  hovering.value
    ? plotLeft.value + ((new Date(hovering.value.at).getTime() - props.start) / (props.end - props.start)) * plotWidth.value
    : 0,
)
const markers = computed(() =>
  hovering.value
    ? props.series.flatMap((line) => {
        const value = sampleValue(hovering.value!, line.key)
        return value === undefined
          ? []
          : [
              {
                ...line,
                y: valueY(value),
              },
            ]
      })
    : [],
)

watch(hovering, (sample) => {
  if (!sample) tooltipY.value = undefined
})

watchPostEffect(() => {
  if (!hovering.value || !plot.value || !tooltip.value) return
  const rect = plot.value.getBoundingClientRect()
  const scale = rect.width / chartWidth.value
  const x = hoverX.value * scale
  const y = (tooltipY.value ?? 48) * scale
  const width = tooltip.value.offsetWidth
  const height = tooltip.value.offsetHeight
  tooltipPosition.value = {
    left: `${Math.max(8, Math.min(rect.width - width - 8, x + width + 20 < rect.width ? x + 16 : x - width - 16))}px`,
    top: `${Math.max(8, Math.min(Math.max(8, rect.height - height - 8), y - 18))}px`,
  }
})

function formatValue(value: number | undefined): string {
  if (props.networkRateScale) return formatNetworkRate(value, props.networkRateScale)
  if (value === undefined) return '—'
  const scaled = value / divisor.value
  if (props.percent) return `${scaled.toFixed(1)}%`
  const formatted = scaled > 0 && scaled < 0.01 ? Number(scaled.toPrecision(2)) : scaled.toFixed(2)
  return `${formatted}${props.unit ? ` ${props.unit}` : ''}`
}
type PlotPoint = { x: number; y: number }

function coordinates({ x, y }: PlotPoint) {
  return `${x.toFixed(2)},${y.toFixed(2)}`
}

function tangent(before: number, after: number) {
  // Keep turns at the sample and limit the slope on uneven intervals.
  return Math.sign(before) === Math.sign(after)
    ? Math.sign(before) * Math.min(Math.abs(before), Math.abs(after))
    : 0
}

function smoothSegment(run: PlotPoint[], index: number) {
  const left = run[index - 1]
  const right = run[index]
  const width = right.x - left.x
  if (width <= 0) return ` L${coordinates(right)}`
  const previous = run[index - 2]
  const next = run[index + 1]
  const slope = (right.y - left.y) / width
  const leftSlope = previous && previous.x < left.x
    ? tangent((left.y - previous.y) / (left.x - previous.x), slope)
    : slope
  const rightSlope = next && next.x > right.x
    ? tangent(slope, (next.y - right.y) / (next.x - right.x))
    : slope
  // Short handles keep the curve local. Both controls stay between the sample heights.
  const handle = width * 0.22
  const first = coordinates({ x: left.x + handle, y: left.y + handle * leftSlope })
  const second = coordinates({ x: right.x - handle, y: right.y - handle * rightSlope })
  return ` C${first} ${second} ${coordinates(right)}`
}

const paths = computed(() =>
  props.series.map((series, index) => {
    const runs: PlotPoint[][] = []
    let previous: T | undefined
    for (const point of props.points) {
      const continuous =
        previous && (point.break_before !== undefined
          ? !point.break_before
          : new Date(point.at).getTime() - new Date(previous.at).getTime() <= point.resolution * 2000)
      const value = sampleValue(point, series.key)
      if (value === undefined) {
        // An empty observation can still mark a break before the next drawable sample.
        if (!props.connectNulls || !continuous) previous = undefined
        continue
      }
      const x =
        plotLeft.value + ((new Date(point.at).getTime() - props.start) / (props.end - props.start)) * plotWidth.value
      const y = valueY(value)
      if (!continuous) runs.push([])
      runs[runs.length - 1].push({ x, y })
      previous = point
    }
    let path = ''
    let area = ''
    let isolated = ''
    for (const points of runs) {
      const first = points[0]
      const last = points[points.length - 1]
      let run = ` M${coordinates(first)}`
      for (let pointIndex = 1; pointIndex < points.length; pointIndex++) {
        run += smoothSegment(points, pointIndex)
      }
      path += run
      // Draw isolated observations with a round cap, independent of the series' stroke pattern.
      if (points.length === 1) isolated += `${run} l0,0`
      if (!series.dashed && last.x > first.x) {
        const zero = zeroY.value
        area += `${run} L${coordinates({ x: last.x, y: zero })} L${coordinates({ x: first.x, y: zero })} Z`
      }
    }
    return { ...series, path, area, isolated, gradientId: `${chartId}-area-${index}` }
  }),
)
const areaPaths = computed(() => paths.value.filter(line => line.area))

function hover(event: PointerEvent) {
  if (!(event.currentTarget instanceof SVGSVGElement)) return
  const svg = event.currentTarget
  const matrix = svg.getScreenCTM()
  if (!matrix) return
  const point = new DOMPoint(event.clientX, event.clientY).matrixTransform(matrix.inverse())
  if (point.x < plotLeft.value || point.x > plotLeft.value + plotWidth.value || point.y < 30 || point.y > 180) {
    hovering.value = undefined
    return
  }
  const instant = props.start + ((point.x - plotLeft.value) / plotWidth.value) * (props.end - props.start)
  const nearest = props.points.reduce<T | undefined>(
    (best, item) =>
      !best ||
      Math.abs(new Date(item.at).getTime() - instant) <
        Math.abs(new Date(best.at).getTime() - instant)
        ? item
        : best,
    undefined,
  )
  // Touch targets allow a small pixel radius without selecting across large data gaps.
  const pixelTolerance = event.pointerType !== 'mouse' ? 12 : nearest?.break_before !== undefined ? 6 : 0
  const timeTolerance = (props.end - props.start) / plotWidth.value * pixelTolerance
  if (!nearest || Math.abs(new Date(nearest.at).getTime() - instant) > Math.max(nearest.resolution * 2000, timeTolerance)) {
    hovering.value = undefined
    return
  }
  tooltipY.value = point.y
  hovering.value = nearest
}

function pointerDown(event: PointerEvent) {
  if (event.pointerType === 'mouse') return
  hovering.value = undefined
  touchOrigin = { x: event.clientX, y: event.clientY, pointerId: event.pointerId }
}

function pointerUp(event: PointerEvent) {
  const origin = touchOrigin
  touchOrigin = undefined
  if (origin?.pointerId !== event.pointerId) return
  if (Math.hypot(event.clientX - origin.x, event.clientY - origin.y) <= 12) hover(event)
}

onMounted(() => {
  if (plot.value) {
    chartWidth.value = Math.max(240, Math.round(plot.value.getBoundingClientRect().width))
    observer = new ResizeObserver(([entry]) => {
      if (!entry) return
      const width = Math.max(240, Math.round(entry.contentRect.width))
      if (width === chartWidth.value) return
      chartWidth.value = width
    })
    observer.observe(plot.value)
  }
})

onBeforeUnmount(() => {
  observer?.disconnect()
})
</script>

<template>
  <div class="metric-chart">
    <div
      v-if="$slots.title || series.length || $slots.readout"
      ref="header"
      class="chart-header"
      :class="{ 'chart-header-wrap': wrapLegend }"
    >
      <div v-if="$slots.title" ref="title" class="chart-title">
        <slot name="title" />
      </div>
      <div v-if="series.length" class="chart-legend">
        <div ref="legend" class="chart-legend-items">
          <span v-for="line in series" :key="line.key" class="chart-legend-item">
            <svg v-if="line.dashed" viewBox="0 0 16 8" aria-hidden="true">
              <path d="M0,4 H16" :stroke="line.color" stroke-width="2" :stroke-dasharray="dashPattern" />
            </svg>
            <i v-else aria-hidden="true" :style="{ background: line.color }" />
            {{ line.name }}{{ unit ? ` ${unit}` : '' }}
          </span>
        </div>
      </div>
      <div v-if="$slots.readout" ref="readout" class="chart-readout">
        <slot name="readout" />
      </div>
    </div>
    <div ref="plot" class="chart-plot">
      <svg
        :viewBox="`0 0 ${chartWidth} ${chartHeight}`"
        role="img"
        :aria-label="tr('common.metricChart.historyFor', { series: series.map(item => item.name).join(punctuation.list) })"
        @pointermove="(event: PointerEvent) => { if (event.pointerType === 'mouse') hover(event) }"
        @pointerleave="(event: PointerEvent) => { if (event.pointerType === 'mouse') hovering = undefined }"
        @pointerdown="pointerDown"
        @pointerup="pointerUp"
        @pointercancel="touchOrigin = undefined"
      >
        <defs v-if="areaPaths.length">
          <linearGradient
            v-for="line in areaPaths"
            :id="line.gradientId"
            :key="line.key"
            gradientUnits="userSpaceOnUse"
            x1="0"
            y1="30"
            x2="0"
            y2="180"
          >
            <stop v-if="zeroOffset > 0" offset="0" :stop-color="line.color" stop-opacity="0.20" />
            <stop :offset="zeroOffset" :stop-color="line.color" stop-opacity="0" />
            <stop v-if="zeroOffset < 1" offset="1" :stop-color="line.color" stop-opacity="0.20" />
          </linearGradient>
        </defs>
        <g v-for="(tick, index) in ticks" :key="tick">
          <line
            :x1="plotLeft"
            :x2="plotLeft + plotWidth"
            :y1="180 - tick * 150"
            :y2="180 - tick * 150"
            stroke="var(--oc-border)"
            stroke-dasharray="4 4"
          />
          <text :x="plotLeft - 9" :y="184 - tick * 150" text-anchor="end">
            {{ tickLabels[index] }}
          </text>
        </g>
        <g v-if="areaPaths.length" aria-hidden="true" pointer-events="none">
          <path v-for="line in areaPaths" :key="line.key" :d="line.area" :fill="`url(#${line.gradientId})`" />
        </g>
        <path
          v-for="line in paths"
          :key="line.key"
          :d="line.path"
          fill="none"
          :stroke="line.color"
          stroke-width="2"
          :stroke-dasharray="line.dashed ? dashPattern : undefined"
          stroke-linejoin="round"
          :stroke-linecap="points[0]?.break_before !== undefined ? 'round' : undefined"
        />
        <g aria-hidden="true">
          <path
            v-for="line in paths.filter(line => line.isolated)"
            :key="line.key"
            :d="line.isolated"
            fill="none"
            :stroke="line.color"
            stroke-width="2"
            stroke-linecap="round"
          />
        </g>
        <g v-if="hovering">
          <line
            :x1="hoverX"
            :x2="hoverX"
            y1="30"
            y2="180"
            stroke="var(--oc-muted)"
            stroke-dasharray="4 4"
          />
          <circle
            v-for="marker in markers"
            :key="marker.key"
            :cx="hoverX"
            :cy="marker.y"
            r="4"
            :fill="marker.color"
            stroke="var(--oc-surface)"
            stroke-width="2"
          />
        </g>
        <text :x="plotLeft" y="207">
          <template v-if="compact">
            <tspan :x="plotLeft">{{ new Date(start).toLocaleDateString(locale, { month: 'numeric', day: 'numeric' }) }}</tspan>
            <tspan :x="plotLeft" dy="16">{{ new Date(start).toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit' }) }}</tspan>
          </template>
          <template v-else>{{ new Date(start).toLocaleString(locale) }}</template>
        </text>
        <text :x="plotLeft + plotWidth" y="207" text-anchor="end">
          <template v-if="compact">
            <tspan :x="plotLeft + plotWidth">{{ new Date(end).toLocaleDateString(locale, { month: 'numeric', day: 'numeric' }) }}</tspan>
            <tspan :x="plotLeft + plotWidth" dy="16">{{ new Date(end).toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit' }) }}</tspan>
          </template>
          <template v-else>{{ new Date(end).toLocaleString(locale) }}</template>
        </text>
        <text v-if="!points.length" :x="plotLeft + plotWidth / 2" y="110" text-anchor="middle">{{ tr('common.metricChart.ciTimeDuanZanWuCaiYangShuJu') }}</text>
      </svg>
      <div
        v-if="hovering"
        ref="tooltip"
        class="chart-tooltip"
        role="tooltip"
        :style="tooltipPosition"
      >
        <div class="tooltip-time">{{ new Date(hovering.at).toLocaleString(locale) }}</div>
        <div v-for="line in series" :key="line.key" class="tooltip-row">
          <i :style="{ background: line.color }" />
          <span>{{ line.name }}</span>
          <strong>{{ formatValue(sampleValue(hovering, line.key)) }}</strong>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.metric-chart {
  padding: 20px;
}

.chart-header {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 6px 12px;
  margin-bottom: 10px;
}

.chart-title,
.chart-readout,
.chart-legend {
  flex: 0 0 auto;
  max-width: 100%;
  overflow-wrap: anywhere;
}

.chart-title {
  margin-inline-end: auto;
}

.chart-title:empty,
.chart-readout:empty {
  display: none;
}

.chart-readout {
  margin-inline-start: auto;
}

.chart-header:has(> .chart-title:not(:empty)) .chart-legend {
  margin-inline-start: auto;
}

.chart-header:not(.chart-header-wrap):has(> .chart-title:not(:empty)) .chart-legend + .chart-readout {
  margin-inline-start: 0;
}

.chart-header-wrap .chart-legend {
  order: 1;
  flex-basis: 100%;
}

.chart-legend-items {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  width: max-content;
  max-width: 100%;
  gap: 6px 12px;
  font-size: 12px;
}

.chart-header:has(> .chart-title:not(:empty)) .chart-legend-items {
  justify-content: flex-end;
  margin-inline-start: auto;
}

.chart-legend-item {
  max-width: 100%;
}

.chart-legend i,
.chart-legend svg {
  display: inline-block;
  margin-inline-end: 4px;
  vertical-align: middle;
}

.chart-legend i {
  width: 7px;
  height: 7px;
  border-radius: 50%;
}

.chart-legend svg {
  width: 16px;
  height: 8px;
}

svg {
  width: 100%;
  display: block;
  touch-action: pan-y pinch-zoom;
}

svg text {
  fill: var(--oc-muted);
  font-size: 11px;
}

.chart-plot {
  position: relative;
}

.chart-tooltip {
  position: absolute;
  z-index: 1;
  width: max-content;
  min-width: min(200px, 100%);
  max-width: calc(100% - 16px);
  padding: 12px 14px;
  border: 1px solid var(--oc-border);
  border-radius: 8px;
  background: var(--oc-surface);
  box-shadow: 0 6px 22px rgb(25 40 60 / 12%);
  pointer-events: none;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.tooltip-time {
  color: var(--oc-muted);
  margin-bottom: 10px;
  font-size: 11px;
}

.tooltip-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 8px;
}

.tooltip-row i {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}

.tooltip-row strong {
  margin-left: auto;
  padding-left: 16px;
  font-weight: 500;
}

@media (max-width: 600px) {
  .metric-chart {
    padding: 16px 12px;
  }

  .chart-legend-items {
    font-size: 13px;
  }

  svg text {
    font-size: 12px;
  }

  .chart-tooltip {
    font-size: 13px;
  }
}
</style>
