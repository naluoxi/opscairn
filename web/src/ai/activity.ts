import { tr, type MessageKey } from '@/i18n'
import { registrationActions } from './registration'
import { assetFileActions, workspaceActions } from './workspaceTools'

import type { AIExecutionProgress, AISegment, AIToolCall, AITurn } from '@/apis/ai'

export interface ActivitySegment extends Omit<AISegment, 'type'> {
  type: AISegment['type'] | 'thinking' | 'compacting'
  tools: AIToolCall[]
  sourceIndex: number
  publicThinking?: string
  summaryText?: string
  summaryIndex?: number
}

export const activitySummaryTitleLimit = 60

const toolNames: Record<string, string> = {
  asset_list: 'list_assets',
  list_assets_inventory: 'list_assets',
  list_background_executions: 'execution_list',
  asset_get_metrics: 'get_asset_metrics',
  asset_get_metric_history: 'get_asset_metric_history',
  database_list: 'list_databases',
  database_get_schema: 'get_database_schema',
  asset_list_execution_targets: 'list_execution_targets',
  execution_open_session: 'open_execution_session',
  execution_get_status: 'get_execution_status',
  execution_get_output: 'get_execution_output',
  execution_cancel: 'cancel_execution',
  database_begin_transaction: 'begin_transaction',
  database_commit_transaction: 'commit_transaction',
  database_rollback_transaction: 'rollback_transaction',
  execution_close_session: 'close_execution_session',
  asset_execute_shell: 'execute_shell',
  asset_read_file: 'read_file',
  asset_edit_file: 'edit_file',
  database_execute_sql: 'execute_sql',
  database_query_sql: 'query_sql',
  database_get_session_context: 'get_database_session_context',
}

export function canonicalToolName(name: string): string {
  return Object.prototype.hasOwnProperty.call(toolNames, name) ? toolNames[name]! : name
}

const toolActions: Record<string, [label: MessageKey, icon: string, completed?: MessageKey]> = {
  ...registrationActions,
  ...workspaceActions,
  ...assetFileActions,
  web_search: ['ai.aiActivity.searchWangYe', 'globe'],
  web_fetch: ['ai.aiActivity.readWangYe', 'globe'],
  list_execution_targets: ['ai.aiActivity.queryExecuteConnection', 'server'],
  open_execution_session: ['ai.aiActivity.jianLiExecuteSession', 'terminal'],
  execute_shell: ['ai.aiActivity.executeMingLing', 'terminal'],
  read_file: ['ai.aiActivity.readFile', 'file'],
  edit_file: ['ai.aiActivity.editFile', 'edit'],
  personal_copy_file: ['ai.aiActivity.copyFile', 'file'],
  personal_copy_list: ['ai.aiActivity.chaKanFileDirectory', 'folder'],
  asset_request_private_input: ['ai.private.title', 'key'],
  personal_request_access: ['ai.aiActivity.chooseGeRenSpaceFile', 'folder'],
  personal_read_file: ['ai.aiActivity.readSuoXuanFile', 'file'],
  memory_list: ['ai.aiActivity.queryMemory', 'search'],
  memory_read: ['ai.aiActivity.readMemory', 'archive'],
  memory_save: ['ai.aiActivity.saveMemory', 'archive'],
  memory_delete: ['ai.aiActivity.deleteMemory', 'trash'],
  asset_docker_read: ['ai.aiActivity.queryContainerStatus', 'server'],
  asset_smart_read: ['ai.aiActivity.readCiPanHuanCun', 'server'],
  asset_smart_history: ['ai.aiActivity.readCiPanLiShi', 'history'],
  alert_get_context: ['ai.aiActivity.readAlertShangXiaWen', 'warning'],
  execute_sql: ['ai.aiActivity.executeSql', 'database'],
  query_sql: ['ai.aiActivity.zhiDuQuerySql', 'database'],
  get_database_session_context: ['ai.aiActivity.readShiWuShangXiaWen', 'database'],
  begin_transaction: ['ai.aiActivity.kaiShiShiWu', 'database'],
  commit_transaction: ['ai.aiActivity.submitShiWu', 'database'],
  rollback_transaction: ['ai.aiActivity.huiGunShiWu', 'database'],
  close_execution_session: ['ai.aiActivity.guanBiSession', 'disconnect'],
  execution_list: ['ai.aiActivity.listBackground', 'history'],
  get_execution_status: ['ai.aiActivity.heDuiYuanExecuteResult', 'search'],
  get_execution_output: ['ai.aiActivity.readExecuteOutput', 'terminal'],
  cancel_execution: ['ai.aiActivity.tingZhiExecute', 'pause'],
  list_assets: ['ai.aiActivity.queryAsset', 'server'],
  get_asset_metrics: ['ai.aiActivity.readZuiXinZhiBiao', 'chart'],
  get_asset_metric_history: ['ai.aiActivity.readLiShiZhiBiao', 'chart'],
  list_databases: ['ai.aiActivity.queryDatabase', 'database'],
  get_database_schema: ['ai.aiActivity.readDatabaseJieGou', 'database'],
}

