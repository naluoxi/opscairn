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
    values,
    break_before:
      disconnected || last === undefined || at - last > Math.max(3, previous?.resolution ?? 3) * 1500,
  }
}

// Keep a detailed live tail. On a long-open tab, retain one observed point
// per older display bucket, carrying any discontinuity across that bucket.
export function trimMonitorHistory(points: ChartPoint[], end: number, hours: number) {
  const span = hours * 3600000
  const retained = points.filter((point) => Date.parse(point.at) >= end - span)
  if (retained.length <= 1200) return retained
  const buckets = new Map<number, ChartPoint>()
  for (const point of retained.slice(0, -200)) {
    const bucket = Math.floor(Date.parse(point.at) / Math.ceil(span / 599))
    const prior = buckets.get(bucket)
    // Break conservatively if thinning would otherwise hide a missing field.
    const gap =
      prior &&
      (prior.break_before || Object.keys(point.values).some((key) => prior.values[key] === undefined))
    buckets.set(bucket, { ...point, break_before: Boolean(point.break_before || gap) })
  }
  return [...buckets.values(), ...retained.slice(-200)]
}
