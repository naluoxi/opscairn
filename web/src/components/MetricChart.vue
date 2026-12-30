<script setup lang="ts" generic="T extends Omit<ChartPoint, 'values'> & { values: Record<string, number | null | undefined> }">
import { locale, punctuation, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref, useId, watch, watchPostEffect } from 'vue'
import type { ChartPoint } from '@/apis/monitoring'
import { formatNetworkRate, isNetworkRate, type NetworkRateScale } from '@/networkRates'

const props = defineProps<{
  points: T[]
  series: { key: string; name: string; color: string; dashed?: boolean; byteAxis?: boolean }[]
  start: number
  end: number
  percent?: boolean
  unit?: string
  networkRateScale?: NetworkRateScale
  byteScale?: NetworkRateScale
  peakScale?: NetworkRateScale
  peakMix?: number
  detail?: boolean
  fixedHeight?: boolean
  showTimeTicks?: boolean
  widePlotHeight?: number
  divisor?: number
  signed?: boolean
  connectNulls?: boolean
  matchTooltipMarkers?: boolean
}>()
const hovering = defineModel<T>('sample')
const chartId = useId()
const revealId = chartId + '-reveal'
const plot = ref<HTMLElement>()
const tooltipY = ref<number>()
const chartWidth = ref(980)
const compact = computed(() => chartWidth.value < 520)
const baseChartHeight = computed(() => compact.value ? 232 : 215)
const naturalChartHeight = computed(() => baseChartHeight.value + (compact.value ? 0 : (props.widePlotHeight ?? 150) - 150))
const plotHeight = ref<number>()
const chartHeight = computed(() => props.byteScale && props.fixedHeight && plotHeight.value
  ? Math.min(naturalChartHeight.value, plotHeight.value)
  : naturalChartHeight.value)
const plotTop = 30
const plotBottom = computed(() => 180 + chartHeight.value - baseChartHeight.value)
const plotSpan = computed(() => plotBottom.value - plotTop)
const timeLabelY = computed(() => plotBottom.value + 27)
const tooltip = ref<HTMLElement>()
const tooltipPosition = ref({ left: '0px', top: '0px' })
const rateScale = computed(() => (props.peakMix ?? 0) >= 0.5 ? props.peakScale : props.networkRateScale)
const unit = computed(() => rateScale.value?.unit ?? props.unit)
const divisor = computed(() => rateScale.value?.divisor ?? props.divisor ?? 1)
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
  function measure() {
    // Observe the legend's contents so moving the legend to a new row does not change its measured width.
    const widths = items.map(item => item.getBoundingClientRect().width).filter(width => width > 0)
    const gap = parseFloat(getComputedStyle(row).columnGap)
    wrapLegend.value = widths.length > 1
      && widths.reduce((sum, width) => sum + width, 0) + gap * (widths.length - 1) > row.getBoundingClientRect().width
  }
  // Size the first snapshot now. Subsequent wraps resize the observed row,
  // so apply them outside the ResizeObserver notification cycle.
  measure()
  let frame = 0
  const observer = new ResizeObserver(() => {
    if (frame) return
    frame = requestAnimationFrame(() => {
      frame = 0
      measure()
    })
  })
  for (const item of [row, ...items]) observer.observe(item)
  onCleanup(() => {
    observer.disconnect()
    cancelAnimationFrame(frame)
  })
})

function observedValue(point: T, key: string) {
  const value = point.values[key]
  if (value == null) return undefined
  return props.networkRateScale && !isNetworkRate(value) ? undefined : value
}

// Interpolate screen heights, not raw byte rates. A change of unit or a
// very large peak must not consume most of the motion in the first frame.
function sampleValue(point: T, key: string) {
  const mean = observedValue(point, key)
  if (!props.peakScale || key !== 'net_uplink_send' && key !== 'net_uplink_recv') return mean
  const mix = props.peakMix
  if (!mix) return mean
  const peak = point.maximum?.[key]
  if (!isNetworkRate(peak) || mean === undefined) return undefined
  if (mix === 1) return peak
  return ((1 - mix) * mean / meanHigh.value + mix * peak / peakHigh.value) * rateHigh.value
}

const meanHigh = computed(() => rateBound(false, props.networkRateScale))
const peakHigh = computed(() => rateBound(true, props.peakScale))
const rateHigh = computed(() => {
  const mix = props.peakMix ?? 0
  return meanHigh.value * (1 - mix) + peakHigh.value * mix
})

