import type { LibraryFile } from '@/apis/aiLibrary'
import { tr } from '@/i18n'
import { ChatDisplayError, chatErrorKey } from '@/ai/chatErrors'

import type { WorkspaceReference } from '@/ai/workspaceContext'
import type { ProxyView, ProxyInput } from '@/utils/outboundProxy'
import request from '@/utils/request'
import type { AIMemoryChange } from './memory'

export interface ReasoningRange {
  min: number
  max: number
}

export interface ReasoningCapabilities {
  named_efforts: string[]
  supports_none: boolean
  supports_adaptive: boolean
  numeric_range: ReasoningRange | null
  budget_range: ReasoningRange | null
}

export interface AIModel {
  proxy?: ProxyView
  id: string
  name: string
  protocol: 'responses' | 'chat-completions' | 'anthropic'
  base_url?: string
  model: string
  system_prompt?: string
  chat_token_limit: 'max_completion_tokens' | 'max_tokens'
  max_output_tokens: number
  max_context_tokens: number
  compaction_percent: number
  supports_images: boolean
  effort_format: 'named' | 'numeric'
  reasoning: string
  thinking_budget: number
  reasoning_capabilities?: ReasoningCapabilities | null
  use_prompt_cache_key: boolean
  prompt_cache_ttl: '' | '30m' | '12h'
  cache_mode: 'default' | 'anthropic-auto' | 'responses-explicit'
  enabled: boolean
  version: string
  has_key: boolean
}

export type AIModelInput = Omit<AIModel, 'id' | 'version' | 'has_key' | 'proxy'> & {
  proxy?: ProxyInput
  api_key?: string
}

export interface AIConversation {
  id: string
  archived: boolean
  model_id: string
  model_name: string
  title: string
  title_generated: boolean
  updated_at: string
  tool_version: number
  reasoning: string
  thinking_budget: number
}

export interface AIConversationPage {
  items: AIConversation[]
  next_cursor?: string
}

export interface AICacheStats {
  input_tokens: string
  read_tokens: string
  reported_requests: number
  requests: number
  legacy_unknown?: boolean
}

export interface AIContextReport {
  model_id: string
  model_version: string
  request_index: number
  context_tokens: number
}

export interface AIContextReading {
  model_id: string
  model_version: string
  revision: number
  tokens: number
  estimated: boolean
}

export interface AIUsage {
  context_reading?: AIContextReading
  context_report?: AIContextReport
  cache_stats?: AICacheStats
  model_duration_ms?: string | number
  context_tokens?: number
  context_estimated?: boolean
  compacted?: boolean
  model_requests?: number
  reported_requests?: number
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  reported: boolean
  input_includes_cache: boolean
  cache_read_reported: boolean
  cache_write_reported: boolean
  cache_miss_tokens: number
  cache_miss_reported: boolean
}

export interface AICompactionStatus {
  status: 'running' | 'completed' | 'failed'
  compacted: boolean
  error_code?: string
}

export interface AIToolCall {
  id: string
  call_id: string
  name: string
  status: 'running' | 'completed' | 'failed' | 'interrupted'
  arguments: Record<string, unknown>
  result?: unknown
  created_at: string
}

export interface AIImage {
  deleted?: boolean
  id?: string
  media_type: string
  data?: string
}

export type AISummaryState = 'streaming' | 'done' | 'partial'

export interface AIWebSource {
  id: string
  origin_id?: string
  title: string
  url: string
  excerpt: string
}

export interface AISegment {
  web_sources?: AIWebSource[]
  summary_state?: AISummaryState
  started_at_ms?: string | number
  duration_ms?: string | number
  type: 'text' | 'reasoning' | 'tool' | 'user_message' | 'compacted' | 'web_sources'
  text?: string
  tool_id?: string
  message_id?: string
}

export type RunningInputMode = 'steer' | 'queue'

export interface AIUserMessage {
  references?: readonly WorkspaceReference[]
  id: string
  target_turn_id: string
  applied_turn_id?: string
  mode: RunningInputMode
  content: string
  status: 'pending' | 'included' | 'cancelled' | 'interrupted'
  created_at: string
  included_at?: string
  error?: string
}

