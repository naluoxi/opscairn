import type { AssetGroup } from '@/apis/assets'
import type { AlertEvent } from '@/apis/alerts'
import type { DockerAction, DockerContainer } from '@/apis/docker'
import type { HistoryPoint, NetworkStats } from '@/apis/monitoring'
import type { Host, HostMetric } from '@/apis/types'
import { copy, json, missing, problem, unavailable, unchanged, type DemoRequest } from './http'
import { bookshopCampaign, reportCutoff } from './database'
import { demoNetworkCounters, demoNetworkInterval, demoNetworkRates, demoStartedAt, lastStagingSample } from './traffic'
import { demoRevision } from './version'

export const dockerHostID = '3'
// Use full Docker IDs for exact lookups. The product lists their 12-character prefixes.
export const salesWorkerID = 'a4c2e689d0f1ecadeb983502671cadd65bec42eb1eb7db34eac42316b90a847c'
export const reportCacheID = 'cfbc2148fa087d4a428af03622d0f3b7226aa8793ba3d358081da0fb4276d64e'
export const reportCacheEndpoint = 'report-cache:6379'
export const previousCacheEndpoint = 'report-cache-old:6379'
const platform = {
  debian: { name: 'Debian', version: '12', kernel: '6.1.0-amd64' },
  ubuntu: { name: 'Ubuntu', version: '24.04', kernel: '6.8.0-generic' },
  truenas: { name: 'TrueNAS SCALE', version: '25.10', kernel: '6.12.0' },
} as const
const started = demoStartedAt
const stamp = (at = Date.now()) => new Date(at).toISOString()
const hour = 3600000
const retentionHours = 720
const storageHostID = '4'
const pendingHostID = '6'

const assets = [
  { id: '1', name: 'bookshop-web', icon: 'debian', group: '11', cpu: 22, memory: 36, disk: 48, online: true, terminal: true },
  { id: '2', name: 'bookshop-db', icon: 'ubuntu', group: '12', cpu: 31, memory: 61, disk: 55, online: true, terminal: true },
  { id: dockerHostID, name: 'bookshop-reports', icon: 'ubuntu', group: '11', cpu: 43, memory: 75, disk: 83, online: true, terminal: true },
  { id: storageHostID, name: 'bookshop-storage', icon: 'truenas', group: '12', cpu: 12, memory: 45, disk: 62, online: true, terminal: false },
  { id: '5', name: 'bookshop-staging', icon: 'ubuntu', group: '20', cpu: 15, memory: 20, disk: 31, online: false, terminal: true },
  { id: pendingHostID, name: 'bookshop-index', icon: 'debian', group: '11', cpu: 0, memory: 0, disk: 0, online: true, terminal: false },
] as const

type Asset = typeof assets[number]

export function canUseAgentTerminal(hostID: string) {
  return assets.some(asset => asset.id === hostID && asset.online && asset.terminal)
}

export const groups = (): AssetGroup[] => [
  { id: '10', name: copy('Production', '生产环境'), parent_id: null },
  { id: '11', name: copy('App & reporting', '应用与报表'), parent_id: '10' },
  { id: '12', name: copy('Data & storage', '数据与存储'), parent_id: '10' },
  { id: '20', name: copy('Staging', '预发布'), parent_id: null },
]

export const dockerContainers: DockerContainer[] = [
  { id: salesWorkerID, name: 'sales-report-worker', image: 'bookshop/report-worker:1.4.2', state: 'running', health: 'unhealthy' },
  { id: 'b3c420781af959c06b3c72bd6d735152c79410a56913852bb614fce635e66705', name: 'report-api', image: 'bookshop/report-api:1.4.2', state: 'running', health: 'healthy' },
  { id: reportCacheID, name: 'report-cache', image: 'redis:7.4-alpine', state: 'running', health: 'healthy' },
  { id: 'dc371b8d520e81f943ab0e27d54489d436674b8789fa4f96af79b1a95acd008e', name: 'report-preview', image: 'bookshop/report-api:1.3.0', state: 'exited', health: 'not_configured' },
]

