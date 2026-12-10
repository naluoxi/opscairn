import type { DashboardStorage, DashboardTraffic } from '@/apis/dashboard'
import { hosts } from './hosts'
import { json, type DemoRequest } from './http'

const quarterHour = 15 * 60 * 1000
const dailyBuckets = 96
// Fixed per-asset workloads for the demonstration's 24-hour window (bytes/s).
const profiles: Record<string, { receive: number; send: number }> = {
  '1': { receive: 435000, send: 133000 },
  '2': { receive: 305000, send: 121000 },
  '3': { receive: 580000, send: 203000 },
  '4': { receive: 212000, send: 85000 },
  '5': { receive: 147000, send: 73000 },
}
const storage = {
  database: { used_bytes: String(162 * 1024 ** 2) },
  personal_space: { state: 'ready', used_bytes: String(268 * 1024 ** 2), capacity_bytes: String(1024 ** 3) },
} satisfies DashboardStorage

function dashboardTraffic(): DashboardTraffic {
  const end = Math.floor(Date.now() / quarterHour) * quarterHour
  const start = end - dailyBuckets * quarterHour
  const points: DashboardTraffic['points'] = []
  const assets = hosts().filter(host => profiles[host.host_id])
  const totals = new Map(assets.map(host => [host.host_id, { sent: 0, received: 0 }]))
  for (let at = start; at < end; at += quarterHour) {
    const tick = at / quarterHour
    const hour = (tick % dailyBuckets) / 4
    // An unused collector interval stays absent in the combined trend.
    if (hour >= 3.75 && hour < 4.25) continue
    const daily = 0.8 + 0.38 * Math.cos((hour - 16) * Math.PI / 12)
    const daytimePeak = Math.exp(-((hour - 14.25) ** 2) / 0.24)
    const backup = Math.exp(-((hour - 21.5) ** 2) / 0.4)
    let send = 0
    let receive = 0
    for (const host of assets) {
      if (!host.online && Date.parse(host.last_seen_at ?? '') < at + quarterHour) continue
      const profile = profiles[host.host_id]
      const wave = Math.sin(tick * 1.81 + Number(host.host_id))
      const received = Math.round(profile.receive * (daily + 0.15 * wave + 1.6 * daytimePeak + 0.3 * backup))
      const sent = Math.round(profile.send * (daily - 0.12 * wave + 0.25 * daytimePeak + 1.3 * backup))
      const total = totals.get(host.host_id)!
      total.sent += sent * 900
      total.received += received * 900
      send += sent
      receive += received
    }
    if (at === start) points.push({
      at: new Date(start).toISOString(), resolution: 900, values: {},
      network_bytes: { sent: '0', received: '0', interval_start: new Date(start).toISOString(), complete: true },
    })
    points.push({
      at: new Date(at + quarterHour).toISOString(), resolution: 900,
      values: { net_uplink_recv: receive, net_uplink_send: send },
      network_bytes: {
        sent: String(send * 900), received: String(receive * 900),
        interval_start: new Date(at).toISOString(), complete: true,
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
