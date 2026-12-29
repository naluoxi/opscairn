import type { AITurn } from '@/apis/ai'
import type { DockerContainer } from '@/apis/docker'
import { formatNetworkRates } from '@/networkRates'
import { bookshopCampaign, bookshopConnection, bookshopMetadata, queryBookshop } from './database'
import {
  canUseAgentTerminal, containerRevision, dockerContainers, dockerHostID, hostMetricHistory, hosts,
  previousCacheEndpoint, recentContainerLogs, reportCacheEndpoint, reportCacheID, salesWorkerID,
} from './hosts'
import { copy } from './http'

type ReadTool =
  | 'asset_list' | 'asset_get_metrics' | 'asset_get_metric_history' | 'asset_read_file' | 'asset_docker_read'
  | 'database_list' | 'database_get_schema' | 'database_query_sql'

type Asset = { id: string; name: string; agent_online: boolean }
type AgentSession = {
  id: string
  name: string
  resource: { kind: 'host'; id: string }
  transport: 'agent'
  cwd: string
  state: 'active'
  revision: string
}
export type RestartProposal = {
  session: AgentSession
  container: Pick<DockerContainer, 'id' | 'name'>
  revision: number
  cacheRevision: number
  command: string
  description: string
  reason: string
}

export type ScenarioActions = {
  say: (text: string) => Promise<void>
  read: <T>(name: ReadTool, args: Record<string, unknown>, result: () => T) => Promise<T>
  newID: () => string
  report: () => Promise<void>
  restart: (proposal: RestartProposal) => Promise<'completed' | 'denied' | 'expired' | 'changed' | 'access_unavailable'>
}

const workerLogPath = '/srv/trailhead/logs/sales-report-worker.log'
const cacheLogPath = '/srv/trailhead/logs/report-cache.log'
const processPath = '/srv/trailhead/metrics/top-processes.txt'
const now = () => new Date().toISOString()
const round = (value: number) => Number(value.toFixed(1))

function inventory(actions: ScenarioActions) {
  return actions.read('asset_list', {}, () => ({
    items: hosts().map(host => ({
      id: host.host_id, name: host.name, agent_online: host.online, name_truncated: false,
      smart: { collection_enabled: host.smart_enabled, source: 'cached_only' },
      ...(host.can_docker_view ? {
        docker: { code: 'not_queried', known_count: null, running_count: null, sampled_at: null, stale: true },
      } : {}),
    })),
    next_offset: null,
  }))
}

function assetMetrics(actions: ScenarioActions, asset: Asset) {
  return actions.read('asset_get_metrics', { host_id: asset.id }, () => {
    const host = hosts().find(item => item.host_id === asset.id)!
    const metric = host.latest_metric
    if (!metric) return { host_id: host.host_id, name: host.name, agent_online: host.online, metrics: null }
    const details = metric.details
    return {
      host_id: host.host_id, name: host.name, agent_online: host.online,
      metrics: {
        cpu_percent: round(metric.cpu_usage), memory_percent: round(metric.memory_usage), disk_percent: round(metric.disk_usage),
        network_send_bps: details?.network_uplinks?.send_rate,
        network_receive_bps: details?.network_uplinks?.recv_rate,
        load: details?.load, sampled_at: metric.sampled_at, uptime_seconds: metric.uptime_seconds,
        tcp_connection_count: details?.tcp_connection_count,
        udp_connection_count: details?.udp_connection_count,
        process_count: details?.process_count,
      },
    }
  })
}

function historicalMetrics(actions: ScenarioActions, asset: Asset, minutes: number) {
  return actions.read('asset_get_metric_history', { host_id: asset.id, minutes }, () => {
    const end = Date.now()
    const start = end - minutes * 60000
    const points = hostMetricHistory(asset.id, start, end)
    const values: Record<string, { mean: number; minimum: number; maximum: number; samples: number }> = {}
    for (const key of Object.keys(points[0]?.values ?? {})) {
      const samples = points.filter(point => point.samples[key] > 0)
      const count = samples.reduce((sum, point) => sum + point.samples[key], 0)
      if (!count) continue
      values[key] = {
        mean: round(samples.reduce((sum, point) => sum + point.values[key] * point.samples[key], 0) / count),
        minimum: round(Math.min(...samples.map(point => point.minimum[key]))),
        maximum: round(Math.max(...samples.map(point => point.maximum[key]))),
        samples: count,
      }
    }
    return {
      host_id: asset.id, start: new Date(start).toISOString(), end: new Date(end).toISOString(),
      buckets: points.length, values,
      note: copy('Averages use available samples. Network rates are in B/s.', '只统计实际样本。网络速率单位为 B/s。'),
    }
  })
}