export interface AIRunningInput {
  references?: readonly WorkspaceReference[]
  expected_mode_version?: string
  request_id: string
  target_turn_id: string
  mode: RunningInputMode
  content: string
}

export interface AISendOptions {
  references?: readonly WorkspaceReference[]
  expected_mode_version?: string
  model_id: string
  reasoning: string
  thinking_budget: number
  library_ids?: string[]
  images: AIImage[]
}

export interface AIFileDiff {
  path: string
  before: string
  after: string
  replace_all?: boolean
  replacements?: number
}

export interface AIFileChange extends AIFileDiff {
  operation_id: string
  asset_id: string
  asset_name: string
  net_known: boolean
  added?: number
  removed?: number
  undo?: FileUndoView
}

export interface FileUndoView {
  id: string
  source_operation_id: string
  request_id: string
  status: 'prepared' | 'running' | 'completed' | 'failed' | 'unknown' | 'cancelled'
  code?: string
  file_diff?: AIFileDiff
}

export type AIPhase = 'waiting' | 'reasoning' | 'output' | 'tool' | 'completed' | 'stopped' | 'failed'

export interface AITurn {
  manual_compaction_activity?: { duration_ms?: number }
  manual_compaction_status?: AICompactionStatus
  manual_compaction?: { model_id: string; model_version: string; context_tokens: number }
  conversation_cache?: AICacheStats
  references?: readonly WorkspaceReference[]
  public_thinking?: string
  execution_mode?: ExecutionMode
  execution_mode_version?: string
  compacting?: boolean
  sequence?: number
  summary_state?: AISummaryState
  phase?: AIPhase
  id: string
  source?: 'user' | 'execution'
  background_pending?: boolean
  trigger_execution_id?: string
  input: string
  output: string
  reasoning_summary: string
  status: 'running' | 'completed' | 'failed' | 'cancelled' | 'interrupted'
  error: string
  error_code?: string
  error_http_status?: number
  error_limit?: number
  usage: AIUsage
  created_at: string
  finished_at?: string
  tools?: AIToolCall[]
  segments?: AISegment[]
  images?: AIImage[]
  attachments?: LibraryFile[]
  model_id?: string
  file_changes?: AIFileChange[]
  memory_changes?: AIMemoryChange[]
  user_messages?: AIUserMessage[]
}

export type ExecutionMode = 'request' | 'review' | 'full'

export interface AIExecutionProgress {
  execution_id: string
  tool_id?: string
  session_id: string
  status: 'running' | 'completed' | 'failed' | 'unknown' | 'cancelled'
  description: string
  reason: string
  result?: Record<string, unknown>
  background_task?: { asset: string; summary?: string; started_at: string; deadline_reached?: boolean }
}

export interface AIExecutionEvent {
  type: 'ready' | 'conversation' | 'execution' | 'removed' | 'error'
  head?: { turn_id?: string; status?: string; mode_version: string }
  execution_id?: string
  execution?: AIExecutionProgress
  error?: string
  code?: string
  status?: number
}

export class AIStreamError extends Error {
  constructor(message: string, public status?: number, public code?: string, public reasonCode?: string) {
    super(message)
  }
}

export interface PersonalSelection {
  path: string
  directory: boolean
  version: string
}

// Safe preview only. Passwords are submitted separately, never echoed in a request.
export interface RegistrationPreview {
  name?: string
  address?: string
  port?: number
  description?: string
  group_id?: string
  host_id?: string
  username?: string
  credential_id?: string
  credential_name?: string
  algorithm?: string
  engine?: string
  database?: string
  tls_mode?: string
  jdbc_driver_id?: string
  driver_id?: string
  gateway?: { agent_host_id?: string; ssh_connection_id?: string }
  auth_type?: 'password' | 'private_key'
  needs_credentials?: boolean
}