function rateBound(maximum: boolean, scale?: NetworkRateScale) {
  if (!scale) return 1
  let high = 0
  for (const point of props.points) {
    for (const { key, byteAxis } of props.series) {
      if (byteAxis) continue
      const mean = observedValue(point, key)
      const value = maximum ? point.maximum?.[key] : mean
      if (mean !== undefined && isNetworkRate(value)) high = Math.max(high, value)
    }
  }
  return (high ? roundedBound(high / scale.divisor) : 0.01) * scale.divisor
}

const ticks = [0, 0.5, 1]
const bounds = computed(() => {
  if (props.peakScale) return { low: 0, high: rateHigh.value / divisor.value }
  if (props.percent) return { low: 0, high: 100 }
  let low = 0
  let peak = 0
  for (const point of props.points) {
    for (const { key, byteAxis } of props.series) {
      if (byteAxis) continue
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

const byteHigh = computed(() => {
  let peak = 0
  for (const point of props.points) {
    for (const line of props.series) {
      if (line.byteAxis) peak = Math.max(peak, (sampleValue(point, line.key) ?? 0) / (props.byteScale?.divisor ?? 1))
    }
  }
  return peak > 0 ? roundedBound(peak) : 1
})

function valueY(value: number, byteAxis?: boolean) {
  const { low, high } = byteAxis ? { low: 0, high: byteHigh.value } : bounds.value
  const scale = byteAxis ? props.byteScale?.divisor ?? 1 : divisor.value
  return plotBottom.value - ((Math.min(high, Math.max(low, value / scale)) - low) / (high - low)) * plotSpan.value
}

const zeroY = computed(() => valueY(0))
const zeroOffset = computed(() => (zeroY.value - plotTop) / plotSpan.value)

function tickLabel(tick: number, low: number, high: number, scale?: NetworkRateScale) {
  const value = Number((low + (high - low) * tick).toPrecision(2))
  if (props.percent) return `${value}%`
  const label = value > 0 && (high - low) / 2 < 1e-6 ? value.toExponential() : String(value)
  return scale ? `${label} ${scale.unit}` : label
}

const tickLabels = computed(() =>
  ticks.map(tick => tickLabel(tick, bounds.value.low, bounds.value.high, rateScale.value)),
)
const axisLabelInset = 5
const byteLabels = computed(() => props.byteScale
  ? ticks.map(tick => `${Number((tick * byteHigh.value).toPrecision(2))} ${props.byteScale?.unit}`)
  : [])
const timeTicks = computed(() => {
  if (!props.showTimeTicks || chartWidth.value < 280) return []
  const fractions = compact.value ? [0.5] : [0.25, 0.5, 0.75]
  return fractions.map(fraction => ({
    x: chartWidth.value * fraction,
    label: new Date(props.start + (props.end - props.start) * fraction)
      .toLocaleTimeString(locale.value, { hour: '2-digit', minute: '2-digit' }),
  }))
})
let observer: ResizeObserver | undefined
let touchOrigin: { x: number; y: number; pointerId: number } | undefined
const hoverX = computed(() =>
  hovering.value ? sampleX(shownSample.value ?? hovering.value) : 0,
)
const shownSample = computed(() => props.networkRateScale && hovering.value
  ? props.points.find(point => point.at === hovering.value?.at) ?? hovering.value
  : hovering.value)
const markers = computed(() =>
  shownSample.value
    ? props.series.flatMap((line) => {
        const value = sampleValue(shownSample.value!, line.key)
        return value === undefined
          ? []
          : [
              {
                ...line,
                y: valueY(value, line.byteAxis),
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
  const scale = Math.min(rect.width / chartWidth.value, rect.height / chartHeight.value)
  const x = hoverX.value * scale + (rect.width - chartWidth.value * scale) / 2
  const y = (tooltipY.value ?? 48) * scale + (rect.height - chartHeight.value * scale) / 2
  const width = tooltip.value.offsetWidth
  const height = tooltip.value.offsetHeight
  tooltipPosition.value = {
    left: `${Math.max(8, Math.min(rect.width - width - 8, x + width + 20 < rect.width ? x + 16 : x - width - 16))}px`,
    top: `${Math.max(8, Math.min(Math.max(8, rect.height - height - 8), y - 18))}px`,
  }
})

const tooltipTime = computed(() => {
  const point = shownSample.value
  if (!point) return ''
  if (!props.peakScale || !point.bucket_start || !point.bucket_end || point.bucket_start === point.bucket_end) {
    return new Date(sampleTime(point)).toLocaleString(locale.value)
  }
  const start = new Date(point.bucket_start)
  const end = new Date(point.bucket_end)
  const date = new Intl.DateTimeFormat(locale.value, { month: 'numeric', day: 'numeric' })
  const time = new Intl.DateTimeFormat(locale.value, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
  const lastDay = date.format(start) === date.format(end) ? '' : date.format(end) + ' '
  return `${date.format(start)} ${time.format(start)} – ${lastDay}${time.format(end)}`
})

const tooltipRows = computed(() => {
  const point = shownSample.value
  if (!point) return []
  const rows = props.series.map(line => ({
    ...line, value: formatValue(observedValue(point, line.key), line.byteAxis),
  }))
  if (!props.peakScale) return rows
  const rates = rows.filter(row => !row.byteAxis)
  const directions = rates.map(row => tr(row.key === 'net_uplink_send' ? 'monitoring.public.upload' : 'monitoring.public.download'))
  return [
    ...rates.map((row, i) => ({ ...row, name: tr('monitoring.networkHistory.meanRate', { direction: directions[i] }) })),
    ...rates.map((row, i) => ({
      ...row, key: row.key + '-peak', name: tr('monitoring.networkHistory.peakRate', { direction: directions[i] }),
      value: formatNetworkRate(point.maximum?.[row.key], props.peakScale),
    })),
    ...rows.filter(row => row.byteAxis),
  ]
})

function formatValue(value: number | undefined, byteAxis?: boolean): string {
  if (byteAxis) return formatNetworkRate(value, props.byteScale)
  if (props.networkRateScale) return formatNetworkRate(value, props.networkRateScale)
  if (value === undefined) return '—'
  const scaled = value / divisor.value
  if (props.percent) return `${scaled.toFixed(1)}%`
  const formatted = scaled > 0 && scaled < 0.01 ? Number(scaled.toPrecision(2)) : scaled.toFixed(2)
  return `${formatted}${props.unit ? ` ${props.unit}` : ''}`
}

function legendUnit(byteAxis?: boolean) {
  const label = byteAxis ? props.byteScale?.unit : unit.value
  return label ? ` ${label}` : ''
}
type PlotPoint = { x: number; y: number }

function sampleTime(point: T) {
  return Date.parse(props.networkRateScale && point.bucket_end ? point.bucket_end : point.at)
}

function sampleX(point: T) {
  return (sampleTime(point) - props.start) / (props.end - props.start) * chartWidth.value
}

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

// Keep the byte paths cached while the rate paths animate.
const pathSources = computed(() =>
  props.series.map((series, index) => computed(() => {
    const runs: PlotPoint[][] = []
    let previous: T | undefined
    for (const point of props.points) {
      const seriesBreak = point.series_break_before?.[series.key]
      const continuous =
        previous && !seriesBreak && !point.break_before && (
          point.break_before === false || (props.connectNulls && seriesBreak === false) ||
          new Date(point.at).getTime() - new Date(previous.at).getTime() <= point.resolution * 2000
        )
      const value = sampleValue(point, series.key)
      if (value === undefined) {
        // An empty observation can still mark a break before the next drawable sample.
        if (!props.connectNulls || !continuous || (props.peakScale && !series.byteAxis)) previous = undefined
        continue
      }
      const x = sampleX(point)
      const y = valueY(value, series.byteAxis)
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
  })),
)
const paths = computed(() => pathSources.value.map(source => source.value))
// Keep live updates and responsive layout changes from replaying a completed reveal.
const windowDuration = computed(() => props.end - props.start)
const revealed = ref(false)
watch(windowDuration, () => { revealed.value = false })
const revealClip = computed(() =>
  !revealed.value && paths.value.some(line => line.path) ? `url(#${revealId})` : undefined,
)
const areaPaths = computed(() => paths.value.filter(line => line.area))

// Estimate the space occupied by inset labels without measuring SVG text on every update.
function labelWidth(labels: string[]) {
  return labels.length ? axisLabelInset + Math.max(...labels.map(label => label.length)) * 7 + 3 : 0
}

const tickPositions = computed(() => {
  const heights: number[] = []
  if (props.detail) {
    const left = props.peakScale ? labelWidth(['1000 KiB/s']) : labelWidth(tickLabels.value)
    const right = chartWidth.value - labelWidth(byteLabels.value)
    for (const point of props.points) {
      const x = sampleX(point)
      if (x < 0 || x > chartWidth.value || (x > left && (!props.byteScale || x < right))) continue
      for (const line of props.series) {
        if (props.peakScale && !line.byteAxis) {
          const mean = observedValue(point, line.key)
          const peak = point.maximum?.[line.key]
          if (mean !== undefined) heights.push(plotBottom.value - mean / meanHigh.value * plotSpan.value)
          if (isNetworkRate(peak)) heights.push(plotBottom.value - peak / peakHigh.value * plotSpan.value)
          continue
        }
        const value = sampleValue(point, line.key)
        if (value !== undefined) heights.push(valueY(value, line.byteAxis))
      }
    }
  }
  // Keep both axes aligned. Try small shifts inside the plot, closest to the original first.
  return ticks.map(tick => {
    const grid = plotBottom.value - tick * plotSpan.value
    const offsets = tick === 1 ? [16, 12, 11, 26] : tick === 0 ? [-6, -7, -14, -22] : [-6, 15]
    // Allow 10 px above and 2 px below the text baseline for the 11–12 px tick font.
    const clear = offsets.find(dy => heights.every(y => y < grid + dy - 10 || y > grid + dy + 2))
    return grid + (clear ?? offsets[0])
  })
})

const gridClip = chartId + '-grid'
const labelClip = chartId + '-labels'

// Roll the two scales through the same viewport. Keep zero anchored and
// carry a shared tick across just one grid interval if the scale doubles.
const axisRows = computed(() => {
  const mix = props.peakMix ?? 0
  const rows = ticks.map((tick, index) => ({
    label: tickLabels.value[index],
    grid: plotBottom.value - tick * plotSpan.value,
    y: tickPositions.value[index],
  }))
  if (!props.peakScale || !props.networkRateScale || !mix || mix === 1 || meanHigh.value === peakHigh.value) return rows

  const ascending = peakHigh.value > meanHigh.value
  const lower = ascending ? meanHigh.value : peakHigh.value
  const upper = ascending ? peakHigh.value : meanHigh.value
  const small = ascending ? props.networkRateScale : props.peakScale
  const large = ascending ? props.peakScale : props.networkRateScale
  const progress = ascending ? mix : 1 - mix
  const shared = upper === lower * 2
  const distance = plotSpan.value * (shared ? 0.5 : 1)
  const moving = [rows[0]]
  for (const index of [1, 2]) {
    const row = rows[index]
    const shift = progress * distance
    const offset = shared && index === 2
      ? (rows[1].y - rows[1].grid - (row.y - row.grid)) * progress
      : 0
    moving.push({
      label: tickLabel(ticks[index], 0, lower / small.divisor, small),
      grid: row.grid + shift,
      y: row.y + shift + offset,
    })
    if (shared && index === 1) continue
    moving.push({
      label: tickLabel(ticks[index], 0, upper / large.divisor, large),
      grid: row.grid + shift - distance,
      y: row.y + shift - distance,
    })
  }
  return moving
})

function hover(event: PointerEvent) {
  if (!(event.currentTarget instanceof SVGSVGElement)) return
  const svg = event.currentTarget
  const matrix = svg.getScreenCTM()
  if (!matrix) return
  const point = new DOMPoint(event.clientX, event.clientY).matrixTransform(matrix.inverse())
  if (point.x < 0 || point.x > chartWidth.value || point.y < plotTop || point.y > plotBottom.value) {
    hovering.value = undefined
    return
  }
  const instant = props.start + point.x / chartWidth.value * (props.end - props.start)
  const nearest = props.points.reduce<T | undefined>(
    (best, item) =>
      !best ||
      Math.abs(sampleTime(item) - instant) <
        Math.abs(sampleTime(best) - instant)
        ? item
        : best,
    undefined,
  )
  // Touch targets allow a small pixel radius without selecting across large data gaps.
  const pixelTolerance = event.pointerType !== 'mouse' ? 12 : nearest?.break_before !== undefined ? 6 : 0
  const timeTolerance = (props.end - props.start) / chartWidth.value * pixelTolerance
  if (!nearest || Math.abs(sampleTime(nearest) - instant) > Math.max(nearest.resolution * 2000, timeTolerance)) {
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
      chartWidth.value = Math.max(240, Math.round(entry.contentRect.width))
      plotHeight.value = entry.contentRect.height
    })
    observer.observe(plot.value)
  }
})

onBeforeUnmount(() => {
  observer?.disconnect()
})
</script>

<template>
  <div
    class="metric-chart"
    :class="{ 'metric-chart-dual-axis': byteScale, 'monitor-history': detail }"
    :style="byteScale && fixedHeight ? { '--chart-natural-height': `${naturalChartHeight}px` } : undefined"
  >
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
        <div ref="legend" class="chart-legend-items" :class="{ 'chart-legend-pairs': byteScale && compact }">
          <span v-for="line in series" :key="line.key" class="chart-legend-item">
            <svg v-if="line.dashed" viewBox="0 0 16 8" aria-hidden="true">
              <path d="M0,4 H16" :stroke="line.color" stroke-width="2" :stroke-dasharray="dashPattern" />
            </svg>
            <i v-else aria-hidden="true" :style="{ background: line.color }" />
            <span v-if="peakScale && !line.byteAxis" class="rate-label">
              {{ line.name }} <span>{{ legendUnit() }}</span>
            </span>
            <span v-else>{{ line.name }}{{ legendUnit(line.byteAxis) }}</span>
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
        <defs>
          <clipPath v-if="revealClip" :id="revealId">
            <rect
              :key="windowDuration"
              class="oc-chart-grow"
              x="-2"
              :width="chartWidth + 4"
              :height="chartHeight"
              @animationend="revealed = true"
            />
          </clipPath>
          <linearGradient
            v-for="line in areaPaths"
            :id="line.gradientId"
            :key="line.key"
            gradientUnits="userSpaceOnUse"
            x1="0"
            :y1="plotTop"
            x2="0"
            :y2="plotBottom"
          >
            <stop v-if="zeroOffset > 0" offset="0" :stop-color="line.color" stop-opacity="0.20" />
            <stop :offset="zeroOffset" :stop-color="line.color" stop-opacity="0" />
            <stop v-if="zeroOffset < 1" offset="1" :stop-color="line.color" stop-opacity="0.20" />
          </linearGradient>
          <clipPath :id="gridClip">
            <rect :y="plotTop - 0.5" :width="chartWidth" :height="plotSpan + 1" />
          </clipPath>
          <clipPath :id="labelClip">
            <rect :y="plotTop" :width="chartWidth" :height="tickPositions[0] - plotTop - 13" />
          </clipPath>
        </defs>
        <g :clip-path="peakScale ? `url(#${gridClip})` : undefined">
          <line
            v-for="(row, index) in axisRows"
            :key="index"
            x1="0"
            :x2="chartWidth"
            :y1="row.grid"
            :y2="row.grid"
            stroke="var(--oc-border)"
            stroke-dasharray="4 4"
          />
        </g>
        <g v-for="tick in timeTicks" :key="tick.x" pointer-events="none">
          <line :x1="tick.x" :x2="tick.x" :y1="plotTop" :y2="plotBottom" stroke="var(--oc-border)" stroke-dasharray="2 6" />
          <text :x="tick.x" :y="timeLabelY" text-anchor="middle">{{ tick.label }}</text>
        </g>
        <g v-if="areaPaths.length" :clip-path="revealClip" aria-hidden="true" pointer-events="none">
          <path v-for="line in areaPaths" :key="line.key" :d="line.area" :fill="`url(#${line.gradientId})`" />
        </g>
        <path
          v-for="line in paths"
          :key="line.key"
          :d="line.path"
          :clip-path="revealClip"
          fill="none"
          :stroke="line.color"
          stroke-width="2"
          :stroke-dasharray="line.dashed ? dashPattern : undefined"
          stroke-linejoin="round"
          :stroke-linecap="points[0]?.break_before !== undefined ? 'round' : undefined"
        />
        <g :clip-path="revealClip" aria-hidden="true">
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
        <g class="chart-overlay-axis" pointer-events="none">
          <text :x="axisLabelInset" :y="axisRows[0].y">{{ axisRows[0].label }}</text>
          <g :clip-path="peakScale ? `url(#${labelClip})` : undefined">
            <text v-for="(row, index) in axisRows.slice(1)" :key="index" :x="axisLabelInset" :y="row.y">
              {{ row.label }}
            </text>
          </g>
          <text
            v-for="(label, index) in byteLabels"
            :key="index"
            :x="chartWidth - axisLabelInset"
            :y="tickPositions[index]"
            text-anchor="end"
            class="chart-byte-tick"
          >{{ label }}</text>
        </g>
        <g v-if="hovering">
          <line
            :x1="hoverX"
            :x2="hoverX"
            :y1="plotTop"
            :y2="plotBottom"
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
        <text x="0" :y="timeLabelY">
          <template v-if="compact">
            <tspan x="0">{{ new Date(start).toLocaleDateString(locale, { month: 'numeric', day: 'numeric' }) }}</tspan>
            <tspan x="0" dy="16">{{ new Date(start).toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit' }) }}</tspan>
          </template>
          <template v-else>{{ new Date(start).toLocaleString(locale) }}</template>
        </text>
        <text :x="chartWidth" :y="timeLabelY" text-anchor="end">
          <template v-if="compact">
            <tspan :x="chartWidth">{{ new Date(end).toLocaleDateString(locale, { month: 'numeric', day: 'numeric' }) }}</tspan>
            <tspan :x="chartWidth" dy="16">{{ new Date(end).toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit' }) }}</tspan>
          </template>
          <template v-else>{{ new Date(end).toLocaleString(locale) }}</template>
        </text>
        <text v-if="!points.length" :x="chartWidth / 2" :y="plotTop + plotSpan / 2 + 5" text-anchor="middle">{{ tr('common.metricChart.ciTimeDuanZanWuCaiYangShuJu') }}</text>
      </svg>
      <div
        v-if="hovering"
        ref="tooltip"
        class="chart-tooltip"
        role="tooltip"
        :style="tooltipPosition"
      >
        <div class="tooltip-time">{{ tooltipTime }}</div>
        <div v-for="line in tooltipRows" :key="line.key" class="tooltip-row">
          <span class="tooltip-marker" :class="{ 'tooltip-marker-wide': matchTooltipMarkers }" aria-hidden="true">
            <svg v-if="matchTooltipMarkers && line.dashed" viewBox="0 0 16 8">
              <path d="M0,4 H16" :stroke="line.color" stroke-width="2" :stroke-dasharray="dashPattern" />
            </svg>
            <i v-else :style="{ background: line.color }" />
          </span>
          <span>{{ line.name }}</span>
          <strong>{{ line.value }}</strong>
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
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  align-items: baseline;
  column-gap: 4px;
  max-width: 100%;
}

/* Switching between B/s and larger units must not wrap the header. */
.rate-label > span {
  display: inline-block;
  min-width: 5ch;
}

.chart-legend-item > :is(i, svg) {
  align-self: center;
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

.chart-overlay-axis text {
  paint-order: stroke;
  stroke: var(--oc-surface);
  stroke-width: 2.5px;
  stroke-linejoin: round;
}

.monitor-history .chart-overlay-axis text {
  stroke-width: 3.5px;
}

.monitor-history .chart-plot > svg > path[stroke-dasharray] {
  stroke-width: 1.5px;
  stroke-opacity: 0.72;
}

.chart-legend-pairs {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.chart-legend-pairs .chart-legend-item {
  grid-template-columns: 16px minmax(0, 1fr);
}

.chart-legend-pairs i {
  justify-self: center;
}

.chart-plot {
  position: relative;
}

.metric-chart-dual-axis .chart-plot > svg {
  /* Keep endpoint hover markers visible across the shared header and plot edges. */
  overflow: visible;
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

.tooltip-marker {
  display: grid;
  place-items: center;
  flex-shrink: 0;
}

.tooltip-marker-wide {
  width: 16px;
}

.tooltip-marker i {
  width: 7px;
  height: 7px;
  border-radius: 50%;
}

.tooltip-marker svg {
  width: 16px;
  height: 8px;
}

.tooltip-row strong {
  margin-left: auto;
  padding-left: 16px;
  font-weight: 500;
  white-space: nowrap;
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

@media (max-width: 360px) {
  .chart-legend-items.chart-legend-pairs {
    column-gap: 4px;
    font-size: 12px;
  }
}
</style>