// These bounded, sanitized files are the demo host's reports and log mirrors.
function agentFiles(actions: ScenarioActions, asset: Asset) {
  const session: AgentSession = {
    id: actions.newID(), name: asset.name, resource: { kind: 'host', id: asset.id },
    transport: 'agent', cwd: '/srv/trailhead', state: 'active', revision: '1',
  }
  let first = true
  return {
    session,
    async read(path: string, description: string, content: () => string) {
      const target = first ? { host_id: asset.id, cwd: session.cwd } : { session_id: session.id }
      const result = await actions.read('asset_read_file', {
        ...target, path, description,
        reason: copy('Read the local evidence for this diagnosis.', '读取本次排查相关的主机记录。'),
      }, () => {
        if (!canUseAgentTerminal(asset.id)) throw new Error('Agent terminal access is unavailable')
        const executionID = actions.newID()
        return {
          path, content: content(), exists: true, execution_id: executionID, snapshot_id: executionID,
          outcome_known: true, status: 'completed', ...(first ? { session } : {}),
        }
      })
      first = false
      return result
    },
  }
}

function dockerRead(actions: ScenarioActions, asset: Asset, containerID?: string) {
  return actions.read('asset_docker_read', {
    host_id: asset.id, ...(containerID ? { container_id: containerID } : {}),
  }, () => {
    const containers = dockerContainers.filter(item => containerID === undefined || item.id === containerID)
      .map(({ id, name, state, health }) => ({ id, name, state, health }))
    const code = containers.length ? 'ok' : 'not_found'
    return {
      host_id: asset.id, code, sampled_at: now(), expires_at: new Date(Date.now() + 20000).toISOString(),
      stale: false, containers, known_count: code === 'ok' ? containers.length : null,
      count_truncated: false, truncated: false, next_offset: null,
    }
  })
}

function targetInTurn(turn: AITurn) {
  const reference = turn.references?.[0]
  return reference?.kind === 'target' ? reference.target : reference?.source
}