const dockerLogs = new Map(dockerContainers.map(container => [container.id, [] as string[]]))
dockerLogs.get(salesWorkerID)!.push(
  'INFO Loaded the November sales campaign.',
  `WARN Report cutoff ${reportCutoff} is earlier than campaign end ${bookshopCampaign.end}.`,
  `ERROR Health check timed out while updating the report cache. CACHE_UPSTREAM_TIMEOUT endpoint=${previousCacheEndpoint}`,
)
dockerLogs.get(dockerContainers[1].id)!.push('INFO Report API listening on port 8080.', 'INFO GET /reports/november 200')
dockerLogs.get(reportCacheID)!.push(
  `INFO Listening at ${reportCacheEndpoint}.`,
  'INFO PING from report-api returned PONG.',
)
dockerLogs.get(dockerContainers[3].id)!.push('INFO Preview stopped.')

const dockerRevisions = new Map<string, number>()
const workerHistory = [{ at: -Infinity, state: 'running', health: 'unhealthy' }]

export function containerRevision(id: string) {
  return dockerRevisions.get(id) ?? 0
}

export function recentContainerLogs(id: string, tail = 6) {
  return (dockerLogs.get(id) ?? []).slice(-tail)
}

export function setContainerState(container: DockerContainer, action: DockerAction) {
  container.state = action === 'stop' ? 'exited' : 'running'
  container.health = action === 'stop' ? 'not_configured' : 'healthy'
  const logs = dockerLogs.get(container.id)!
  logs.push(`${stamp()} INFO ${action} completed in the demo.`)
  dockerRevisions.set(container.id, containerRevision(container.id) + 1)
  if (container.id === salesWorkerID) {
    if (container.state === 'running') {
      const cache = dockerContainers.find(item => item.id === reportCacheID)!
      if (cache.state === 'running' && cache.health === 'healthy') {
        logs.push(`${stamp()} INFO CACHE_CONNECTED endpoint=${reportCacheEndpoint}; health check passed.`)
      } else {
        container.health = 'unhealthy'
        logs.push(`${stamp()} ERROR CACHE_UNAVAILABLE endpoint=${reportCacheEndpoint}; health check failed.`)
      }
    }
    workerHistory.unshift({ at: Date.now(), state: container.state, health: container.health })
  }
  if (container.id === reportCacheID) {
    const worker = dockerContainers.find(item => item.id === salesWorkerID)!
    if (action !== 'stop') {
      logs.push(`${stamp()} INFO Listening at ${reportCacheEndpoint}.`)
    } else if (worker.state === 'running') {
      worker.health = 'unhealthy'
      dockerRevisions.set(worker.id, containerRevision(worker.id) + 1)
      dockerLogs.get(worker.id)!.push(`${stamp()} ERROR CACHE_UNAVAILABLE endpoint=${reportCacheEndpoint}; cache container stopped.`)
      workerHistory.unshift({ at: Date.now(), state: worker.state, health: worker.health })
    }
  }
}

// Interpolate repeatable values so overlapping history queries agree.
function variation(seconds: number, period: number, seed: number) {
  const position = seconds / period
  const index = Math.floor(position)
  const value = (i: number) => {
    const n = Math.sin(i * 12.9898 + seed * 78.233) * 43758.5453
    return 2 * (n - Math.floor(n)) - 1
  }
  const fraction = position - index
  return value(index) * (1 - fraction) + value(index + 1) * fraction
}

function sample(asset: Asset, at: number) {
  const seconds = (at - started) / 1000
  const seed = Number(asset.id) * 10
  const reports = asset.id === dockerHostID
  // Report generation and image extraction add short bursts to the background work.
  function demand(t: number) {
    const worker = reports ? workerHistory.find(state => state.at <= started + t * 1000) : undefined
    const workerLoad = worker?.state === 'exited' ? -10 : worker?.health === 'healthy' ? -4 : 0
    const minutesAgo = -t / 60
    const burst = (start: number, duration: number) => Math.max(0, Math.min(1,
      (start - minutesAgo) * 2, (minutesAgo - start + duration) / 2))
    const jobs = reports ? 21 * burst(275, 17) + 27 * burst(53, 17) + 42 * burst(16, 6) : 0
    return asset.cpu + workerLoad + jobs + 10 * variation(t, 850, seed) + 9 * variation(t, 115, seed + 1)
  }

  const current = demand(seconds)
  const cpu = Math.max(4, Math.min(97, current + 8 * variation(seconds, 9, seed + 2)))
  // Approximate runnable work on four cores. Longer windows lag behind bursts.
  const load1 = Math.max(0, current) / 25
  let load5 = 0
  let total = load1
  for (let i = 1; i < 15; i++) {
    total += Math.max(0, demand(seconds - i * 60)) / 25
    if (i === 4) load5 = total / 5
  }

  const cache = reports && seconds >= -53 * 60 && seconds < -24 * 60 ? 5 : 0
  const remainingImage = reports ? 4 * Math.max(0, Math.min(1, (-seconds / 60 - 10) / 6)) : 0
  return {
    cpu,
    memory: asset.memory + cache + 3 * variation(seconds, 1250, seed + 3) + variation(seconds, 200, seed + 4),
    disk: asset.disk - remainingImage - Math.min(2, Math.max(0, Math.floor(-seconds / 3600)) * 0.1),
    swap: reports ? 9 + variation(seconds, 4600, seed + 5) : 0,
    load1, load5, load15: total / 15,
    tcp_connections: 11 + Number(asset.id) * 6,
    udp_connections: 2 + Number(asset.id),
    processes: 119 + Number(asset.id) * 9,
  }
}

