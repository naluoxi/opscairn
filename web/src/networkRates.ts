import type { ChartPoint } from './apis/monitoring'

const scales = ['B/s', 'KiB/s', 'MiB/s', 'GiB/s', 'TiB/s', 'PiB/s']
  .map((unit, index) => ({ unit, divisor: 1024 ** index }))

export type NetworkRateScale = (typeof scales)[number]

export function isNetworkRate(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
}

function scaleFor(peak: number): NetworkRateScale {
  let index = 0
  while (index + 1 < scales.length && peak >= scales[index + 1].divisor) index++
  return scales[index]
}

export function formatNetworkRate(value: unknown, scale?: NetworkRateScale): string {
  if (!isNetworkRate(value)) return '—'
  const { unit, divisor } = scale ?? scaleFor(value)
  const rounded = (value / divisor).toFixed(2)
  return `${value > 0 && rounded === '0.00' ? '<0.01' : rounded} ${unit}`
}

export function formatNetworkRates(network?: { send_rate?: unknown; recv_rate?: unknown }, scale?: NetworkRateScale) {
  const send = network?.send_rate
  const receive = network?.recv_rate
  const shared = scale ?? scaleFor(Math.max(isNetworkRate(send) ? send : 0, isNetworkRate(receive) ? receive : 0))
  return { send: formatNetworkRate(send, shared), receive: formatNetworkRate(receive, shared) }
}

export function networkRateChart<T extends ChartPoint>(points: T[], start: number, end: number) {
  const visible = points.filter(point => {
    const at = Date.parse(point.at)
    return at >= start && at <= end
  })
  let peak: number | undefined
  for (const { values } of visible) {
    for (const rate of [values.net_uplink_send, values.net_uplink_recv]) {
      if (isNetworkRate(rate)) peak = Math.max(peak ?? 0, rate)
    }
  }
  return { points: peak === undefined ? [] : visible, scale: scaleFor(peak ?? 0) }
}

export const cumulativeSend = 'net_cumulative_sent'
export const cumulativeReceive = 'net_cumulative_received'

export function networkTrafficChart<T extends ChartPoint>(points: T[], start: number, end: number, historyStart = start) {
  const rates = networkRateChart(points, start, end)
  let sent = 0n
  let received = 0n
  let hasBytes = false
  let previousComplete = false
  let previousAt: number | undefined
  const plotted = points.flatMap(point => {
    const at = Date.parse(point.at)
    if (at > end) return []
    const bytes = point.network_bytes
    const intervalStart = bytes?.interval_start ? Date.parse(bytes.interval_start) : undefined
    // A display bucket can start before the window even though every included
    // observation is within it. When the live window has moved, keep the bucket
    // only if its earliest measured interval still fits.
    const atBoundary = at < start && at + point.resolution * 1000 > start &&
      (historyStart === start || (intervalStart !== undefined && intervalStart >= start))
    if (at < start && !atBoundary) return []
    if (!bytes || (intervalStart !== undefined && intervalStart < start)) {
      previousComplete = false
      return atBoundary ? [] : [point]
    }
    hasBytes = true
    sent += BigInt(bytes.sent)
    received += BigInt(bytes.received)
    const gap = point.break_before || !previousComplete || !bytes.complete ||
      previousAt === undefined || at - previousAt > point.resolution * 1000
    previousComplete = bytes.complete
    previousAt = at
    return [{
      ...point,
      at: atBoundary ? new Date(start).toISOString() : point.at,
      values: {
        ...(atBoundary ? {} : point.values),
        [cumulativeSend]: Number(sent),
        [cumulativeReceive]: Number(received),
      },
      series_break_before: { [cumulativeSend]: gap, [cumulativeReceive]: gap },
    }]
  })
  const scale = scaleFor(Math.max(Number(sent), Number(received)))
  const byteScale = hasBytes ? { unit: scale.unit.slice(0, -2), divisor: scale.divisor } : undefined
  return { points: hasBytes ? plotted : rates.points, scale: rates.scale, byteScale }
}

export function dashboardNetworkTrafficChart(points: ChartPoint[], start: number, end: number) {
  const chart = networkTrafficChart(points, start, end)
  let previous: ChartPoint | undefined
  let hasRates = false
  let hasCumulative = false
  const plotted = chart.points.map(point => {
    // Dashboard buckets are timestamped at their end. A skipped bucket is a gap.
    const gap = point.break_before || !previous || Date.parse(point.at) - Date.parse(previous.at) !== point.resolution * 1000
    const sendRate = isNetworkRate(point.values.net_uplink_send)
    const receiveRate = isNetworkRate(point.values.net_uplink_recv)
    const sendBreak = gap || !isNetworkRate(previous?.values.net_uplink_send) || !sendRate
    const receiveBreak = gap || !isNetworkRate(previous?.values.net_uplink_recv) || !receiveRate
    previous = point

    // Keep a rate gap visibly empty. Its recorded bytes are already in later totals.
    const values = { ...point.values }
    if (!sendRate) delete values[cumulativeSend]
    if (!receiveRate) delete values[cumulativeReceive]
    hasRates ||= sendRate || receiveRate
    hasCumulative ||= values[cumulativeSend] !== undefined || values[cumulativeReceive] !== undefined
    return {
      ...point,
      values,
      // Only a rate gap breaks the cumulative path. Missing byte values stay absent.
      series_break_before: {
        net_uplink_send: sendBreak,
        net_uplink_recv: receiveBreak,
        [cumulativeSend]: sendBreak,
        [cumulativeReceive]: receiveBreak,
      },
    }
  })
  return {
    points: hasRates ? plotted : [],
    scale: chart.scale,
    byteScale: hasCumulative ? chart.byteScale : undefined,
  }
}