export interface ExecutionApproval {
  target_account?: string
  id: string
  tool_id: string
  session_id?: string
  action: string
  target: string
  connection_name?: string
  request: {
    registration?: RegistrationPreview
    description?: string
    reason?: string
    cwd?: string
    command?: string
    sql?: string
    transport?: string
    path?: string
    space_path?: string
    attachment_id?: string
    library_id?: string
    library_name?: string
    library_origin_host?: string
    agent_id?: string
    connection_id?: string
    background?: boolean
    host_id?: string
    personal_source?: { version: string; origin_host?: string; origin_name?: string }
    personal_copy?: {
      direction: 'space_to_asset' | 'asset_to_space'
      space_path: string
      asset_path: string
      connection_id?: string
      agent_id?: string
    }
    snapshot_id?: string
    content?: string
    old_string?: string
    new_string?: string
    replace_all?: boolean
    private_output?: boolean
    credential_ref?: string
    private_input_ref?: string
    input_purpose?: string
  }
  file_diff?: AIFileDiff
  digest: string
  mode: ExecutionMode
  review_status?: 'reviewing' | 'approved' | 'ask' | 'failed' | 'unconfigured'
  review?: {
    purpose: 'automatic' | 'advice'
    status: NonNullable<ExecutionApproval['review_status']>
    risk?: 'low' | 'medium' | 'high' | 'unknown'
    decision?: 'approve' | 'ask'
    explanation?: string
    recommendation?: string
    uncertainties?: string
    model_id?: string
    model_version?: string
    reviewed_at?: string
    configuration_changed?: boolean
    error_code?: string
  }
  code?: string
  mandatory: boolean
  risk?: 'low' | 'medium' | 'high' | 'unknown' | 'forbidden'
  decision: 'pending' | 'allowed' | 'denied' | 'expired' | 'cancelled'
  status: 'prepared' | 'running' | 'completed' | 'failed' | 'unknown' | 'cancelled'
  expires_at: string
}

export interface AIEvent {
  context_reading?: AIContextReading
  cache_usage?: { context_reading?: AIContextReading; turn: AICacheStats; conversation: AICacheStats; context_report?: AIContextReport }
  web_sources?: AIWebSource[]
  sequence?: number
  summary_state?: AISummaryState
  phase?: AIPhase
  turn_id?: string
  type:
    | 'approval'
    | 'start'
    | 'text'
    | 'reasoning'
    | 'thinking'
    | 'thinking_done'
    | 'tool'
    | 'done'
    | 'compacting'
    | 'phase'
    | 'summary_done'
    | 'compacted'
    | 'user_message'
    | 'web_sources'
    | 'context_usage'
    | 'cache_usage'
  text?: string
  turn?: AITurn
  tool?: AIToolCall
  approval?: ExecutionApproval
  message?: AIUserMessage
}