function capacity(total: number, percent: number) {
  const used = Math.round(total * percent / 100)
  return { total: String(total), used: String(used), free: String(total - used), used_percent: percent }
}

function latest(asset: Asset): HostMetric {
  const at = asset.online ? Date.now() : lastStagingSample
  const values = sample(asset, at)
  const system = platform[asset.icon]
  const uptime = 846924
  const networks = {
    ...demoNetworkCounters(asset.id, at, uptime),
    ...demoNetworkRates(asset.id, at),
  }
  const interfaces: NetworkStats[] = [
    { name: 'eth0', addresses: [`192.0.2.${10 + Number(asset.id)}/24`], role: 'NETWORK_ROLE_UPLINK', ...networks },
  ]
  if (asset.id === dockerHostID) {
    interfaces.push({ name: 'docker0', addresses: ['198.51.100.1/24'], role: 'NETWORK_ROLE_INTERNAL', send_rate: 1024, recv_rate: 1536 })
  }
  return {
    sampled_at: stamp(at),
    cpu_usage: values.cpu,
    memory_usage: values.memory,
    disk_usage: values.disk,
    uptime_seconds: String(uptime),
    details: {
      system: {
        hostname: asset.name, os: 'linux', platform: system.name, platform_version: system.version,
        kernel_version: system.kernel, architecture: 'x86_64', virtualization_system: 'KVM',
        virtualization_role: 'guest', cpu_model: 'Virtual CPU', logical_cpus: 4, physical_cpus: 4,
      },
      cpu_core_usage: [values.cpu - 2, values.cpu + 3, values.cpu - 1, values.cpu],
      memory: capacity(16 * 2 ** 30, values.memory),
      swap: capacity(2 * 2 ** 30, values.swap),
      disks: [{ ...capacity(120 * 2 ** 30, values.disk), mountpoint: '/', filesystem: 'ext4' }],
      networks: interfaces,
      network_uplinks: networks,
      load: { load1: values.load1, load5: values.load5, load15: values.load15 },
      tcp_connection_count: values.tcp_connections,
      udp_connection_count: values.udp_connections,
      process_count: values.processes,
    },
  }
}

export function hosts(): Host[] {
  const descriptions = [
    copy('Bookstore web application', '书店网站'),
    copy('PostgreSQL order ledger', 'PostgreSQL 订单明细'),
    copy('Sales reports and Docker services', '销售报表与 Docker 服务'),
    copy('Storage and backup host', '文件存储与备份'),
    copy('Staging host, offline for maintenance', '预发布主机，维护离线'),
    copy('Indexing host awaiting its first sample', '索引主机，等待首次采样'),
  ]
  return assets.map((asset, index) => {
    const docker = asset.id === dockerHostID
    const metric = asset.id === pendingHostID ? null : latest(asset)
    return {
      host_id: asset.id, name: asset.name, address: `192.0.2.${11 + index}`,
      description: descriptions[index], group_id: asset.group, icon_key: asset.icon,
      created_at: '2026-11-08T00:00:00Z', agent_id: `demo-agent-${asset.id}`,
      agent_version: demoRevision, agent_os: 'linux', last_seen_at: metric?.sampled_at ?? stamp(),
      online: asset.online, latest_metric: metric, can_agent_terminal: asset.terminal,
      can_ssh_terminal: false, can_manage_ssh: false, ssh_count: 0,
      allow_personal_space_mount: false, smart_enabled: false, can_rdp: false, can_vnc: false,
      docker_supported: docker, can_docker_view: docker, can_docker_logs: docker, can_docker_control: docker,
    }
  })
}