export function toolAction(canonicalName: string) {
  return Object.prototype.hasOwnProperty.call(toolActions, canonicalName) ? toolActions[canonicalName] : undefined
}

export function isShellCommand(name: string) {
  return name === 'execute_shell' || name === 'workspace_execute_shell'
}

export function isShellOutput(name: string) {
  return isShellCommand(name) || ['get_execution_output', 'get_execution_status', 'cancel_execution'].includes(name)
}

const toolStates: Record<string, string> = {
  get running() { return tr('ai.activity.processing') },
  get completed() { return tr('ai.activity.completed') },
  get failed() { return tr('ai.activity.failed') },
  get interrupted() { return tr('ai.activity.yiZhongDuan') },
  get cancelled() { return tr('ai.activity.cancelled') },
  get unknown() { return tr('common.status.unknown') },
  get denied() { return tr('ai.activity.yiJuJue') },
  get stopping() { return tr('ai.activity.stopping') },
  get stillRunning() { return tr('ai.activity.stillRunning') },
  get executing() { return tr('ai.activity.executing') },
  get background() { return tr('ai.activity.yiZhuanRuHouTai') },
}

export function toolStateLabel(code: string): string {
  return toolStates[code] ?? code
}

export function toolStateCode(tool: AIToolCall, progress?: AIExecutionProgress): string {
  if (progress && progress.status !== 'running') return progress.status
  const data = progress?.result ?? tool.result
  if (data && typeof data === 'object') {
    const result = data as Record<string, unknown>
    if (result.denied === true) return 'denied'
    if (result.code === 'outcome_unknown') return 'unknown'
    if (result.execution_id || progress) {
      if (result.status === 'unknown') return 'unknown'
      if (progress?.status === 'running' || result.running === true || result.status === 'running') {
        if (result.cancel_requested === true) return 'stopping'
        if (!isShellCommand(canonicalToolName(tool.name))) return 'stillRunning'
        return tool.status === 'running' ? 'executing' : 'background'
      }
      if (typeof result.status === 'string' && Object.prototype.hasOwnProperty.call(toolStates, result.status)) return result.status
    }
  }
  return tool.status
}

export function toolState(tool: AIToolCall, progress?: AIExecutionProgress): string {
  return toolStateLabel(toolStateCode(tool, progress))
}