export const aiApi = {
  startFileUndo: (conversationID: string, sourceOperationID: string, requestID: string, signal?: AbortSignal) =>
    request<FileUndoView>({
      url: `/api/ai/conversations/${encodeURIComponent(conversationID)}/execution/file-undos`,
      method: 'POST',
      data: { source_operation_id: sourceOperationID, request_id: requestID },
      signal,
    }),
  fileUndo: (conversationID: string, id: string, signal?: AbortSignal) =>
    request<FileUndoView>({
      url: `/api/ai/conversations/${encodeURIComponent(conversationID)}/execution/file-undos/${encodeURIComponent(id)}`,
      signal,
    }),
  fileUndoRequest: (conversationID: string, requestID: string, signal?: AbortSignal) =>
    request<FileUndoView>({
      url: `/api/ai/conversations/${encodeURIComponent(conversationID)}/execution/file-undos/by-request/${encodeURIComponent(requestID)}`,
      signal,
    }),
  executionEvents: (
    id: string,
    signal: AbortSignal,
    receive: (event: AIExecutionEvent) => void,
  ) => observeAIExecution(id, signal, receive),
  execution: (id: string) =>
    request<{ mode: ExecutionMode; mode_version: string; operations: ExecutionApproval[] }>({
      url: `/api/ai/conversations/${id}/execution`,
    }),
  executionMode: (id: string, mode: ExecutionMode, confirmed: boolean, expectedModeVersion: string) =>
    request<void>({
      url: `/api/ai/conversations/${id}/execution/mode`,
      method: 'PUT',
      data: { mode, confirmed, expected_mode_version: expectedModeVersion },
    }),
  decidePersonalAccess: (id: string, tool: string, allow: boolean, items: PersonalSelection[]) =>
    request<void>({
      url: `/api/ai/conversations/${id}/execution/personal-access`,
      method: 'POST',
      data: { tool_id: tool, allow, items },
    }),
  decide: (id: string, operation: ExecutionApproval, approve: boolean, registrationPassword?: string) =>
    request<void>({
      url: `/api/ai/conversations/${id}/execution/decisions`,
      method: 'POST',
      data: {
        id: operation.id, digest: operation.digest, approve,
        registration_password: approve && operation.request.registration?.needs_credentials ? registrationPassword : undefined,
      },
    }),
  models: (manage = false) =>
    request<AIModel[]>({
      url: '/api/ai/models',
      params: manage ? { manage: '1' } : undefined,
    }),
  saveModel: (id: string | undefined, data: AIModelInput) =>
    request<{ id: string }>({
      url: id ? `/api/ai/models/${id}` : '/api/ai/models',
      method: id ? 'PUT' : 'POST',
      data,
    }),
  setEnabled: (id: string, enabled: boolean) =>
    request<void>({
      url: `/api/ai/models/${id}/enabled`,
      method: 'PUT',
      data: { enabled },
    }),
  conversations: (archived: boolean, cursor?: string, search?: string, untitledLabel?: string) =>
    request<AIConversationPage>({
      url: '/api/ai/conversations',
      params: { archived: archived || undefined, limit: 50, cursor, search, untitled_label: untitledLabel },
    }),
  conversation: (id: string) =>
    request<AIConversation>({ url: `/api/ai/conversations/${encodeURIComponent(id)}/metadata` }),
  create: (modelID: string, alertEventID?: string) =>
    request<AIConversation>({
      url: alertEventID ? `/api/alerts/events/${alertEventID}/ai` : '/api/ai/conversations',
      method: 'POST',
      data: { model_id: modelID },
    }),
  compact: (id: string) =>
    request<AICompactionStatus & { through_turn_id?: string }>({
      url: `/api/ai/conversations/${encodeURIComponent(id)}/compact`,
      method: 'POST',
      params: { async: '1' },
    }),
  turns: (id: string, signal?: AbortSignal) =>
    request<AITurn[]>({ url: `/api/ai/conversations/${id}`, signal }),
  inputs: (id: string, signal?: AbortSignal) =>
    request<AIUserMessage[]>({
      url: `/api/ai/conversations/${id}/inputs`, signal,
    }),
  sendInput: (id: string, data: AIRunningInput, signal?: AbortSignal) =>
    request<AIUserMessage>({
      url: `/api/ai/conversations/${id}/inputs`, method: 'POST', data, signal,
    }),
  cancelInput: (id: string, messageID: string) =>
    request<void>({
      url: `/api/ai/conversations/${id}/inputs/${messageID}`, method: 'DELETE',
    }),
  update: (id: string, data: { title?: string; archived?: boolean }) =>
    request<void>({
      url: `/api/ai/conversations/${id}`,
      method: 'PATCH',
      data,
    }),
  remove: (id: string, guard?: string) =>
    request<void>({ url: `/api/ai/conversations/${id}`, method: 'DELETE',
      headers: guard ? { 'X-Confirm-Workspace': guard } : undefined }),
  stopBackgroundShell: (conversation: string, execution: string, signal?: AbortSignal) =>
    request<void>({
      url: `/api/ai/conversations/${encodeURIComponent(conversation)}/execution/background/${encodeURIComponent(execution)}/stop`,
      method: 'POST',
      signal,
    }),
  stop: (id: string) =>
    request<void>({ url: `/api/ai/conversations/${id}/stop`, method: 'POST' }),
}

// Fetch is used for incremental SSE; ordinary JSON calls retain the shared API
// client. A dropped stream is never automatically sent again.
export async function sendAIMessage(
  id: string,
  content: string,
  signal: AbortSignal,
  receive: (event: AIEvent) => void,
  options?: AISendOptions,
) {
  const response = await fetch(
    `${import.meta.env.VITE_API_BASE_URL ?? ''}/api/ai/conversations/${id}/messages`,
    {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content, ...options }),
      signal,
    },
  )
  if (!response.ok) {
    if (response.status === 401)
      window.dispatchEvent(new Event('opscairn:unauthorized'))
    const error = await response.json().catch(() => null)
    const key = chatErrorKey(error?.reason_code ?? error?.code, response.status)
    throw new AIStreamError(tr(key, { status: response.status }), response.status, error?.code, error?.reason_code)
  }
  let completed = false
  await readAIStream<AIEvent>(response, (event) => {
    receive(event)
    if (event.type === 'done') completed = true
  })
  if (!completed) throw new ChatDisplayError('ai.ai.connectionYiZhongDuanQingChaDongZhongShi')
}