export function hostMetricHistory(hostID: string, start: number, end: number) {
  const asset = assets.find(item => item.id === hostID)
  if (!asset || hostID === pendingHostID) return []
  const duration = end - start
  const minimumResolution = duration > 7 * 24 * hour ? 300 : start < Date.now() - 24 * hour ? 60 : 3
  const resolution = Math.max(minimumResolution, Math.ceil(duration / 600000))
  const width = resolution * 1000
  const sampleInterval = Math.max(3000, Math.min(300000, Math.floor(width / 3000) * 1000))
  const latest = asset.online ? Date.now() : lastStagingSample
  const points: HistoryPoint[] = []
  for (let bucket = Math.floor(start / width) * width; bucket < end && bucket <= latest; bucket += width) {
    const first = Math.ceil(Math.max(bucket, start) / sampleInterval) * sampleInterval
    const until = Math.min(bucket + width, end, latest + 1)
    if (first >= until) continue
    const point: HistoryPoint = { at: stamp(bucket), resolution, values: {}, minimum: {}, maximum: {}, samples: {} }
    for (let at = first; at < until; at += sampleInterval) {
      for (const [key, value] of Object.entries(sample(asset, at))) {
        point.values[key] = (point.values[key] ?? 0) + value
        point.samples[key] = (point.samples[key] ?? 0) + 1
        point.minimum[key] = Math.min(point.minimum[key] ?? value, value)
        point.maximum[key] = Math.max(point.maximum[key] ?? value, value)
      }
    }
    for (const key of Object.keys(point.values)) point.values[key] /= point.samples[key]
    const at = Math.max(start, bucket)
    const from = points.length ? Math.max(start, bucket - width) : at
    const traffic = demoNetworkInterval(hostID, from, at)
    const rates = traffic ? {
      send_rate: 1000 * traffic.sent / traffic.duration,
      recv_rate: 1000 * traffic.received / traffic.duration,
    } : from === at ? demoNetworkRates(hostID, at) : undefined
    if (rates) {
      // Each uplink observation is an average over the same interval as its byte count.
      for (const [key, value] of Object.entries({ net_uplink_send: rates.send_rate, net_uplink_recv: rates.recv_rate })) {
        point.values[key] = point.minimum[key] = point.maximum[key] = value
        point.samples[key] = 1
      }
      point.network_bytes = {
        sent: String(traffic?.sent ?? 0), received: String(traffic?.received ?? 0),
        complete: traffic?.complete ?? true, interval_start: stamp(traffic?.start ?? at),
      }
    }
    points.push(point)
  }
  return points
}

function alerts(): AlertEvent[] {
  return [{
    id: '901', incident_id: '901', host_id: '5', host_name: 'bookshop-staging',
    kind: 'agent_data_timeout', phase: 'firing', incident_state: 'active',
    reason: 'data_timeout', value: null, threshold: 90, recovery_threshold: 30,
    hold_seconds: 90, sampled_at: stamp(started - 2 * 3600000),
    occurred_at: stamp(started - 2 * 3600000 + 90000), rule_version: '1',
  }, {
    id: '902', incident_id: '902', host_id: dockerHostID, host_name: 'bookshop-reports',
    kind: 'root_disk', phase: 'firing', incident_state: 'active',
    reason: 'threshold_exceeded', value: 83, threshold: 80, recovery_threshold: 77,
    hold_seconds: 60, sampled_at: stamp(started - 600000), occurred_at: stamp(started - 540000),
    rule_version: '1',
  }]
}

let hostOrder: string[] = assets.map(asset => asset.id)

