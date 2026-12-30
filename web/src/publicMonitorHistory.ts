import type { ChartPoint } from './apis/monitoring'
import type { PublicNode } from './apis/publicMonitor'

export function livePoint(
  node: PublicNode,
  previous: ChartPoint | undefined,
  disconnected: boolean,
): ChartPoint | undefined {
  if (!node.online || !node.reported_at) return
  const at = Date.parse(node.reported_at)
  const last = previous ? Date.parse(previous.at) : undefined
  if (last !== undefined && at <= last) return
  const values: Record<string, number> = {}
  for (const key of ['cpu', 'memory', 'disk'] as const) {
    if (node[key] !== undefined) values[key] = node[key]
  }
  if (node.send_rate !== undefined) values.net_uplink_send = node.send_rate
  if (node.recv_rate !== undefined) values.net_uplink_recv = node.recv_rate
  return {
    at: node.reported_at,
    resolution: 3,
    bucket_start: node.reported_at,
    bucket_end: node.reported_at,
    maximum: { ...values },
    values,
    break_before:
      disconnected || last === undefined || at - last > Math.max(3, previous?.resolution ?? 3) * 1500,
  }
}

// Keep a detailed live tail. On a long-open tab, retain one observed point
// per older display bucket, carrying any discontinuity across that bucket.
export function trimMonitorHistory(points: ChartPoint[], end: number, hours: number) {
  const span = hours * 3600000
  const start = end - span
  const retained = points.filter((point) => {
    const at = Date.parse(point.at)
    // The display bucket may overlap the window even when its timestamp does not.
    // The cumulative series checks the actual recorded interval separately.
    const close = point.bucket_end ? Date.parse(point.bucket_end) : at + point.resolution * 1000
    return at >= start || (point.network_bytes && close > start)
  })
  if (retained.length <= 1200) return retained
  const older: ChartPoint[] = []
  const width = Math.ceil(span / 599)
  let bucket: number | undefined
  let prior: ChartPoint | undefined
  for (const point of retained.slice(0, -200)) {
    const next = Math.floor(Date.parse(point.at) / width)
    if (point.network_bytes || next !== bucket) {
      if (prior) older.push(prior)
      prior = undefined
      bucket = next
    }
    // Stored byte observations contribute to the total even when several fall
    // in one display bucket. Thin only the observations without recorded bytes.
    if (point.network_bytes) {
      older.push(point)
      continue
    }
    // Break conservatively if thinning would otherwise hide a missing field.
    const previous = prior
    const gap =
      previous &&
      (previous.break_before || Object.keys(point.values).some((key) => previous.values[key] === undefined))
    prior = { ...point, break_before: Boolean(point.break_before || gap) }
  }
  if (prior) older.push(prior)
  return [...older, ...retained.slice(-200)]
}