async function checkResources(turn: AITurn, actions: ScenarioActions) {
  await actions.say(copy('I’ll list the hosts available to this session and pick the target for the resource check.', '我先列出当前可访问的主机，再确定要检查的目标。'))
  const { items } = await inventory(actions)
  const workspace = targetInTurn(turn)
  const requested = turn.input.match(/\bbookshop-[\w-]+/i)?.[0]?.toLowerCase()
  const explicit = items.find(item => item.name === requested)
  if (requested && !explicit) {
    await actions.say(copy(`I couldn’t find \`${requested}\` in the accessible host list.`, `可访问的主机列表里没有 \`${requested}\`。`))
    return
  }
  const attached = workspace?.kind === 'host' ? items.find(item => item.id === workspace.id) : undefined
  const host = explicit ?? attached ?? items.find(item => item.id === dockerHostID && item.agent_online) ?? items[0]
  if (!host) return
  await actions.say(explicit
    ? copy(`I’ll check \`${host.name}\`, the host you named.`, `先检查你指定的主机 \`${host.name}\`。`)
    : attached
      ? copy(`I’ll use the workspace target, \`${host.name}\`, for this check.`, `这次检查以当前工作区的 \`${host.name}\` 为目标。`)
      : copy(`I’ll check \`${host.name}\`, which runs the bookshop’s report jobs.`, `我会检查运行书店报表任务的 \`${host.name}\`。`))
  const { metrics, agent_online } = await assetMetrics(actions, host)
  if (!metrics) {
    await actions.say(copy('This host has not reported a monitoring sample yet.', '这台主机还没有上报监控采样。'))
    return
  }
  const minutes = agent_online ? 60 : 180
  await actions.say(agent_online
    ? copy('The latest sample is in. I’ll compare it with the last hour to see whether load is sustained or brief.', '已取得最新采样。我会与过去一小时对比，看看负载是持续偏高还是短时波动。')
    : copy('The Agent is offline. I’ll widen the history window to include its last available sample.', 'Agent 当前离线。我会扩大历史窗口，包含最后一次可用采样。'))
  const history = await historicalMetrics(actions, host, minutes)
  const { cpu } = history.values
  const rates = formatNetworkRates({ send_rate: metrics.network_send_bps, recv_rate: metrics.network_receive_bps })
  const current = copy(
    `CPU **${metrics.cpu_percent}%**, memory **${metrics.memory_percent}%**, disk **${metrics.disk_percent}%**. Network receive is **${rates.receive}** and send is **${rates.send}**.`,
    `CPU **${metrics.cpu_percent}%**，内存 **${metrics.memory_percent}%**，磁盘 **${metrics.disk_percent}%**。网络接收 **${rates.receive}**，发送 **${rates.send}**。`,
  )
  if (!agent_online) {
    await actions.say(copy(
      `**${host.name} is offline.** ${current} These values are from the last sample at ${metrics.sampled_at}. The history window has ${history.buckets} buckets. Check the Agent connection before treating any of this as current.`,
      `**${host.name} 已离线。** ${current} 这些数值来自 ${metrics.sampled_at} 的最后一次采样。历史窗口内有 ${history.buckets} 个采样区间。请先确认 Agent 连接，再判断当前负载。`,
    ))
    return
  }
  const historyText = cpu ? copy(
    ` Over the last hour CPU averaged **${cpu.mean}%** and peaked at **${cpu.maximum}%**.`,
    `过去一小时 CPU 平均 **${cpu.mean}%**，最高 **${cpu.maximum}%**。`,
  ) : ''
  const summary = copy(`**${host.name}** · ${current}`, `**${host.name}**。 ${current}`) + historyText
  if (!canUseAgentTerminal(host.id)) {
    await actions.say(summary + copy(
      ' This asset grants monitoring access. Reading the process snapshot requires Agent terminal access.',
      '此资产已授权监控。读取主机进程采样需要 Agent 终端权限。',
    ))
    return
  }
  await actions.say(copy(
    'I’ll read the latest process snapshot to see which workload accounts for most of the sampled CPU use.',
    '我再读取主机的进程采样，确认当前 CPU 主要由哪个服务使用。',
  ))
  const processName = ({
    'bookshop-web': 'nginx', 'bookshop-db': 'postgres', 'bookshop-reports': 'sales-report-worker',
    'bookshop-storage': 'backup-indexer',
  } as Record<string, string>)[host.name] ?? 'systemd'
  const workerRunning = dockerContainers.find(container => container.id === salesWorkerID)?.state === 'running'
  const topProcess = host.id === dockerHostID && !workerRunning ? 'report-api' : processName
  const processes = [
    { name: topProcess, cpu: round(metrics.cpu_percent * 0.55) },
    { name: 'opscairn-agent', cpu: round(metrics.cpu_percent * 0.14) },
    { name: 'systemd-journald', cpu: round(metrics.cpu_percent * 0.08) },
  ]
  await agentFiles(actions, host).read(processPath, copy('Read the process snapshot', '读取进程采样'), () => [
    `sampled_at=${metrics.sampled_at}`, 'PROCESS                 HOST CPU SHARE',
    ...processes.map(item => `${item.name.padEnd(24)}${item.cpu}%`),
  ].join('\n'))
  const top = processes[0]
  const processText = copy(
    ` The process snapshot shows \`${top.name}\` at **${top.cpu}%** of host CPU.`,
    `进程采样显示 \`${top.name}\` 使用了整机 **${top.cpu}%** 的 CPU。`,
  )
  const advice = metrics.disk_percent >= 80 ? copy(
    ' Disk usage is above 80%. Check report and log retention before the next run.',
    '磁盘已超过 80%。建议在下一轮任务前检查报表和日志的保留策略。',
  ) : copy(
    ' Watch whether the same process stays at the top if load rises again.',
    '如果负载再次升高，可以观察是否仍由同一进程占用最多。',
  )
  await actions.say(summary + processText + advice)
}

