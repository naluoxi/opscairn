import { tr } from '@/i18n'
import { isAgentUpdating } from '@/utils/forms'

import { ref } from 'vue'
import { databaseApi, type DatabaseExecution, type SQLPlan, type SQLResult } from '@/apis/databases'
import type { useDatabaseTransaction } from '@/databaseTransaction'

type Transaction = ReturnType<typeof useDatabaseTransaction>

// The backend parser owns delimiter boundaries. A suffix in a line comment,
// quoted identifier or literal is never evidence of a statement delimiter.
export function appendSQLPlanStep(sql: string, previous: SQLPlan['steps'][number], next: SQLPlan['steps'][number]) {
  return sql + (previous.join_with_next ?? ';\n') + next.sql
}
interface Entry {
  index: number
  executionId?: string
  control?: SQLResult
}
interface ScriptState {
  id: string
  started: string
  finished?: string
  stopped?: string
  entries: Entry[]
}

// Only references and control outcomes survive a refresh, never a SQL draft.
// Each ordinary segment is sealed/authorized by the backend independently.
export function useDatabaseSQLScript(
  key: string,
  connectionId: string,
  transaction: Transaction,
  show: (execution: DatabaseExecution) => void,
  confirmWrite: (execution: DatabaseExecution, sql: string) => Promise<boolean>,
) {
  const busy = ref(false)
  const state = ref<ScriptState>()
  const cache = new Map<string, DatabaseExecution>()
  let cancelled = false
  let disposed = false
  let currentId: string | undefined
  let statusTimer: ReturnType<typeof setTimeout> | undefined
  let spentMS = 0
  let spentRows = 0
  let spentBytes = 0
  const encoder = new TextEncoder()

  function save() {
    if (!state.value) return
    const entries = state.value.entries.map((entry) => ({
      ...entry,
      control: entry.control ? { ...entry.control, statement_sql: undefined } : undefined,
    }))
    sessionStorage.setItem(key, JSON.stringify({ ...state.value, entries }))
  }

  function bounded(execution: DatabaseExecution) {
    const root = execution.result
    if (!root) return execution
    for (const part of root.result_sets ?? [root]) {
      const rows = [] as SQLResult['rows']
      for (const row of part.rows ?? []) {
        const bytes = encoder.encode(JSON.stringify(row)).length
        if (spentRows >= 500 || spentBytes + bytes > 2 * 1024 * 1024) {
          part.truncated = true
          break
        }
        rows.push(row)
        spentRows++
        spentBytes += bytes
      }
      part.rows = rows
      if (part.column_comments) {
        const bytes = encoder.encode(JSON.stringify(part.column_comments)).length
        if (spentBytes + bytes <= 2 * 1024 * 1024) spentBytes += bytes
        else {
          part.column_comments = undefined
          part.truncated = true
        }
      }
    }
    return execution
  }

  function render() {
    const script = state.value
    if (!script) return
    const parts: SQLResult[] = []
    let unknown = false
    let inFlight = false
    let statementCount = 0
    let elapsedMS = 0
    let updated = 0n
    for (const entry of script.entries) {
      const execution = entry.executionId ? cache.get(entry.executionId) : undefined
      unknown ||= (!!entry.executionId && !execution) || execution?.status === 'unknown' || execution?.status === 'expired'
      inFlight ||= execution?.status === 'running'
      const root = entry.control ?? execution?.result
      if (root) {
        statementCount += entry.control ? 1 : (root.statement_count ?? root.result_sets?.length ?? 1)
        elapsedMS += root.elapsed_ms
        const count = root.updated_rows ?? String((root.result_sets ?? [root]).reduce((total, part) =>
          /^(INSERT|UPDATE|DELETE|MERGE)\b/.test(part.command_tag ?? '') ? total + BigInt(part.affected) : total, 0n))
        updated += BigInt(count)
      }
      for (const [offset, part] of (root?.result_sets ?? (root ? [root] : [])).entries()) {
        parts.push({ ...part, statement_index: entry.index + offset })
      }
    }
    const error = parts.find((part) => part.error_message)
    const last = parts[parts.length - 1]
    const latestTransaction = [...parts].reverse().find((part) => part.transaction_id)
    show({
      id: script.id,
      connection_id: connectionId,
      requires_confirmation: false,
      digest: '',
      expires_at: '',
      status: busy.value || inFlight ? 'running' : error || unknown ? 'unknown' : script.stopped ? 'expired' : 'succeeded',
      result: {
        columns: [], rows: [], affected: '0',
        message: script.stopped ?? '',
        elapsed_ms: elapsedMS,
        started_at: script.started, finished_at: script.finished,
        statement_count: statementCount, updated_rows: String(updated),
        truncated: parts.some((part) => part.truncated),
        result_sets: parts,
        transaction_id: latestTransaction?.transaction_id,
        transaction_state: latestTransaction?.transaction_state ?? last?.transaction_state,
        error_message: error?.error_message,
      },
    })
  }

  async function refresh() {
    if (!state.value || busy.value) return
    const script = state.value
    cache.clear()
    spentRows = 0
    spentBytes = 0
    for (const entry of script.entries) {
      if (entry.executionId) {
        let snapshot: DatabaseExecution
        try {
          snapshot = await databaseApi.status(entry.executionId)
        } catch {
          if (disposed || state.value !== script) return
          // Preserve the execution reference for the user's next status check.
          if (currentId === entry.executionId) currentId = undefined
          continue
        }
        if (disposed || state.value !== script) return
        const execution = bounded(snapshot)
        cache.set(entry.executionId, execution)
        if (execution.status === 'running') currentId = entry.executionId
        else if (currentId === entry.executionId) currentId = undefined
      }
    }
    render()
    if (currentId && !disposed) {
      statusTimer = setTimeout(() => { void refresh() }, 1000)
    }
  }

  async function runSQL(sql: string, index: number, pin?: string) {
    if (spentMS >= 30000) {
      state.value!.stopped = tr('database.databaseSQLScript.jiaoBenYiDaDao30JuWeiExecute')
      return false
    }
    const prepared = await databaseApi.prepare(connectionId, sql, pin, Math.max(1, 30000 - spentMS))
    if (prepared.requires_confirmation && !await confirmWrite(prepared, sql)) {
      state.value!.stopped = tr('database.databaseSQLScript.yiCancelSqlConfirmHouXuJuWeiExecute')
      return false
    }
    if (cancelled || disposed) return false
    const entry = { executionId: prepared.id, index }
    state.value!.entries.push(entry)
    currentId = prepared.id
    save()
    // Confirmation is never retried, including after a lost HTTP response.
    try {
      await databaseApi.confirm(prepared)
    } catch (cause) {
      if (isAgentUpdating(cause)) {
        cache.set(prepared.id, prepared)
        currentId = undefined
        state.value!.stopped = tr('common.forms.agentUpdating')
        return false
      }
      // Resolve this exact execution ID below instead of dispatching again.
    }
    let execution = await databaseApi.status(prepared.id)
    while (execution.status === 'running' && !disposed) {
      cache.set(prepared.id, { ...execution, result: undefined })
      render()
      await new Promise((resolve) => setTimeout(resolve, 500))
      execution = await databaseApi.status(prepared.id)
    }
    if (execution.result?.error_code === 'agent_updating') state.value!.stopped = tr('common.forms.agentUpdating')
    spentMS += execution.result?.elapsed_ms ?? 0
    cache.set(prepared.id, bounded(execution))
    currentId = undefined
    await transaction.refresh()
    render()
    return execution.status === 'succeeded' && !cancelled && !disposed
  }

  async function run(plan: SQLPlan) {
    if (busy.value) return
    state.value = { id: `script-${Date.now()}`, started: new Date().toISOString(), entries: [] }
    cache.clear()
    spentRows = 0
    spentBytes = 0
    busy.value = true
    spentMS = 0
    cancelled = false
    render()
    save()
    try {
      for (let index = 0; index < plan.steps.length; index++) {
        if (cancelled || disposed) break
        const step = plan.steps[index]!
        if (step.kind === 'unsupported') {
          state.value.stopped = step.message
          break
        }
        if (step.kind === 'begin') {
          if (!await transaction.beginSQL()) {
            state.value.stopped = tr('database.databaseSQLScript.currentShiWuCannotKaiShiJuWeiExecute')
            break
          }
          if (!await runSQL(step.sql, index + 1, transaction.transaction.value!.id)) break
        } else if (step.kind === 'commit' || step.kind === 'rollback') {
          const commit = step.kind === 'commit'
          if (transaction.live.value) {
            const pin = transaction.transaction.value!
            const failedCommit = commit && pin.state === 'failed'
            if (!await transaction.end(commit && !failedCommit, failedCommit)) {
              state.value.stopped = tr('database.databaseSQLScript.shiWuJieShuWeiDeDongZhongShi')
              break
            }
            state.value.entries.push({ index: index + 1, control: {
              columns: [], rows: [], affected: '0', truncated: false,
              command_tag: transaction.transaction.value?.state === 'rolled_back' ? 'ROLLBACK' : 'COMMIT',
              statement_sql: step.sql,
              elapsed_ms: transaction.transaction.value?.elapsed_ms ?? 0,
              message: transaction.transaction.value?.message ?? '',
              transaction_id: pin.id,
              transaction_state: ['commit_acknowledged', 'rollback_acknowledged'].includes(transaction.transaction.value?.outcome ?? '')
                ? transaction.transaction.value?.outcome : transaction.transaction.value?.state,
              started_at: transaction.transaction.value?.started_at,
              finished_at: transaction.transaction.value?.finished_at,
            } })
            save()
            render()
          } else {
            if (transaction.transaction.value?.state === 'unknown') {
              state.value.stopped = tr('database.databaseSQLScript.yuanShiWuResultUnknownWeiShiDatabaseStatus')
              break
            }
            if (!await transaction.confirmEmptyEnd(commit)) {
              state.value.stopped = tr('database.databaseSQLScript.yiCancelShiWuKongZhiJuWeiExecute')
              break
            }
            if (!await runSQL(step.sql, index + 1)) break
          }
        } else {
          let sql = step.sql
          const first = index
          while (plan.steps[index + 1]?.kind === 'sql') {
            sql = appendSQLPlanStep(sql, plan.steps[index]!, plan.steps[index + 1]!)
            index++
          }
          const pin = await transaction.executionTransaction()
          if (pin === null) {
            state.value.stopped = tr('database.databaseSQLScript.currentShiWuConnectionUnavailableHouJuWeiExecute')
            break
          }
          if (!await runSQL(sql, first + 1, pin)) break
        }
      }
      if (cancelled) state.value.stopped = tr('database.databaseSQLScript.yiRequestTingZhiJiaoBenJuWeiExecute')
    } catch (cause) {
      if (currentId) cache.delete(currentId)
      state.value.stopped = isAgentUpdating(cause)
        ? tr('common.forms.agentUpdating')
        : tr('database.databaseSQLScript.jiaoBenYiTingZhiQingDongZhongShi')
    } finally {
      state.value.finished = new Date().toISOString()
      busy.value = false
      save()
      render()
    }
  }

  async function cancel() {
    cancelled = true
    if (currentId) await databaseApi.cancel(currentId)
  }

  async function restore() {
    const saved = sessionStorage.getItem(key)
    if (!saved) return false
    try {
      state.value = JSON.parse(saved)
      if (!state.value?.finished) {
        state.value!.stopped = tr('database.databaseSQLScript.yeMianYiAgainOpenWeiYuJiaoBen')
        state.value!.finished = new Date().toISOString()
        save()
      }
      await refresh()
      return true
    } catch {
      sessionStorage.removeItem(key)
      state.value = undefined
      return false
    }
  }

  function clear() {
    if (statusTimer) clearTimeout(statusTimer)
    currentId = undefined
    state.value = undefined
    cache.clear()
    sessionStorage.removeItem(key)
  }
  function dispose() {
    disposed = true
    cancelled = true
    if (statusTimer) clearTimeout(statusTimer)
    if (currentId && !transaction.manual.value) void databaseApi.cancel(currentId).catch(() => {})
  }
  return { busy, state, run, refresh, restore, clear, cancel, dispose }
}
