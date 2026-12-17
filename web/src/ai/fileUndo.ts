import { tr } from '@/i18n'

import type { AIFileChange, FileUndoView } from '@/apis/ai'

export interface FileUndoState {
  operation?: FileUndoView
  requestID?: string
  submitting: boolean
  querying: boolean
  uncertain: boolean
  error: string
}

interface UndoAPI {
  startFileUndo(conversation: string, source: string, request: string, signal?: AbortSignal): Promise<FileUndoView>
  fileUndo(conversation: string, id: string, signal?: AbortSignal): Promise<FileUndoView>
  fileUndoRequest(conversation: string, request: string, signal?: AbortSignal): Promise<FileUndoView>
}

interface UndoStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

interface Entry {
  state: FileUndoState
  timer?: ReturnType<typeof setTimeout>
  request?: AbortController
  revision: number
  seen: Set<string>
  recoverSource?: boolean
}

export function fileUndoPending(operation?: FileUndoView) {
  return operation?.status === 'prepared' || operation?.status === 'running'
}

export function fileUndoMessage(code?: string) {
  const messages: Record<string, string> = {
    file_conflict: tr('ai.fileUndo.fileYiBianHuaCannotCheBenLunEdit'),
    file_version_conflict: tr('ai.fileUndo.fileYiBianHuaCannotCheBenLunEdit'),
    file_undo_conflict: tr('ai.fileUndo.fileYiBianHuaCannotCheBenLunEdit'),
    file_undo_file_changed: tr('ai.fileUndo.fileYiBianHuaCannotCheBenLunEdit'),
    file_changed: tr('ai.fileUndo.fileYiBianHuaCannotCheBenLunEdit'),
    file_undo_chain_broken: tr('ai.fileUndo.editJiLuBuLianXuBenLunEdit'),
    file_undo_not_latest: tr('ai.fileUndo.yiYouHouXuEditCannotBenLunEdit'),
    file_undo_unavailable: tr('ai.fileUndo.zheXiangEditCannotAnQuanCheXiao'),
    file_undo_unsupported: tr('ai.fileUndo.zheTiaoEditJiLuUnsupportedCheXiao'),
    file_undo_already_started: tr('ai.fileUndo.yiYouCheXiaoRequestQingQueryYuanResult'),
    file_undo_agent_changed: tr('ai.fileUndo.muBiaoAgentYiBianHuaCannotCheXiao'),
    file_undo_session_unavailable: tr('ai.fileUndo.currentCannotJianLiCheXiaoSession'),
    file_undo_read_failed: tr('ai.fileUndo.cannotReadCurrentFileWeiExecuteCheXiao'),
    execution_unsupported: tr('ai.fileUndo.currentMuBiaoUnsupportedFileCheXiao'),
    execution_previous_unresolved: tr('ai.fileUndo.ciQianActionResultDaiConfirmNengCheXiao'),
    agent_updating: tr('common.forms.agentUpdating'),
    agent_unavailable: tr('ai.fileUndo.agentCurrentUnavailable'),
    agent_offline: tr('ai.fileUndo.agentCurrentLiXian'),
    access_denied: tr('ai.fileUndo.yiWuQuanFangWenCiZiYuan'),
    context_revoked: tr('ai.fileUndo.ziYuanFangWenPermissionYiBianHua'),
    not_found: tr('ai.fileUndo.editJiLuYiUnavailable'),
  }
  return messages[code ?? ''] ?? tr('ai.fileUndo.cheXiaoWeiWanChengQingMuBiaoStatus')
}

function errorResponse(cause: unknown) {
  return (cause as { response?: { status?: number; data?: { code?: string } } })?.response
}