export function activitySegments(turn: AITurn): ActivitySegment[] {
  const parts: AISegment[] = turn.segments?.length
    ? turn.segments
    : [
        ...(turn.tools ?? []).map((tool) => ({
          type: 'tool' as const,
          tool_id: tool.id,
        })),
        ...(turn.output ? [{ type: 'text' as const, text: turn.output }] : []),
      ]
  const remainingTools = new Map(turn.tools?.map(tool => [tool.id, tool]))
  const groups: ActivitySegment[] = []
  let groupStart = 0
  let toolGroup: ActivitySegment | undefined
  for (const [sourceIndex, part] of parts.entries()) {
    if (part.type === 'reasoning' || part.type === 'web_sources') continue
    if (part.type === 'tool') {
      const tool = part.tool_id && remainingTools.get(part.tool_id)
      if (!tool) continue
      remainingTools.delete(tool.id)
      if (!toolGroup) {
        toolGroup = { ...part, sourceIndex: groupStart, tools: [] }
        groups.push(toolGroup)
      }
      toolGroup.tools.push(tool)
    } else {
      toolGroup = undefined
      groupStart = sourceIndex + 1
      groups.push({ ...part, sourceIndex, tools: [] })
    }
  }
  if (turn.status === 'running' && !['stopped', 'completed', 'failed'].includes(turn.phase ?? '')) {
    if (turn.compacting) {
      groups.push({ type: 'compacting', sourceIndex: parts.length, tools: [] })
      return groups
    }
    const publicThinking = !turn.phase || turn.phase === 'reasoning' ? turn.public_thinking : undefined
    const summary = currentSummary(parts, groupStart)
    if (toolGroup) {
      Object.assign(toolGroup, summary, { publicThinking })
    } else if (publicThinking || summary) {
      groups.push({ type: publicThinking ? 'thinking' : 'reasoning', sourceIndex: groupStart, tools: [], publicThinking, ...summary })
    }
  } else if (turn.status === 'completed' && turn.usage?.compacted && !parts.some(part => part.type === 'compacted')) {
    // Older turns recorded compaction without its position. Keep the final reply last.
    const last = groups.length - 1
    groups.splice(groups[last]?.type === 'text' ? last : groups.length, 0, {
      type: 'compacted', sourceIndex: parts.length, tools: [],
    })
  }
  return groups
}

export function turnTimeline(turn: AITurn, segments = activitySegments(turn)) {
  const last = segments[segments.length - 1]
  const reply = last?.type === 'text' ? last : undefined
  const process = reply ? segments.slice(0, -1) : segments
  return { process, reply, foldable: turn.status === 'completed' && process.length > 0 }
}

