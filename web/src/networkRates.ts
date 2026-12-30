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

const directions = [
  ['net_uplink_send', cumulativeSend],
  ['net_uplink_recv', cumulativeReceive],
] as const

export function networkPeakScale(points: ChartPoint[]) {
  let peak: number | undefined
  for (const point of points) {
    for (const [key] of directions) {
      const value = point.maximum?.[key]
      if (isNetworkRate(value) && isNetworkRate(point.values[key])) peak = Math.max(peak ?? 0, value)
    }
  }
  return peak === undefined ? undefined : scaleFor(peak)
}

export function networkTrafficChart<T extends ChartPoint>(points: T[], start: number, end: number, historyStart = start) {
  let sent = 0n
  let received = 0n
  let previous: T | undefined
  let hasBytes = false
  const plotted: T[] = []
  for (const point of points) {
    const at = Date.parse(point.at)
    const close = point.bucket_end ? Date.parse(point.bucket_end) : Math.min(end, at + point.resolution * 1000)
    if (at > end || close > end || close <= start) continue
    const bytes = point.network_bytes
    const intervalStart = bytes?.interval_start ? Date.parse(bytes.interval_start) : undefined
    // A moving public window can expire part of a stored bucket. Never
    // prorate an indivisible increment or count it before its closing edge.
    const expired = historyStart < start && (point.bucket_start ? Date.parse(point.bucket_start) : at) < start
    const measured = bytes && (intervalStart === undefined ? !expired : intervalStart >= start)
    if (expired && !measured) continue
    if (measured) {
      sent += BigInt(bytes.sent)
      received += BigInt(bytes.received)
      hasBytes = true
    }

    const values: Record<string, number> = expired ? {} : { ...point.values }
    const gap = !previous || (point.break_before ?? (at - Date.parse(previous.at) > point.resolution * 1000))
    const breaks: Record<string, boolean> = {}
    for (const [key, cumulative] of directions) {
      const rate = isNetworkRate(point.values[key])
      // Missing byte observations do not interrupt a continuous rate.
      // Recovery bytes still contribute to all subsequent totals.
      breaks[key] = breaks[cumulative] = gap || !rate || !isNetworkRate(previous?.values[key])
      if (measured && rate) values[cumulative] = Number(cumulative === cumulativeSend ? sent : received)
    }
    plotted.push({
      ...point,
      bucket_start: expired ? new Date(start).toISOString() : point.bucket_start ?? new Date(Math.max(at, start)).toISOString(),
      bucket_end: point.bucket_end ?? new Date(close).toISOString(),
      values,
      series_break_before: breaks,
    })
    previous = point
  }
  const rates = networkRateChart(plotted, -Infinity, end)
  const scale = scaleFor(Math.max(Number(sent), Number(received)))
  const byteScale = hasBytes ? { unit: scale.unit.slice(0, -2), divisor: scale.divisor } : undefined
  return { points: hasBytes ? plotted : rates.points, scale: rates.scale, byteScale }
}

export function dashboardNetworkTrafficChart(points: ChartPoint[], start: number, end: number) {
  // Unlike history's date_bin key, a dashboard timestamp already closes the bucket.
  return networkTrafficChart(points.map(point => ({
    ...point,
    bucket_start: new Date(Date.parse(point.at) - point.resolution * 1000).toISOString(),
    bucket_end: point.at,
  })), start, end)
}
