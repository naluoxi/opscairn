import type { DashboardStorage, DashboardTraffic } from '@/apis/dashboard'
import { hosts } from './hosts'
import { json, type DemoRequest } from './http'
import { dashboardBucketWidth, demoNetworkExtrema, demoNetworkInterval } from './traffic'

const hourWidth = 60 * 60 * 1000
const storage = {
  database: { used_bytes: String(162 * 1024 ** 2) },
  personal_space: { state: 'ready', used_bytes: String(268 * 1024 ** 2), capacity_bytes: String(1024 ** 3) },
} satisfies DashboardStorage

function dashboardTraffic(): DashboardTraffic {
  const end = Math.floor(Date.now() / dashboardBucketWidth) * dashboardBucketWidth
  const start = end - 24 * hourWidth
  const points: DashboardTraffic['points'] = []
  const assets = hosts().filter(host => host.latest_metric)
  const totals = new Map(assets.map(host => [host.host_id, { sent: 0, received: 0 }]))
  for (let at = start; at < end; at += dashboardBucketWidth) {
    const until = at + dashboardBucketWidth
    let sendRate = 0
    let receiveRate = 0
    let sent = 0
    let received = 0
    let intervalStart: number | undefined
    let complete = true
    for (const host of assets) {
      const traffic = demoNetworkInterval(host.host_id, at, until)
      if (!traffic) continue
      const total = totals.get(host.host_id)!
      total.sent += traffic.sent
      total.received += traffic.received
      sent += traffic.sent
      received += traffic.received
      sendRate += 1000 * traffic.sent / traffic.duration
      receiveRate += 1000 * traffic.received / traffic.duration
      intervalStart = Math.min(intervalStart ?? traffic.start, traffic.start)
      complete &&= traffic.complete
    }
    if (intervalStart === undefined) continue
    points.push({
      at: new Date(until).toISOString(), resolution: dashboardBucketWidth / 1000,
      values: { net_uplink_recv: receiveRate, net_uplink_send: sendRate },
      maximum: demoNetworkExtrema(assets.map(host => host.host_id), at, until).maximum,
      network_bytes: {
        sent: String(sent), received: String(received),
        interval_start: new Date(intervalStart).toISOString(), complete,
      },
    })
  }
  const ranking = Array.from(totals, ([host_id, { sent, received }]) => ({ host_id, sent, received }))
    .sort((a, b) => b.sent + b.received - a.sent - a.received)
    .map(row => ({ host_id: row.host_id, sent: String(row.sent), received: String(row.received) }))
  return { start: new Date(start).toISOString(), end: new Date(end).toISOString(), points, ranking }
}

export function dashboardRequest({ url, method }: DemoRequest, admin: boolean): Response | undefined {
  if (method !== 'GET') return
  if (url.pathname === '/api/dashboard/traffic') return json(dashboardTraffic())
  if (url.pathname === '/api/dashboard/storage') {
    return json(admin ? storage : { personal_space: storage.personal_space })
  }
}