async function diagnoseWorker(actions: ScenarioActions, restart: boolean) {
  await actions.say(copy('I’ll locate the report worker and check its current Docker state.', '我先定位报表任务，再核对容器的当前状态。'))
  const { items } = await inventory(actions)
  const host = items.find(item => item.id === dockerHostID)
  if (!host?.agent_online) {
    await actions.say(copy('No online Agent is available for the report host.', '报表主机没有在线的 Agent，暂时无法核实容器状态。'))
    return
  }
  const docker = await dockerRead(actions, host)
  const worker = docker.containers.find(item => item.id === salesWorkerID)
  if (!worker) {
    await actions.say(copy('Couldn’t find the report worker on the selected host.', '在报表主机上找不到报表任务容器。'))
    return
  }
  if (!canUseAgentTerminal(host.id)) {
    await actions.say(copy(
      `The report worker is ${worker.state}. Reading its host log or restarting it requires Agent terminal access.`,
      '已读取报表容器状态。读取主机日志或重启容器需要 Agent 终端权限。',
    ))
    return
  }
  const revision = containerRevision(worker.id)
  const files = agentFiles(actions, host)
  await actions.say(copy(
    `I found \`${worker.name}\` on \`${host.name}\`. I’ll read its recent worker log to see where the last refresh ended.`,
    `在 \`${host.name}\` 找到了 \`${worker.name}\`。我会读取近期日志，确认上次刷新进行到哪一步。`,
  ))
  const workerLog = await files.read(workerLogPath, copy('Read report worker logs', '读取报表容器日志'),
    () => recentContainerLogs(worker.id).join('\n'))
  const lastCacheEvent = workerLog.content.split('\n').reverse().find(line =>
    /CACHE_UPSTREAM_TIMEOUT|CACHE_UNAVAILABLE|CACHE_CONNECTED/.test(line)) ?? ''
  const staleCache = lastCacheEvent.includes('CACHE_UPSTREAM_TIMEOUT') && lastCacheEvent.includes(previousCacheEndpoint)
  if (staleCache) await actions.say(copy(
    'The last failure in the log was a cache timeout. I’ll check whether the cache service is now ready for connections.',
    '日志里的最后一次失败是缓存超时。我会检查缓存服务当前能否接收连接。',
  ))
  else await actions.say(copy('I’ll verify the current cache service before drawing a conclusion.', '我会先核实当前的缓存服务，再判断下一步。'))
  const sample = restart ? undefined : await assetMetrics(actions, host)
  const cacheCheck = await dockerRead(actions, host, reportCacheID)
  const cache = cacheCheck.containers[0]
  const cacheReady = cache?.state === 'running' && cache.health === 'healthy'
  const cacheRevision = containerRevision(reportCacheID)
  const cacheLog = await files.read(cacheLogPath, copy('Read report cache logs', '读取报表缓存日志'),
    () => recentContainerLogs(reportCacheID).join('\n'))
  const listener = cacheLog.content.split('\n').reverse().find(line => line.includes('Listening at'))
  const endpointConfirmed = cacheReady && listener?.includes(reportCacheEndpoint)
  const metrics = sample?.metrics
  const resources = metrics ? copy(
    ` Host CPU is ${metrics.cpu_percent}%, memory ${metrics.memory_percent}%, and disk ${metrics.disk_percent}%.`,
    `主机 CPU 为 ${metrics.cpu_percent}%，内存为 ${metrics.memory_percent}%，磁盘为 ${metrics.disk_percent}%。`,
  ) : ''
  const current = dockerContainers.find(item => item.id === worker.id)
  if (!current || containerRevision(worker.id) !== revision) {
    await actions.say(copy('The worker changed while I was checking it. Run the diagnosis again against the new state.', '排查期间报表容器状态发生了变化。请重新排查，以获取最新结果。'))
    return
  }
  if (!cacheReady) {
    await actions.say(copy(
      `The cache service is unavailable.${resources} Restore the cache service and check its health before restarting the report worker.`,
      `当前缓存服务不可用。${resources} 请先恢复缓存并确认健康检查通过，再考虑重启报表容器。`,
    ))
    return
  }
  if (worker.state === 'running' && worker.health === 'healthy') {
    await actions.say(copy(
      `**${worker.name}** is running and healthy. ${lastCacheEvent.includes('CACHE_CONNECTED') ? 'The latest worker log confirms the cache connection. ' : ''}A restart isn’t needed.`,
      `**${worker.name}** 正在运行，健康检查已通过。${lastCacheEvent.includes('CACHE_CONNECTED') ? '最新日志也确认了缓存连接。' : ''}当前无需重启。`,
    ))
    return
  }
  const explanation = worker.state === 'exited'
    ? copy(`**${worker.name}** is stopped, so it is not refreshing the report.`, `**${worker.name}** 已停止，当前不会刷新报表。`)
    : staleCache && endpointConfirmed
      ? copy(
        `The worker timed out on \`${previousCacheEndpoint}\`, while the healthy cache is listening at \`${reportCacheEndpoint}\`. That points to a stale cache connection in the worker.${resources}`,
        `任务连接旧地址 \`${previousCacheEndpoint}\` 时超时，但当前健康的缓存服务监听在 \`${reportCacheEndpoint}\`。两条日志指向任务仍在复用旧连接。${resources}`,
      )
      : copy(
        `The cache is currently healthy, but **${worker.name}** still fails its health check.${resources} The logs don’t establish a current cache outage.`,
        `当前缓存正常，但 **${worker.name}** 的健康检查仍未通过。${resources} 日志未显示当前缓存故障。`,
      )
  if (!restart) {
    await actions.say(explanation + (worker.state === 'exited'
      ? copy(' Start it when the report refresh should resume.', '如需恢复报表刷新，可以启动该容器。')
      : copy(' Restart the worker to reload its cache connection, then recheck its health and the latest log.', '可以重启报表任务以重新建立缓存连接，然后复核健康状态和最新日志。')))
    return
  }
  await actions.say(explanation + copy(
    ` I’ll request approval to restart only \`${worker.name}\` on \`${host.name}\`, then verify its health and new log entries.`,
    `我会申请只重启 \`${host.name}\` 上的 \`${worker.name}\`，随后核对健康状态与新增日志。`,
  ))
  const result = await actions.restart({
    session: files.session, container: worker, revision, cacheRevision, command: `docker restart ${worker.name}`,
    description: copy(`Restart ${worker.name}`, `重启 ${worker.name}`),
    reason: copy(
      `May I restart the report worker on ${host.name} so it can reconnect to the cache and resume refreshing reports?`,
      `是否允许我重启 ${host.name} 上的报表任务容器，让它重新连接缓存并恢复报表刷新？`,
    ),
  })
  if (result === 'denied') {
    await actions.say(copy('You declined the request. The restart did not run and I made no changes.', '你拒绝了请求。这次重启没有执行，我没有更改容器状态。'))
    return
  }
  if (result === 'access_unavailable') {
    await actions.say(copy('Agent terminal access is unavailable. I left the report worker unchanged.', '当前无法使用 Agent 终端，报表容器状态未更改。'))
    return
  }
  if (result !== 'completed') {
    await actions.say(result === 'changed'
      ? copy('The worker or its cache changed before execution. I left it alone. Run a fresh diagnosis before requesting another restart.', '执行前报表容器或缓存状态已变化，我没有重启。请先重新排查，再申请操作。')
      : copy('The approval expired. The restart did not run.', '审批已超时，这次重启没有执行。'))
    return
  }
  await actions.say(copy(
    'The restart command completed. I’ll verify the container’s current state and read the new log entries.',
    '重启命令已完成。我会核对当前容器状态，再读取最新日志确认结果。',
  ))
  const verified = await dockerRead(actions, host, worker.id)
  const logAfter = await files.read(workerLogPath, copy('Verify logs after restart', '核对重启后的日志'),
    () => recentContainerLogs(worker.id).join('\n'))
  const lastLog = logAfter.content.trim().split('\n').pop() ?? ''
  if (verified.containers[0]?.state === 'running' && verified.containers[0].health === 'healthy' &&
    lastLog.includes('CACHE_CONNECTED') && containerRevision(worker.id) === revision + 1) {
    await actions.say(copy(
      `The worker restarted and is **running and healthy**. Its newest log confirms a connection to \`${reportCacheEndpoint}\`. The November report cutoff is unchanged.`,
      `报表容器已重启，当前**运行正常**。最新日志确认已连接 \`${reportCacheEndpoint}\`，11 月报表的截止日期未变。`,
    ))
  } else {
    await actions.say(copy(
      'The restart ran. Check the container state and latest logs to see whether the service recovered.',
      '已执行重启。请检查容器状态和最新日志，确认服务是否恢复。',
    ))
  }
}