export function hostRequest({ url, method, body, signal }: DemoRequest, accountID: string): Response | undefined {
  if (method === 'PUT' && url.pathname === '/api/account/preferences/asset-order/hosts') {
    const { before, after } = body
    if (body.account_id !== accountID) {
      return problem(copy('Access denied.', '无权访问个人偏好。'), 403, 'access_denied')
    }
    if (Object.keys(body).some(key => !['account_id', 'before', 'after'].includes(key)) ||
      !Array.isArray(before) || !Array.isArray(after) || before.length !== after.length ||
      new Set(before).size !== before.length || before.some(id => typeof id !== 'string' || !/^[1-9]\d*$/.test(id) || !after.includes(id))) {
      return problem(copy('Invalid asset order.', '资产顺序无效。'), 400, 'invalid_preferences')
    }
    if (before.length !== hostOrder.length || hostOrder.some((id, i) => id !== before[i])) {
      return problem(copy('The asset list has changed.', '资产列表已变化。'), 409, 'preferences_changed')
    }
    hostOrder = after
    return unchanged()
  }
  if (method === 'GET') {
    if (url.pathname === '/api/hosts') {
      const list = hosts()
      return json(list.sort((a, b) => hostOrder.indexOf(a.host_id) - hostOrder.indexOf(b.host_id)))
    }
    if (url.pathname === '/api/asset-groups') return json(groups())
    if (url.pathname === '/api/alerts/active-hosts') {
      return json([...new Set(alerts().filter(item => item.incident_state === 'active').map(item => item.host_id))])
    }
    if (url.pathname === '/api/alerts/events') {
      const host = url.searchParams.get('host_id')
      const state = url.searchParams.get('state')
      const kind = url.searchParams.get('kind')
      const items = alerts().filter(item =>
        (!host || item.host_id === host) && (!kind || item.kind === kind) && state !== 'closed',
      )
      return json({ items, next_before_id: null })
    }
    const event = alerts().find(item => url.pathname === '/api/alerts/events/' + item.id)
    if (event) return json(event)
  }
  const path = url.pathname.match(/^\/api\/hosts\/(\d+)\/(metrics|docker|docker\/containers(?:\/[a-f0-9]+(?:\/logs|\/actions\/(?:stop|start|restart))?)?)$/)
  if (!path) return
  const [, hostID, resource] = path
  const asset = assets.find(item => item.id === hostID)
  if (!asset) return missing()
  if (resource === 'metrics' && method === 'GET') {
    const now = Date.now()
    const start = Date.parse(url.searchParams.get('start') || stamp(now - hour))
    const end = Date.parse(url.searchParams.get('end') || stamp(now))
    const oldest = now - retentionHours * hour
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start ||
      end - start > retentionHours * hour || start < oldest - 60000 || end > now + 60000) {
      return problem(copy('Invalid monitoring history range.', '监控历史时间范围无效。'), 400, 'invalid_history_range')
    }
    return json({ points: hostMetricHistory(hostID, Math.max(start, oldest), end), start: stamp(start), end: stamp(end), max_retention_hours: retentionHours })
  }
  if (hostID !== dockerHostID || url.searchParams.get('agent_id') !== `demo-agent-${hostID}`) return unavailable()
  const status = { sampled_at: stamp(), version: '27.5.1' }
  if (method === 'GET' && resource === 'docker') return json(status)
  if (method === 'GET' && resource === 'docker/containers') return json({ ...status, containers: dockerContainers })
  const [, , id, operation, action] = resource.split('/')
  const container = dockerContainers.find(item => item.id === id)
  if (!container) return missing()
  if (method === 'GET' && !operation) return json({ ...status, container })
  if (method === 'GET' && operation === 'logs') {
    const count = Math.max(0, Number(url.searchParams.get('tail')) || 200)
    const logs = recentContainerLogs(id, count)
    if (url.searchParams.get('follow') === 'true') {
      const encoder = new TextEncoder()
      let disposer = () => {}
      return new Response(new ReadableStream<Uint8Array>({
        start(controller) {
          const append = (lines: string[]) => {
            lines.forEach(line => controller.enqueue(encoder.encode(JSON.stringify({ chunk: line + '\n' }) + '\n')))
          }
          append(logs)
          let cursor = dockerLogs.get(id)!.length
          const timer = setInterval(() => {
            const current = dockerLogs.get(id)!
            append(current.slice(cursor))
            cursor = current.length
          }, 500)
          const abort = () => { disposer(); controller.close() }
          disposer = () => {
            clearInterval(timer)
            signal?.removeEventListener('abort', abort)
          }
          signal?.addEventListener('abort', abort, { once: true })
        },
        cancel() { disposer() },
      }), { headers: { 'Content-Type': 'application/x-ndjson' } })
    }
    return new Response(
      [...logs.map(line => ({ chunk: `${line}\n` })), { done: true }].map(line => JSON.stringify(line)).join('\n') + '\n',
      { headers: { 'Content-Type': 'application/x-ndjson' } },
    )
  }
  if (method === 'POST' && operation === 'actions' && body.confirmed === true) {
    setContainerState(container, action as DockerAction)
    return json({ ...status, container })
  }
  return unavailable()
}