// A sync marker or a cursor gap returns control to the snapshot reader.
export async function observeAITurn(
  conversation: string,
  turn: string,
  after: number,
  signal: AbortSignal,
  receive: (event: AIEvent) => void,
) {
  const response = await fetch(
    `${import.meta.env.VITE_API_BASE_URL ?? ''}/api/ai/conversations/${conversation}/turns/${turn}/events?after=${after}`,
    { credentials: 'same-origin', signal },
  )
  if (!response.ok) {
    if (response.status === 401) window.dispatchEvent(new Event('opscairn:unauthorized'))
    const body = await response.json().catch(() => ({}))
    throw new AIStreamError(body.error ?? tr('ai.ai.cannotReadHuiFuStatus'), response.status, body.code)
  }
  type Control = { type: 'sync'; turn_id: string } | { type: 'error'; error: string; status: number; code: string }
  let sync = false
  await readAIStream<AIEvent | Control>(response, event => {
    if (event.type === 'error') throw new AIStreamError(event.error, event.status, event.code)
    if (event.turn_id !== turn || event.type === 'sync' || !Number.isSafeInteger(event.sequence)) {
      sync = true
      return false
    }
    if (event.sequence !== undefined && event.sequence <= after) return
    if (event.sequence !== after + 1) {
      sync = true
      return false
    }
    receive(event)
    after = event.sequence
  })
  if (!sync) throw new Error(tr('ai.ai.huiFuStatusConnectionYiZhongDuan'))
}

async function observeAIExecution(
  id: string,
  signal: AbortSignal,
  receive: (event: AIExecutionEvent) => void,
) {
  const response = await fetch(
    `${import.meta.env.VITE_API_BASE_URL ?? ''}/api/ai/conversations/${id}/execution/events`,
    { credentials: 'same-origin', signal },
  )
  if (!response.ok) {
    if (response.status === 401)
      window.dispatchEvent(new Event('opscairn:unauthorized'))
    const body = await response.json().catch(() => ({}))
    throw new AIStreamError(body.error ?? tr('ai.ai.cannotReadExecuteStatus', { status: response.status }), response.status)
  }
  await readAIStream<AIExecutionEvent>(response, (event) => {
    if (event.type === 'error')
      throw new AIStreamError(event.error ?? tr('ai.ai.cannotReadExecuteStatus2'), event.status)
    receive(event)
  })
  throw new AIStreamError(tr('ai.ai.executeStatusConnectionYiZhongDuan'))
}

async function readAIStream<T>(response: Response, receive: (event: T) => void | false) {
  if (!response.body) throw new ChatDisplayError('ai.ai.liuLanQiUnsupportedLiuShiXiangYing')
  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  try {
    while (true) {
      const { done, value } = await reader.read().catch((cause: unknown) => {
        if (cause instanceof TypeError || (cause instanceof DOMException && cause.name === 'AbortError'))
          throw new ChatDisplayError('ai.ai.connectionYiZhongDuanQingChaDongZhongShi')
        throw cause
      })
      pending += decoder.decode(value, { stream: !done })
      let boundary: number
      while ((boundary = pending.indexOf('\n\n')) >= 0) {
        const frame = pending.slice(0, boundary)
        pending = pending.slice(boundary + 2)
        const data = frame
          .split('\n')
          .filter((line) => line.startsWith('data:'))
          .map((line) => line.slice(5).trimStart())
          .join('\n')
        if (data) {
          if (receive(JSON.parse(data) as T) === false) return
        }
      }
      if (done) break
      if (pending.length > 128 * 1024 * 1024) throw new ChatDisplayError('ai.ai.xiangYingGuoDa')
    }
  } finally {
    reader.releaseLock()
  }
}