async function compareOrders(actions: ScenarioActions) {
  await actions.say(copy('I’ll find the bookshop database and confirm which tables hold the report and the orders.', '我先定位山径书店的数据库，并确认报表和订单分别存在哪张表。'))
  const { items } = await actions.read('database_list', {}, () => {
    const { id, name, engine, database } = bookshopConnection()
    return { items: [{ id, name, engine, database }], next_offset: null }
  })
  const [database] = items
  await actions.read('database_get_schema', { database_id: database.id, kind: 'tables' }, () => {
    const metadata = bookshopMetadata('tables')!
    return {
      columns: metadata.columns, rows: metadata.rows, truncated: metadata.truncated,
      execution: 'fixed_read_only_metadata_sql', table_data_read: false,
    }
  })
  await actions.read('database_get_schema', {
    database_id: database.id, kind: 'columns', schema: 'public', table: 'orders',
  }, () => {
    const metadata = bookshopMetadata('columns', 'public', 'orders')!
    return {
      columns: metadata.columns, rows: metadata.rows, truncated: metadata.truncated,
      execution: 'fixed_read_only_metadata_sql', table_data_read: false,
    }
  })
  async function query(sql: string, description: string) {
    const response = await actions.read('database_query_sql', {
      database_id: database.id, sql, description, reason: copy('Read the committed data for the report comparison.', '读取已提交的数据，用于核对报表。'),
    }, () => ({ result: queryBookshop(sql), read_only: true, isolated: true }))
    return response.result.rows
  }
  await actions.say(copy(
    'I found the report snapshot and the order ledger. I’ll read the published figure and independently total the campaign orders.',
    '已经找到报表快照和订单明细。我会先读取报表销量，再单独汇总活动期间的订单。',
  ))
  const [[reportedValue]] = await query('SELECT reported_books FROM reporting.sales_report;', copy('Read the published sales total', '读取报表销量'))
  const { start, end } = bookshopCampaign
  const [[orderValue]] = await query(
    `SELECT SUM(quantity) AS books_sold
FROM public.orders
WHERE order_date BETWEEN '${start}'
                     AND '${end}';`,
    copy('Sum the committed campaign orders', '汇总已提交的活动订单'),
  )
  const reported = Number(reportedValue)
  const total = Number(orderValue)
  const gap = total - reported
  await actions.say(copy(
    `The ledger shows **${total} books** and the report shows **${reported}**. The difference is **${gap}**. I’ll check the cutoff date before attributing the gap.`,
    `订单合计 **${total} 本**，报表记了 **${reported} 本**，相差 **${gap} 本**。我会先核对报表的截止日期，再判断差额从哪来。`,
  ))
  const [[cutoff]] = await query('SELECT cutoff_date FROM reporting.sales_report;', copy('Read the report cutoff', '读取报表截止日期'))
  await actions.say(copy(
    `The report stopped at **${cutoff}**. I’ll compare the orders after that date with the total through the cutoff.`,
    `报表统计截至 **${cutoff}**。我会核对之后的订单，再汇总截止日以内的销量。`,
  ))
  const late = await query(
    `SELECT order_id, order_date, quantity
FROM public.orders
WHERE order_date > '${cutoff}'
ORDER BY order_date;`,
    copy('Find orders after the cutoff', '查询截止日期之后的订单'),
  )
  const [[throughCutoff]] = await query(
    `SELECT SUM(quantity) AS books_through_cutoff
FROM public.orders
WHERE order_date BETWEEN '${start}'
                     AND '${cutoff}';`,
    copy('Reconcile sales through the cutoff', '核对截止日以内的销量'),
  )
  const lateBooks = late.reduce((sum, row) => sum + Number(row[2]), 0)
  const sameSnapshot = Number(throughCutoff) + lateBooks === total
  if (!sameSnapshot) {
    await actions.say(copy('The order totals changed between the read-only queries, so these results don’t reconcile. Rerun the comparison against the current ledger.', '几次只读查询之间订单发生了变化，当前结果无法对平。请用最新订单重新核对。'))
    return
  }
  const enOrders = late.map(([id, date, books]) => `**${id}** (${date}, ${books} books)`).join(' and ')
  const zhOrders = late.map(([id, date, books]) => `**${id}**（${date}，${books} 本）`).join('、')
  const explanation = Number(throughCutoff) === reported
    ? copy(`Sales through the cutoff total **${throughCutoff}**, matching the report. The cutoff accounts for the full difference.`, `截至该日的销量为 **${throughCutoff} 本**，与报表一致。截止日期解释了全部差额。`)
    : copy(`Sales through the cutoff total **${throughCutoff}**, while the report records **${reported}**. The current ledger and the fixed report snapshot also differ within the reporting period.`, `截至该日的销量为 **${throughCutoff} 本**，报表记录 **${reported} 本**。统计范围内的订单明细与报表快照也存在差异。`)
  await actions.say(copy(
    `The campaign ledger shows **${total} books** and the report shows **${reported}**. The report’s cutoff was **${cutoff}**. Orders ${enOrders} came later, totaling **${lateBooks} books**. ${explanation}`,
    `活动订单合计 **${total} 本**，报表为 **${reported} 本**。报表截止日期是 **${cutoff}**，之后的订单 ${zhOrders} 共 **${lateBooks} 本**。${explanation}`,
  ))
}