// The request ID survives a lost POST reply. Recovery only reads that request;
// it never silently starts a second filesystem mutation.
export function createFileUndoController(options: {
  api: UndoAPI
  changed(source: string, state: FileUndoState | undefined): void
  denied(cause: unknown, conversation: string): void
  recover?(conversation: string, source: string, signal?: AbortSignal): Promise<FileUndoView | undefined>
  active?(): boolean
  storage?: UndoStorage
  uuid?: () => string
}) {
  const entries = new Map<string, Entry>()
  let actor = ''
  let conversation = ''
  let generation = 0
  let disposed = false

  function storageKey(source: string) {
    return `opscairn:file-undo:${actor}:${conversation}:${source}`
  }

  function savedRequest(source: string) {
    try {
      const value = options.storage?.getItem(storageKey(source))
      return value && /^[0-9a-f-]{36}$/i.test(value) ? value : undefined
    } catch {
      return undefined
    }
  }

  function remember(source: string, requestID?: string) {
    try {
      if (requestID) options.storage?.setItem(storageKey(source), requestID)
      else options.storage?.removeItem(storageKey(source))
    } catch {
      // Server projections still restore admitted requests when storage is unavailable.
    }
  }

  function publish(source: string, entry: Entry) {
    options.changed(source, { ...entry.state })
  }

  function entryFor(source: string) {
    let entry = entries.get(source)
    if (!entry) {
      entry = {
        state: { submitting: false, querying: false, uncertain: false, error: '' },
        revision: 0,
        seen: new Set(),
      }
      entries.set(source, entry)
    }
    return entry
  }

  function schedule(source: string, entry: Entry) {
    clearTimeout(entry.timer)
    if (permitted() && fileUndoPending(entry.state.operation)) {
      entry.timer = setTimeout(() => { void query(source) }, 1000)
    }
  }

  function accept(source: string, entry: Entry, operation: FileUndoView) {
    if (operation.source_operation_id !== source || !operation.id || !operation.request_id ||
      !['prepared', 'running', 'completed', 'failed', 'unknown', 'cancelled'].includes(operation.status)) {
      throw new Error('Undo response mismatch')
    }
    entry.seen.add(operation.id)
    entry.state.operation = operation
    entry.recoverSource = false
    entry.state.requestID = operation.request_id
    entry.state.uncertain = false
    entry.state.error = ''
    remember(source, operation.request_id)
    schedule(source, entry)
  }

  function clear() {
    generation++
    for (const [source, entry] of entries) {
      clearTimeout(entry.timer)
      entry.request?.abort()
      options.changed(source, undefined)
    }
    entries.clear()
  }

  function scope(actorID?: string, conversationID?: string) {
    if (actor === (actorID ?? '') && conversation === (conversationID ?? '')) return
    clear()
    actor = actorID ?? ''
    conversation = conversationID ?? ''
  }

  function synchronize(changes: AIFileChange[]) {
    const sources = new Set(changes.map(change => change.operation_id))
    for (const [source, entry] of entries) {
      if (sources.has(source)) continue
      clearTimeout(entry.timer)
      entry.request?.abort()
      entries.delete(source)
      options.changed(source, undefined)
    }
    for (const change of changes) {
      const entry = entryFor(change.operation_id)
      const incoming = change.undo
      const current = entry.state.operation
      const differentUncertainRequest = !entry.recoverSource && entry.state.uncertain && entry.state.requestID &&
        incoming?.request_id !== entry.state.requestID
      if (incoming && !entry.state.submitting && !entry.state.querying && !differentUncertainRequest) {
        const oldKnown = current && !fileUndoPending(current) && current.status !== 'unknown'
        const stale = current?.id === incoming.id && oldKnown &&
          (fileUndoPending(incoming) || incoming.status === 'unknown')
        if (!stale && (!current || current.id === incoming.id || !entry.seen.has(incoming.id))) {
          accept(change.operation_id, entry, {
            ...incoming,
            file_diff: incoming.file_diff ?? (incoming.id === current?.id ? current.file_diff : undefined),
          })
        }
      } else if (!current && !entry.state.requestID && permitted()) {
        entry.state.requestID = savedRequest(change.operation_id)
        if (entry.state.requestID) {
          entry.state.uncertain = true
          void query(change.operation_id)
        }
      }
      publish(change.operation_id, entry)
    }
  }

  function permitted() {
    return !disposed && !!actor && !!conversation && (options.active?.() ?? true)
  }

  function valid(source: string, entry: Entry, version: number, revision: number) {
    return !disposed && generation === version && entries.get(source) === entry && entry.revision === revision
  }

  function sessionExpired(cause: unknown) {
    const response = errorResponse(cause)
    if (response?.status === 401) {
      clear()
      options.denied(cause, conversation)
      return true
    }
    return false
  }

  async function start(source: string) {
    if (!permitted()) return
    const entry = entryFor(source)
    if (entry.state.submitting || entry.state.querying || entry.state.uncertain ||
      fileUndoPending(entry.state.operation) || entry.state.operation?.status === 'completed' ||
      entry.state.operation?.status === 'unknown') return
    clearTimeout(entry.timer)
    const version = generation
    const revision = ++entry.revision
    const request = new AbortController()
    entry.request = request
    entry.state.requestID = (options.uuid ?? (() => crypto.randomUUID()))()
    entry.state.operation = undefined
    remember(source, entry.state.requestID)
    entry.state.submitting = true
    entry.state.error = ''
    publish(source, entry)
    try {
      const operation = await options.api.startFileUndo(conversation, source, entry.state.requestID, request.signal)
      if (!valid(source, entry, version, revision)) return
      if (operation.request_id !== entry.state.requestID) throw new Error('Undo request mismatch')
      accept(source, entry, operation)
    } catch (cause) {
      if (!valid(source, entry, version, revision) || sessionExpired(cause)) return
      const response = errorResponse(cause)
      if (response?.data?.code === 'file_undo_already_started' && options.recover) {
        entry.recoverSource = true
        entry.state.uncertain = true
        try {
          const operation = await options.recover(conversation, source, request.signal)
          if (!valid(source, entry, version, revision)) return
          if (operation) accept(source, entry, operation)
          else entry.state.error = tr('ai.fileUndo.yiYouCheXiaoRequestQingSessionChaKan')
        } catch (lookupCause) {
          if (!valid(source, entry, version, revision) || sessionExpired(lookupCause)) return
          const response = errorResponse(lookupCause)
          entry.state.error = response?.status === 403
            ? fileUndoMessage(response.data?.code) : tr('ai.fileUndo.yiYouCheXiaoRequestZanCannotQueryResult')
        }
      } else if (response?.data?.code === 'agent_updating' || (response?.status && response.status >= 400 && response.status < 500)) {
        entry.state.error = fileUndoMessage(response.data?.code)
        entry.state.requestID = undefined
        remember(source)
      } else {
        entry.state.uncertain = true
      }
    } finally {
      if (valid(source, entry, version, revision)) {
        entry.state.submitting = false
        entry.request = undefined
        publish(source, entry)
      }
    }
  }

  async function query(source: string) {
    if (!permitted()) return
    const entry = entryFor(source)
    if (entry.state.submitting || entry.state.querying || !entry.state.operation && !entry.state.requestID && !entry.recoverSource) return
    clearTimeout(entry.timer)
    const version = generation
    const revision = ++entry.revision
    const request = new AbortController()
    entry.request = request
    entry.state.querying = true
    entry.state.error = ''
    publish(source, entry)
    try {
      const recoveringSource = entry.recoverSource
      const operationID = entry.state.operation?.id
      const requestID = entry.state.requestID
      const operation = entry.recoverSource && options.recover
        ? await options.recover(conversation, source, request.signal)
        : entry.state.operation
          ? await options.api.fileUndo(conversation, entry.state.operation.id, request.signal)
          : await options.api.fileUndoRequest(conversation, entry.state.requestID!, request.signal)
      if (!valid(source, entry, version, revision)) return
      if (operation && !recoveringSource &&
        (operationID && operation.id !== operationID || requestID && operation.request_id !== requestID)) {
        throw new Error('Undo lookup mismatch')
      }
      if (operation) accept(source, entry, operation)
      else entry.state.error = tr('ai.fileUndo.yiYouCheXiaoRequestQingShaoHouQuery')
    } catch (cause) {
      if (!valid(source, entry, version, revision)) return
      const response = errorResponse(cause)
      // A missing request does not prove that the lost POST cannot still commit.
      if (!entry.state.operation && response?.status === 404) {
        entry.state.error = tr('ai.fileUndo.zanWeiZhaoDaoCheXiaoShaoHouQuery')
      } else if (response?.status === 403) {
        entry.state.error = fileUndoMessage(response.data?.code)
      } else if (!sessionExpired(cause)) {
        entry.state.error = tr('ai.fileUndo.zanCannotQueryCheXiaoResult')
      }
    } finally {
      if (valid(source, entry, version, revision)) {
        entry.state.querying = false
        entry.request = undefined
        publish(source, entry)
      }
    }
  }

  return {
    scope,
    synchronize,
    start,
    query,
    dispose() {
      disposed = true
      clear()
    },
  }
}
