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