export async function runScenario(turn: AITurn, actions: ScenarioActions) {
  const target = targetInTurn(turn)
  const prompt = turn.input.toLowerCase()
  if (/workspace/.test(prompt) && /csv/.test(prompt)) return actions.report()
  const readOnly = /(?:do not|don't|without)\s+restart|(?:不要|不用|别|无需)重启/.test(prompt)
  const restart = !readOnly && /restart|重启/.test(prompt) && /worker|container|docker|容器|报表/.test(prompt)
  const docker = /docker|container|worker|容器/.test(prompt)
  const resources = /\b(?:host|cpu|ram|memory|metrics?|disk|network|resources?)\b|主机|内存|磁盘|资源|监控/.test(prompt)
  const sales = /\b(?:sql|database|reports?|orders?|cutoff|books)\b|报表|订单|数据库|销量/.test(prompt)
  if (restart) {
    const workerNamed = /sales-report-worker|report worker|报表(?:任务)?容器/.test(prompt)
    const anotherContainer = dockerContainers.some(item => item.id !== salesWorkerID && prompt.includes(item.name))
    const namedHost = prompt.match(/\bbookshop-[\w-]+/)?.[0]
    if (!workerNamed || anotherContainer || (namedHost && namedHost !== 'bookshop-reports')) {
      return actions.say(copy(
        'The restart scenario is available for sales-report-worker on bookshop-reports.',
        '演示中的重启流程适用于 bookshop-reports 上的 sales-report-worker。',
      ))
    }
    return diagnoseWorker(actions, true)
  }
  if (docker) return diagnoseWorker(actions, false)
  if (resources || (target?.kind === 'host' && !sales)) return checkResources(turn, actions)
  if (sales || target?.kind === 'database') return compareOrders(actions)
  await actions.say(copy(
    'Try asking about a bookshop host, the Docker report worker, or the difference between the November report and the order ledger.',
    '可以问我书店主机的负载、报表容器的状态，或 11 月销量报表与订单明细的差异。',
  ))
}