// Keep a completed short summary while a new part is still streaming.
function currentSummary(parts: AISegment[], groupStart: number) {
  let latest: Pick<ActivitySegment, 'summaryIndex' | 'summaryText'> | undefined
  let titled: typeof latest
  for (let summaryIndex = parts.length - 1; summaryIndex >= groupStart; summaryIndex--) {
    const part = parts[summaryIndex]!
    if (part.type !== 'reasoning' || (part.summary_state !== 'streaming' && part.summary_state !== 'done')) continue
    const summaryText = publicSummaryText(part.text)
    if (!summaryText) continue
    const summary = { summaryIndex, summaryText }
    latest ??= summary
    const title = summaryText.split(/\r?\n/, 1)[0]!
    if (Array.from(title).length > activitySummaryTitleLimit) continue
    if (title === summaryText && part.summary_state === 'done') return summary
    if (!titled && title !== summaryText) {
      const sourceTitle = part.text?.trimStart().split(/\r?\n/, 1)[0]?.trim() ?? ''
      if (/^(?:#{1,6}[ \t]+|\*\*.+\*\*$)/.test(sourceTitle)) {
        titled = { summaryIndex, summaryText: title }
      }
    }
  }
  return titled ?? latest
}

export function publicSummaryText(text?: string): string {
  return (text ?? '')
    .replace(/^[ \t]*#{1,6}(?:[ \t]+|$)/gm, '')
    .replace(/\*\*/g, '')
    .replace(/^[ \t]*\*[ \t]*$/gm, '')
    .trim()
}

export function isPublicSummaryState(state: AISegment['summary_state']): boolean {
  return state === 'streaming' || state === 'done' || state === 'partial'
}

export function turnDuration(turn: AITurn): string {
  if (!turn.finished_at) return ''
  const started = Date.parse(turn.created_at)
  const finished = Date.parse(turn.finished_at)
  return formatActivityDuration(finished - started)
}

export function formatActivityDuration(milliseconds?: number): string {
  if (milliseconds === undefined || !Number.isFinite(milliseconds) || milliseconds < 0) return ''
  const seconds = Math.floor(milliseconds / 1000)
  if (seconds < 60) return tr('ai.activity.miao', { seconds })
  return tr('ai.activity.fenZhongMiao', { minutes: Math.floor(seconds / 60), seconds: String(seconds % 60).padStart(2, '0') })
}

export function tokenRate(turn: AITurn): string {
  const usage = turn.usage
  if (
    !usage.reported ||
    !(Number(usage.model_duration_ms) > 0) ||
    (usage.reported_requests ?? 1) < (usage.model_requests ?? 1)
  )
    return ''
  return (
    (usage.output_tokens * 1000) /
    Number(usage.model_duration_ms)
  ).toFixed(1)
}

export function finishLiveReasoning(segments: AISegment[], now = Date.now()) {
  const last = segments[segments.length - 1]
  if (last?.type === 'reasoning' && last.started_at_ms && !last.duration_ms) {
    last.duration_ms = Math.max(1, now - Number(last.started_at_ms))
  }
}

// Resolve labels only from results already authorized for this conversation.
export function toolResourceNames(turns: AITurn[]): Record<string, string> {
  const names: Record<string, string> = {}
  for (const turn of turns) {
    for (const tool of turn.tools ?? []) {
      if (!tool.result || typeof tool.result !== 'object') continue
      const result = tool.result as Record<string, unknown>
      const session = result.session as Record<string, unknown> | undefined
      if (session && typeof session.id === 'string' && typeof session.name === 'string')
        names[`session:${session.id}`] = session.name
      if (typeof result.execution_id === 'string' && session && typeof session.name === 'string')
        names[`execution:${result.execution_id}`] = session.name
      if (
        typeof result.name === 'string' &&
        typeof result.host_id === 'string'
      ) {
        names[`host:${result.host_id}`] = result.name
      }
      const kind =
        canonicalToolName(tool.name) === 'list_assets'
          ? 'host'
          : canonicalToolName(tool.name) === 'list_databases'
            ? 'database'
            : ''
      if (!kind || !Array.isArray(result.items)) continue
      for (const item of result.items) {
        if (
          item &&
          typeof item.id === 'string' &&
          typeof item.name === 'string'
        ) {
          names[`${kind}:${item.id}`] = item.name
        }
      }
    }
  }
  return names
}

export function toolSummary(
  tool: AIToolCall,
  names: Record<string, string>,
): string {
  const args = tool.arguments
  const name = canonicalToolName(tool.name)
  const parts: string[] = []
  if (name === 'alert_get_context' && typeof args.event_id === 'string')
    parts.push(tr('ai.activity.shiJian', { eventId: args.event_id }))
  if (args.session_id && names[`session:${args.session_id}`])
    parts.push(names[`session:${args.session_id}`])
  if (args.execution_id && names[`execution:${args.execution_id}`])
    parts.push(names[`execution:${args.execution_id}`])
  const hostId = args.host_id ?? args.asset_id
  if (hostId && names[`host:${hostId}`])
    parts.push(names[`host:${hostId}`])
  if (args.database_id && names[`database:${args.database_id}`])
    parts.push(names[`database:${args.database_id}`])
  const minutes = args.minutes ?? args.last_minutes
  if (typeof minutes === 'number') parts.push(tr('ai.activity.jinFenZhong', { minutes }))
  for (const key of ['schema', 'table']) {
    if (typeof args[key] === 'string' && args[key])
      parts.push(String(args[key]))
  }
  const description = typeof args.description === 'string' ? args.description.trim() : ''
  if (description) parts.push(description)
  else if (isShellCommand(name) && typeof args.command === 'string')
    parts.push(args.command)
  else if ((name === 'execute_sql' || name === 'query_sql') && typeof args.sql === 'string')
    parts.push(args.sql)
  else if (name === 'workspace_search' && typeof args.query === 'string')
    parts.push(args.query)
  else if ((name === 'read_file' || name === 'edit_file' || name === 'asset_import_file' || name === 'asset_export_file' || name?.startsWith('workspace_')) && typeof args.path === 'string')
    parts.push(args.path)
  else if (name?.startsWith('memory_')) {
    const kinds: Record<string, string> = { machine: tr('ai.activity.machineMemory'), personal: tr('ai.activity.personalMemory'), environment: tr('ai.activity.environmentMemory') }
    if (typeof args.kind === 'string' && kinds[args.kind]) parts.push(kinds[args.kind]!)
    if (typeof args.query === 'string' && args.query.trim()) parts.push(args.query)
  }
  return parts.join(' · ')
}
