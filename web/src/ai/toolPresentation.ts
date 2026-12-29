import { punctuation, tr } from '@/i18n'
import { formatNetworkRates, isNetworkRate } from '@/networkRates'

import type { AIExecutionProgress, AIToolCall, AIWebSource } from '@/apis/ai'
import { registrationActions, registrationFields } from './registration'
import { canonicalToolName, isShellCommand, isShellOutput } from './activity'
import { workspaceFailure, workspaceTransferFields } from './workspaceTools'
import { isWebToolSource } from './webSources'

export interface ToolTable {
  title?: string
  columns: string[]
  rows: (string | null)[][]
}

export interface ToolPresentation {
  state?: string
  reason?: string
  code?: { label: string; text: string }
  fields: { label: string; value: string }[]
  tables: ToolTable[]
  messages: string[]
  webPages?: { title?: string; sources: AIWebSource[] }
}

function record(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

function cell(value: unknown): string | null {
  if (value === null || value === undefined) return null
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  return '—'
}

const metricLabels: Record<string, string> = {
  get cpu_percent() { return punctuation.value.withParentheses('CPU', '%') },
  get memory_percent() { return tr('ai.toolPresentation.neiCun') },
  get disk_percent() { return tr('ai.toolPresentation.ciPan') },
}

const transactionLabels: Record<string, string> = {
  get idle() { return tr('ai.toolPresentation.weiKaiQiShiWu') },
  get transaction() { return tr('ai.toolPresentation.shiWuJinXingZhong') },
  get failed() { return tr('ai.toolPresentation.shiWuFailedXuHuiGun') },
  get committed() { return tr('ai.toolPresentation.yiSubmit') },
  get rolled_back() { return tr('ai.toolPresentation.yiHuiGun') },
  get active() { return tr('ai.toolPresentation.sessionYiJianLi') },
  get closed() { return tr('ai.toolPresentation.sessionYiGuanBi') },
}

const outcomeLabels = {
  get unknown() { return tr('common.status.unknown') },
  get userDenied() { return tr('ai.toolPresentation.yiJuJue') },
  get credentialCheckFailed() { return tr('ai.toolPresentation.pingJuJianChaWeiTongGuo') },
  get refused() { return tr('ai.toolPresentation.executeShouZu') },
}

export function toolOutcomeLabel(code: keyof typeof outcomeLabels) {
  return outcomeLabels[code]
}

export function toolOutcomeCode(tool: AIToolCall, progress?: AIExecutionProgress) {
  const data = record(progress?.result ?? tool.result)
  const error = record(data.error)
  if (tool.name?.startsWith('workspace_') && [error.code, error.reason_code, data.code, data.reason_code].includes('workspace_outcome_unknown')) return 'unknown' as const
  if (error.code === 'outcome_unknown' || data.code === 'outcome_unknown' || data.status === 'unknown' || progress?.status === 'unknown' || error.reason_code === 'memory_outcome_unknown')
    return 'unknown' as const
  if (data.code === 'user_denied' || error.reason_code === 'user_denied')
    return 'userDenied' as const
  if (error.reason_code === 'private_credential_check_failed' || error.reason_code === 'secret_channel_required')
    return 'credentialCheckFailed' as const
  if (data.denied === true || data.code === 'execution_refused' || error.code === 'execution_refused')
    return 'refused' as const
  const status = progress?.status ?? data.status ?? tool.status
  if (status === 'completed' && data.running !== true && record(data.result).outcome_known === false &&
    isShellOutput(canonicalToolName(tool.name)))
    return 'unknown' as const
}

// Select user-facing fields without changing the original tool or wire data.
// In particular, SQL JSON values are already strings and remain untouched.
export function toolPresentation(
  tool: AIToolCall,
  _names: Record<string, string>,
  progress?: AIExecutionProgress,
  omitFilePath = false,
): ToolPresentation {
  const view: ToolPresentation = { fields: [], tables: [], messages: [] }
  const args = tool.arguments
  const name = canonicalToolName(tool.name)
  const raw = progress?.result ?? tool.result
  const data = record(raw)
  const error = record(data.error)
  const result = record(data.result)
  const session = record(data.session)
  // A failed tool can also mean the command never ran. Use the original Shell
  // result or a terminal execution snapshot, including when reopening history.
  const finishedShell = isShellCommand(name) && data.running !== true && (
    (data.status === 'completed' || data.status === 'failed') && typeof data.execution_id === 'string' ||
    data.status === undefined && result.outcome_known === true && typeof result.exit_code === 'number'
  )
  if (!finishedShell && typeof args.reason === 'string' && args.reason.trim()) view.reason = args.reason
  const memoryErrors: Record<string, string> = {
    memory_invalid: tr('ai.toolPresentation.memoryCanShuWuXiao'),
    memory_version_conflict: tr('ai.toolPresentation.memoryYiUpdateQingAgainReadHouEdit'),
  }
  const memoryError = name?.startsWith('memory_') && typeof error.reason_code === 'string'
    ? memoryErrors[error.reason_code]
    : undefined
  const field = (label: string, value: unknown) => {
    if (value === undefined || value === null || value === '') return
    if (typeof value === 'object') return
    view.fields.push({ label, value: String(value) })
  }
  const message = (value: unknown) => {
    if (typeof value === 'string' && value.trim() && !view.messages.includes(value))
      view.messages.push(value)
  }
  field(tr('ai.toolPresentation.gongZuoDirectory'), args.cwd ?? session.cwd)
  if (typeof args.command === 'string' && args.command.trim())
    view.code = { label: tr('ai.toolPresentation.mingLing'), text: args.command }
  else if (typeof args.sql === 'string' && args.sql.trim())
    view.code = { label: 'SQL', text: args.sql }
  const transports: Record<string, string> = { agent: 'Agent', ssh: 'SSH', database: tr('ai.toolPresentation.database') }
  const transport = args.transport ?? session.transport
  if (typeof transport === 'string') field(tr('ai.toolPresentation.connectionFangShi'), transports[transport])
  field(tr('ai.toolPresentation.moShiSchema'), args.schema)
  field(tr('ai.toolPresentation.biao'), args.table)
  if (typeof args.minutes === 'number') field(tr('ai.toolPresentation.queryFanWei'), tr('ai.toolPresentation.jinFenZhong', { minutes: args.minutes }))

  const workspaceError = name?.startsWith('workspace_') && workspaceFailure([data.code, data.reason_code, error.code, error.reason_code, result.code])
  const outcome = toolOutcomeCode(tool, progress)
  if (outcome) view.state = toolOutcomeLabel(outcome)
  if (outcome === 'unknown') {
    if (name.startsWith('memory_')) message(tr('ai.toolPresentation.checkMemory'))
    if (['personal_copy_file', 'edit_file', 'workspace_write_file', 'workspace_edit_file', 'workspace_import', 'workspace_export'].includes(name)) message(tr('ai.toolPresentation.checkFile'))
  } else if (workspaceError) {
    message(workspaceError)
  } else if ([data.code, data.reason_code, error.code, error.reason_code, result.code].includes('agent_updating')) {
    message(tr('common.forms.agentUpdating'))
  } else {
    message(data.error)
    if (args.private_output === true && outcome === 'credentialCheckFailed')
      message(tr('ai.toolPresentation.selectedZeSiMiJiaoFuLingWeiExecute'))
    else
      message(memoryError ?? error.message)
    message(data.message)
    message(result.error)
  }

  if (Object.prototype.hasOwnProperty.call(registrationActions, name)) {
    view.fields.push(...registrationFields(args))
    field('ID', data.connection_id ?? data.database_id ?? data.host_id)
    if (data.credential_id && !args.credential_id) field(tr('ai.credentialArtifact.pingJu'), data.credential_id)
    if (typeof data.public_key === 'string' && (name === 'credential_generate_ssh_key' || name === 'credential_get_public_key')) {
      field('SHA256', data.fingerprint)
      view.code = { label: tr('settings.sshGateway.keys'), text: data.public_key }
    }
    if (data.test_status === 'passed') message(tr('database.databasesView.connectionSuccess'))
    if (data.test_status === 'failed') message(tr('ai.registration.testFailed'))
    if (name === 'credential_list' && Array.isArray(data.credentials)) {
      if (data.next_offset != null) message(tr('ai.toolPresentation.haiYouGengDuoResult'))
      view.tables.push({
        columns: ['ID', tr('credentials.credentialsView.credentialName'), tr('ai.private.username'), tr('credentials.credentialsView.renZhengType')],
        rows: data.credentials.map(record).map(item => [
          cell(item.credential_id), cell(item.name), cell(item.username),
          item.kind === 'ssh_private_key' ? tr('credentials.credentialsView.sshSiYao') : tr('credentials.credentialsView.zhangHaoMiMa'),
        ]),
      })
    }
    if (name === 'database_list_drivers' && Array.isArray(data.drivers)) {
      view.tables.push({
        columns: [tr('database.databasesView.databaseType'), tr('database.databasesView.databaseQuDong'), tr('ai.toolPresentation.status')],
        rows: data.drivers.map(record).map(item => [
          cell(item.engine), cell(item.id),
          item.id === 'builtin' ? tr('database.databasesView.neiZhiQuDong')
            : item.status === 'damaged' ? tr('database.databasesView.xiaoYanFailed')
              : item.status !== 'installed' ? tr('database.databasesView.weiXiaZai')
                : item.executable ? tr('database.databasesView.yiXiaZai') : tr('database.databasesView.zanBuKeExecute'),
        ]),
      })
    }
  }

  if (name === 'web_search') {
    field(tr('ai.toolPresentation.searchCi'), args.query)
    if (tool.status === 'completed' && !data.error && Array.isArray(data.results)) {
      const sources = data.results.filter(isWebToolSource)
      if (sources.length) view.webPages = { sources }
    }
  } else if (name === 'web_fetch' && tool.status === 'completed' && !data.error) {
    const title = record(data.source).title
    if (typeof title === 'string' && title) {
      view.webPages = { title, sources: isWebToolSource(data.source) ? [data.source] : [] }
    }
  }

  if (isShellOutput(name)) {
    if (outcome !== 'unknown' && result.outcome_known === true && typeof result.exit_code === 'number')
      field(tr('ai.toolPresentation.tuiChuMa'), result.exit_code)
  }

  if (name === 'personal_copy_list' || name === 'workspace_list') {
    field(tr('ai.toolPresentation.directory'), args.path ?? data.path)
    if (Array.isArray(data.entries)) {
      view.tables.push({ columns: [tr('ai.toolPresentation.name'), tr('ai.toolPresentation.type')], rows: data.entries.map(item => {
        const entry = record(item)
        return [String(entry.name ?? ''), entry.symlink ? tr('ai.workspaceTools.link') : entry.directory ? tr('ai.toolPresentation.directory') : tr('ai.toolPresentation.file')]
      }) })
      if (data.next_offset !== undefined || data.truncated === true) message(tr('ai.toolPresentation.jinXianShiBuFenDirectoryXiang'))
    }
  }
  if (name === 'workspace_search') {
    field(tr('ai.toolPresentation.directory'), args.path ?? data.path)
    field(tr('ai.toolPresentation.search'), args.query)
    if (Array.isArray(data.matches)) {
      view.tables.push({
        columns: [tr('ai.toolPresentation.file'), tr('ai.workspaceTools.line'), tr('ai.toolPresentation.fileContent')],
        rows: data.matches.map(record).map(item => [cell(item.path), cell(item.line), cell(item.text)]),
      })
    }
    if (data.truncated === true) message(tr('ai.toolPresentation.haiYouGengDuoResult'))
  }
  if (name === 'workspace_import' || name === 'workspace_export')
    view.fields.push(...workspaceTransferFields(name, args))
  if (['personal_copy_file', 'workspace_import', 'workspace_export'].includes(name) && outcome !== 'unknown') {
    if (typeof data.bytes === 'number' && !data.code) field(tr('ai.toolPresentation.copied'), tr('ai.toolPresentation.ziJie', { bytes: data.bytes }))
    message(result.message)
  }
  if (['read_file', 'edit_file', 'workspace_read_file', 'workspace_write_file', 'workspace_edit_file'].includes(name)) {
    if (!omitFilePath) field(tr('ai.toolPresentation.file'), data.path ?? args.path)
    if (name === 'read_file' || name === 'workspace_read_file') {
      if (name === 'workspace_read_file' && (args.start_line || args.end_line))
        field(tr('ai.workspaceTools.line'), `${args.start_line ?? 1}–${args.end_line ?? data.total_lines ?? ''}`)
      if (data.code === 'file_size_limit') message(tr('ai.toolPresentation.fileChaoGuoDanCiReadXiaoShangXian'))
      if (data.exists === false) field(tr('ai.toolPresentation.fileStatus'), tr('ai.toolPresentation.buCunZai'))
      else if ((data.exists === true || name === 'workspace_read_file') && typeof data.content === 'string') {
        if (data.content) view.code = { label: tr('ai.toolPresentation.fileContent'), text: data.content }
        else message(tr('ai.toolPresentation.fileWeiKong'))
      }
      if (data.truncated === true) message(tr('ai.toolPresentation.haiYouGengDuoResult'))
    } else if (outcome !== 'unknown') {
      if (name === 'workspace_write_file' && typeof args.content === 'string' && args.content)
        view.code = { label: tr('ai.toolPresentation.fileContent'), text: args.content }
      if (typeof data.bytes === 'number') field(tr('ai.toolPresentation.fileDaXiao'), tr('ai.toolPresentation.ziJie', { bytes: data.bytes }))
      if ((args.replace_all === true || name === 'workspace_edit_file') && typeof data.replacements === 'number')
        field(tr('ai.toolPresentation.tiHuanCiShu'), tr('ai.toolPresentation.chu', { replacements: data.replacements }))
      if (data.changed === true) field(tr('ai.toolPresentation.editResult'), tr('ai.toolPresentation.yiUpdate'))
      else if (data.changed === false) field(tr('ai.toolPresentation.editResult'), tr('ai.toolPresentation.contentWeiBianHua'))
    }
  }

  if (name?.startsWith('memory_')) {
    const kinds: Record<string, string> = { machine: tr('ai.toolPresentation.machineMemory'), personal: tr('ai.toolPresentation.personalMemory'), environment: tr('ai.toolPresentation.environmentMemory') }
    const facts: Record<string, string> = { fact: tr('ai.toolPresentation.shiShi'), historical: tr('ai.toolPresentation.liShiJieLun'), hypothesis: tr('ai.toolPresentation.daiVerifyTuiCe') }
    const entry = name === 'memory_read' ? data : record(data.entry)
    const kind = typeof entry.kind === 'string' ? entry.kind : args.kind
    if (typeof kind === 'string' && (kind !== args.kind || String(args.description ?? '').trim()))
      field(tr('ai.toolPresentation.memoryType'), kinds[kind])
    if (name === 'memory_list') {
      field(tr('ai.toolPresentation.search'), args.query)
      if (Array.isArray(data.items)) {
        const matchLabels: Record<string, string> = { keyword: tr('ai.toolPresentation.guanJianCi'), semantic: tr('ai.toolPresentation.yuYi'), both: tr('ai.toolPresentation.guanJianCiYuYuYi') }
        const matches = data.items.some(item => typeof record(item).match === 'string')
        view.tables.push({
          columns: matches ? [tr('memory.entry.content'), tr('ai.toolPresentation.xingZhi'), tr('ai.toolPresentation.piPeiFangShi')] : [tr('memory.entry.content'), tr('ai.toolPresentation.xingZhi')],
          rows: data.items.map(item => {
            const entry = record(item)
            const row = [cell(entry.content ?? entry.summary), typeof entry.fact_type === 'string' ? facts[entry.fact_type] ?? null : null]
            if (matches) row.push(typeof entry.match === 'string' ? matchLabels[entry.match] ?? null : null)
            return row
          }),
        })
      }
      if (data.next_offset !== undefined && data.next_offset !== null) message(tr('ai.toolPresentation.haiYouGengDuoMemory'))
    } else {
      field(tr('ai.toolPresentation.version'), entry.version)
      if (typeof entry.fact_type === 'string') field(tr('ai.toolPresentation.contentXingZhi'), facts[entry.fact_type])
      if (name === 'memory_read') {
        if (typeof entry.content === 'string') {
          message(entry.content)
        } else {
          field(tr('ai.toolPresentation.summary'), entry.summary)
          message(entry.body)
        }
      }
      if (outcome !== 'unknown' && data.changed === false) field(tr('ai.toolPresentation.editResult'), tr('ai.toolPresentation.contentWeiBianHua'))
      else if (outcome !== 'unknown' && data.changed === true) field(tr('ai.toolPresentation.editResult'), name === 'memory_delete' ? tr('ai.toolPresentation.deleted') : tr('ai.toolPresentation.saved'))
    }
  }

  const sqlTable = (item: Record<string, unknown>, title?: string) => {
    message(item.error_message)
    message(item.error_detail)
    message(item.error_hint)
    message(item.message)
    if (Array.isArray(item.columns) && item.columns.length && Array.isArray(item.rows)) {
      const columns = item.columns.map(value => cell(value) ?? '')
      view.tables.push({
        title, columns,
        rows: item.rows.filter(Array.isArray).map(row => columns.map((_, index) => cell(row[index]))),
      })
    }
    if (typeof item.command_tag === 'string') {
      if (/^(INSERT|UPDATE|DELETE|MERGE)\b/.test(item.command_tag)) field(tr('ai.toolPresentation.yingXiangXingShu'), item.affected)
      else if (!/^SELECT\b/.test(item.command_tag)) field(tr('ai.toolPresentation.executeResult'), item.command_tag)
    }
    if (item.truncated === true) message(tr('ai.toolPresentation.resultYiJieDuanJinXianFenShuJu'))
  }
  if (['execute_sql', 'query_sql', 'get_database_schema'].includes(name)) {
    const sql = Array.isArray(data.columns) ? data : result
    if (Array.isArray(sql.result_sets)) {
      sql.result_sets.forEach((item, index) => sqlTable(record(item), tr('ai.toolPresentation.result', { index: index + 1 })))
    } else {
      sqlTable(sql)
    }
  }

  // Keep NULL and empty strings distinct in SQL results. Only status tables
  // collapse absent columns and use a dash for individual missing values.
  function statusTable(columns: string[], rows: (string | null)[][]): ToolTable {
    const visible = columns.map((_, index) => index === 0 || rows.some(row => row[index] != null))
    return {
      columns: columns.filter((_, index) => visible[index]),
      rows: rows.map(row => row.filter((_, index) => visible[index]).map(value => value || '—')),
    }
  }

  if ((name === 'list_assets' || name === 'list_databases') && Array.isArray(data.items)) {
    const items = data.items.map(record)
    view.tables.push(name === 'list_assets'
      ? statusTable(
          [tr('ai.toolPresentation.asset'), tr('ai.toolPresentation.agentStatus')],
          items.map(item => [cell(item.name), item.agent_online === true ? tr('ai.toolPresentation.online') : item.agent_online === false ? tr('ai.toolPresentation.offline') : null]),
        )
      : {
          columns: [tr('ai.toolPresentation.name'), tr('ai.toolPresentation.type'), tr('ai.toolPresentation.database')],
          rows: items.map(item => [cell(item.name), cell(item.engine), cell(item.database)]),
        })
    if (data.next_offset !== undefined && data.next_offset !== null) message(tr('ai.toolPresentation.haiYouGengDuoResult'))
  }
  if (name === 'list_execution_targets' && Array.isArray(data.ssh_connections)) {
    view.tables.push({ columns: [tr('ai.toolPresentation.sshConnection')], rows: data.ssh_connections.map(item => [cell(record(item).name)]) })
  }
  if (name === 'get_asset_metrics') {
    const metrics = record(data.metrics)
    for (const [key, label] of Object.entries(metricLabels)) field(label, metrics[key])
    if (metrics.network_send_bps != null || metrics.network_receive_bps != null) {
      const rates = formatNetworkRates({ send_rate: metrics.network_send_bps, recv_rate: metrics.network_receive_bps })
      if (isNetworkRate(metrics.network_send_bps)) field(tr('monitoring.workspaceStatus.send'), rates.send)
      if (isNetworkRate(metrics.network_receive_bps)) field(tr('monitoring.workspaceStatus.receive'), rates.receive)
    }
    field(tr('ai.toolPresentation.connectionShu'), metrics.connection_count)
    field(tr('monitoring.monitoringView.protocolConnections', { protocol: 'TCP' }), metrics.tcp_connection_count)
    field(tr('monitoring.monitoringView.protocolConnections', { protocol: 'UDP' }), metrics.udp_connection_count)
    field(tr('ai.toolPresentation.jinChengShu'), metrics.process_count)
    field(tr('ai.toolPresentation.yunXingTimeMiao'), metrics.uptime_seconds)
    field(tr('ai.toolPresentation.caiYangTime'), metrics.sampled_at)
    const load = record(metrics.load)
    for (const minutes of [1, 5, 15]) field(tr('ai.toolPresentation.fenZhongFuZai', { minutes }), load[`load${minutes}`])
    if (data.metrics === null) message(tr('ai.toolPresentation.zanWuMonitoringCaiYang'))
  }
  if (name === 'asset_docker_read') {
    field(tr('ai.toolPresentation.caiYangTime'), data.sampled_at)
    field(tr('ai.toolPresentation.shuJuShiXiao'), data.stale === true ? tr('ai.toolPresentation.yiExpiredHuoUnavailable') : data.stale === false ? tr('ai.toolPresentation.youXiao') : undefined)
    field(tr('ai.toolPresentation.yiQueryContainerShu'), data.known_count)
    const states: Record<string, string> = { running: tr('ai.toolPresentation.yunXingZhong'), exited: tr('ai.toolPresentation.yiTuiChu'), paused: tr('ai.toolPresentation.yiZanTing'), restarting: tr('ai.toolPresentation.zhongQiZhong'), created: tr('ai.toolPresentation.yiChuangJian'), dead: tr('ai.toolPresentation.yiTingZhi'), removing: tr('ai.toolPresentation.deleteZhong') }
    const health: Record<string, string> = { healthy: tr('ai.toolPresentation.zhengChang'), unhealthy: tr('ai.toolPresentation.yiChang'), starting: tr('ai.toolPresentation.jianChaZhong'), not_configured: tr('ai.toolPresentation.weiConfig') }
    if (Array.isArray(data.containers) && data.containers.length) {
      view.tables.push(statusTable(
        [tr('ai.toolPresentation.container'), tr('ai.toolPresentation.status'), tr('ai.toolPresentation.jianKangJianCha')],
        data.containers.map(value => {
          const item = record(value)
          return [cell(item.name), states[String(item.state)] ?? null, health[String(item.health)] ?? null]
        }),
      ))
    }
    const reasons: Record<string, string> = { agent_offline: tr('ai.toolPresentation.agentLiXian'), unsupported: tr('ai.toolPresentation.agentUnsupportedCiQueryQingShengJi'), socket_missing: tr('ai.toolPresentation.dockerSocketUnavailable'), permission_denied: tr('ai.toolPresentation.dockerSocketPermissionBuZu'), not_found: tr('ai.toolPresentation.weiZhaoDaoGaiContainer'), timeout: tr('ai.toolPresentation.queryTimeout'), busy: tr('ai.toolPresentation.queryBingFaYiMan'), unavailable: tr('ai.toolPresentation.dockerQueryUnavailable'), invalid_response: tr('ai.toolPresentation.dockerXiangYingWuXiao') }
    message(reasons[String(data.code)])
  }
  if (name === 'asset_smart_read' || name === 'asset_smart_history') {
    field(tr('ai.toolPresentation.laiYuan'), name === 'asset_smart_read' ? tr('ai.toolPresentation.huanCun') : tr('ai.toolPresentation.liShiJiLu'))
    field(tr('ai.toolPresentation.zuiJinJieShou'), data.received_at)
    field('Agent', data.agent_online === true ? tr('ai.toolPresentation.online') : data.agent_online === false ? tr('ai.toolPresentation.offline') : undefined)
    if (Array.isArray(data.items)) {
      field(tr('ai.toolPresentation.jiLuShu'), data.items.length)
      view.tables.push(statusTable(
        [tr('ai.toolPresentation.caiYangTime'), tr('ai.toolPresentation.shuJuShiXiao')],
        data.items.map(value => {
          const item = record(value)
          return [cell(item.sampled_at), item.stale === true ? tr('ai.toolPresentation.yiExpired') : item.stale === false ? tr('ai.toolPresentation.youXiao') : null]
        }),
      ))
    }
    if (data.code === 'device_not_found') message(tr('ai.toolPresentation.weiZhaoDaoGaiCiPanHuanCun'))
  }
  if (['asset_docker_read', 'asset_smart_read', 'asset_smart_history'].includes(name) && data.truncated === true) {
    message(tr('ai.toolPresentation.haiYouGengDuoResult'))
  }
  if (name === 'alert_get_context') {
    const event = record(data.event)
    const window = record(data.window)
    field(tr('ai.toolPresentation.asset'), event.host_name)
    field(tr('ai.toolPresentation.faShengTimeUtc'), event.occurred_at)
    field(tr('ai.toolPresentation.caiYangTimeUtc'), event.sampled_at)
    field(tr('ai.toolPresentation.chuangKouQiDianUtcHan'), window.start)
    field(tr('ai.toolPresentation.chuangKouZhongDianUtcBuHan'), window.end)
    const status: Record<string, string> = { no_samples: tr('ai.toolPresentation.gaiTimeChuangMeiYouAvailableYangBen'), outside_retention: tr('ai.toolPresentation.gaiTimeChuangYiChaoChuLiuFanWei') }
    message(status[String(data.history_status)])
    const smart = record(data.smart_history)
    if (Array.isArray(smart.items)) field(tr('ai.toolPresentation.ciPanLiShiJiLu'), smart.items.length)
    if (smart.next_cursor) message(tr('ai.toolPresentation.haiYouGengDuoCiPanLiShi'))
  }
  const history = name === 'alert_get_context' ? record(data.history) : data
  if (['get_asset_metric_history', 'alert_get_context'].includes(name ?? '') && history.values && typeof history.values === 'object') {
    const values = record(history.values)
    const labels = {
      cpu: metricLabels.cpu_percent, memory: tr('ai.toolPresentation.neiCun'), disk: tr('ai.toolPresentation.ciPan'), ...metricLabels,
      connections: tr('ai.toolPresentation.connectionShu'),
      tcp_connections: tr('monitoring.monitoringView.protocolConnections', { protocol: 'TCP' }),
      udp_connections: tr('monitoring.monitoringView.protocolConnections', { protocol: 'UDP' }),
      network_send_bps: tr('ai.toolPresentation.wangLuoFaSongBS'),
      network_receive_bps: tr('ai.toolPresentation.wangLuoJieShouBS'),
    }
    view.tables.push({
      columns: [tr('ai.toolPresentation.zhiBiao'), tr('ai.toolPresentation.pingJun'), tr('ai.toolPresentation.zuiDi'), tr('ai.toolPresentation.zuiGao'), tr('ai.toolPresentation.yangBenShu')],
      rows: Object.entries(labels).filter(([key]) => values[key] !== undefined).map(([key, label]) => {
        const value = record(values[key])
        return [label, cell(value.mean), cell(value.minimum), cell(value.maximum), cell(value.samples)]
      }),
    })
    message(history.note)
  }

  if (typeof data.transaction_state === 'string')
    field(tr('ai.toolPresentation.shiWuStatus'), transactionLabels[data.transaction_state])
  if (typeof data.isolation_level === 'string') {
    const isolation: Record<string, string> = {
      'read uncommitted': tr('ai.toolPresentation.duWeiSubmit'), 'read committed': tr('ai.toolPresentation.duYiSubmit'),
      'repeatable read': tr('ai.toolPresentation.keZhongFuDu'), serializable: tr('ai.toolPresentation.keChuanXingHua'),
    }
    field(tr('ai.toolPresentation.geLiJiBie'), isolation[data.isolation_level] || data.isolation_level)
  }
  if (data.read_only === true) field(tr('ai.toolPresentation.fangWenFangShi'), tr('ai.toolPresentation.zhiDu'))
  else if (data.read_only === false) field(tr('ai.toolPresentation.fangWenFangShi'), tr('ai.toolPresentation.duXie'))
  if (data.isolated === true) field(tr('ai.toolPresentation.queryConnection'), tr('ai.toolPresentation.duLiConnection'))
  // A workspace command ends its one-shot process, while the workspace stays available.
  if (session.transport !== 'workspace' && typeof session.state === 'string' && data.transaction_state === undefined) {
    const states: Record<string, string> = { opening: tr('ai.toolPresentation.ongoingJianLi'), active: tr('ai.toolPresentation.yiJianLi'), closed: tr('ai.toolPresentation.yiGuanBi'), lost: tr('ai.toolPresentation.connectionYiDuanKai') }
    field(tr('ai.toolPresentation.sessionStatus'), states[session.state])
  }
  if (typeof raw === 'string') message(raw)
  return view
}
