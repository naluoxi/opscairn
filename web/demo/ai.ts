import type {
  AIConversation, AIEvent, AIExecutionEvent, AIExecutionProgress, AIModel, AIPhase, AIToolCall, AITurn, ExecutionApproval,
} from '@/apis/ai'
import { encodeSSE } from '../fixtures/panel.mjs'
import { runScenario, type RestartProposal, type ScenarioActions } from './aiScenarios'
import { canUseAgentTerminal, containerRevision, dockerContainers, reportCacheID, setContainerState } from './hosts'
import { copy, json, missing, problem, unchanged, unavailable, type DemoRequest } from './http'

type TurnEvent = AIEvent | { type: 'sync'; turn_id: string }
type Subscriber<Event> = (event: Event) => void
type Run = {
  turn: AITurn
  events: AIEvent[]
  subscribers: Set<Subscriber<TurnEvent>>
  waitForDecision?: (allowed: boolean) => void
  approvals: ExecutionApproval[]
  execution?: AIExecutionProgress
  stopped: boolean
}
type Conversation = {
  info: AIConversation
  runs: Run[]
  report?: string
  attachments: Map<string, string>
  executionSubscribers: Set<Subscriber<AIExecutionEvent>>
}
const conversations = new Map<string, Conversation>()

// Anchor downloads bypass the Demo Fetch adapter. Scope their data to the
// conversation and retain the exported snapshot through subsequent edits.
export function workspaceDownloadURL(conversation: string, file: string) {
  const contents = conversations.get(conversation)?.attachments.get(file)
  return contents === undefined ? undefined : 'data:text/csv;charset=utf-8,' + encodeURIComponent(contents)
}

let nextID = 0
const id = () => String(++nextID)
const now = () => new Date().toISOString()
const wait = (ms: number) => new Promise<void>(resolve => setTimeout(resolve, ms))
const modelID = '701'
// Published v0.1.0 uses the inline session tool catalogue.
const toolVersion = 12
const model = (): AIModel => ({
  id: modelID, name: copy('Demo assistant', '演示助手'), model: 'demo', protocol: 'responses',
  chat_token_limit: 'max_completion_tokens', max_output_tokens: 2000, max_context_tokens: 32000, compaction_percent: 90,
  supports_images: false, effort_format: 'named', reasoning: '', thinking_budget: 0,
  use_prompt_cache_key: false, prompt_cache_ttl: '',
  cache_mode: 'default', enabled: true, version: '1', has_key: false,
})

function publish(run: Run, data: AIEvent) {
  const event = structuredClone({ ...data, sequence: run.events.length + 1, turn_id: run.turn.id })
  run.events.push(event)
  run.subscribers.forEach(send => send(event))
}

function sse<Event>(signal: AbortSignal | undefined, subscribe: (feed: Subscriber<Event>, end: () => void) => () => void) {
  const encoder = new TextEncoder()
  let cancel = () => {}
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      let closed = false
      let unsubscribe = () => {}
      const end = () => {
        if (closed) return
        closed = true
        unsubscribe()
        signal?.removeEventListener('abort', end)
        controller.close()
      }
      cancel = () => { closed = true; unsubscribe(); signal?.removeEventListener('abort', end) }
      if (signal?.aborted) { end(); return }
      signal?.addEventListener('abort', end, { once: true })
      unsubscribe = subscribe(event => {
        if (!closed) controller.enqueue(encoder.encode(encodeSSE(event)))
      }, end)
      if (closed) unsubscribe()
    },
    cancel() { cancel() },
  })
  return new Response(stream, { headers: { 'Content-Type': 'text/event-stream' } })
}

function runStream(run: Run, signal?: AbortSignal, after = 0) {
  return sse<TurnEvent>(signal, (feed, end) => {
    const sync = () => {
      feed({ type: 'sync', turn_id: run.turn.id })
      end()
    }
    run.events.slice(after).forEach(feed)
    if (run.turn.status !== 'running') sync()
    const receiver: Subscriber<TurnEvent> = event => {
      feed(event)
      if (event.type === 'done') sync()
    }
    if (run.turn.status === 'running') run.subscribers.add(receiver)
    return () => run.subscribers.delete(receiver)
  })
}

function active(run: Run) {
  if (run.stopped) throw new Error('Demo turn stopped')
}

function phase(run: Run, next: AIPhase) {
  if (run.turn.phase === next) return
  run.turn.phase = next
  publish(run, { type: 'phase', phase: next })
}

async function write(run: Run, message: string) {
  active(run)
  phase(run, 'output')
  const text = run.turn.output ? '\n\n' + message : message
  const segments = run.turn.segments!
  const last = segments[segments.length - 1]
  const segment = last?.type === 'text' ? last : { type: 'text' as const, text: '' }
  if (segment !== last) segments.push(segment)
  const chunks = text.match(/[\u3400-\u9fff]/.test(text) ? /[\s\S]{1,5}/gu : /[\s\S]{1,12}/gu) ?? []
  for (const chunk of chunks) {
    await wait(44)
    active(run)
    segment.text = (segment.text ?? '') + chunk
    run.turn.output += chunk
    publish(run, { type: 'text', text: chunk })
  }
}

function beginTool(run: Run, name: string, args: Record<string, unknown>) {
  active(run)
  phase(run, 'tool')
  const tool: AIToolCall = { id: id(), call_id: id(), name, arguments: args, status: 'running', created_at: now() }
  run.turn.tools!.push(tool)
  run.turn.segments!.push({ type: 'tool', tool_id: tool.id })
  publish(run, { type: 'tool', tool })
  return tool
}

function completeTool(run: Run, tool: AIToolCall, result: unknown, status: AIToolCall['status'] = 'completed') {
  tool.status = status
  tool.result = result
  publish(run, { type: 'tool', tool })
}

async function readTool<T>(run: Run, name: string, args: Record<string, unknown>, read: () => T): Promise<T> {
  const tool = beginTool(run, name, args)
  await wait(1220)
  active(run)
  const result = read()
  completeTool(run, tool, result)
  return result
}

function publishExecution(conversation: Conversation, run: Run, execution: AIExecutionProgress) {
  run.execution = execution
  const event: AIExecutionEvent = { type: 'execution', execution }
  conversation.executionSubscribers.forEach(feed => feed(event))
}

async function ask(run: Run, tool: AIToolCall, operation: ExecutionApproval) {
  run.approvals.push(operation)
  const allowed = await new Promise<boolean>(resolve => {
    const timer = setTimeout(() => {
      operation.decision = 'expired'
      operation.status = 'cancelled'
      resolve(false)
    }, 300000)
    run.waitForDecision = value => { clearTimeout(timer); resolve(value) }
    publish(run, { type: 'approval', approval: operation })
  })
  run.waitForDecision = undefined
  active(run)
  if (!allowed) {
    const expired = operation.decision === 'expired'
    completeTool(run, tool, {
      denied: true, code: expired ? 'approval_expired' : 'user_denied',
      message: expired ? copy('Approval expired.', '审批已超时。') : copy('The user declined the action.', '用户拒绝了此次操作。'),
    }, 'failed')
    publish(run, { type: 'approval', approval: operation })
    return expired ? 'expired' : 'denied'
  }
  return 'allowed'
}

async function requestRestart(
  conversation: Conversation,
  run: Run,
  proposal: RestartProposal,
): ReturnType<ScenarioActions['restart']> {
  active(run)
  const { session, container, revision, cacheRevision, command, description, reason } = proposal
  if (!canUseAgentTerminal(session.resource.id)) return 'access_unavailable'
  const targetUnchanged = () => containerRevision(container.id) === revision && containerRevision(reportCacheID) === cacheRevision
  if (!targetUnchanged()) return 'changed'
  const tool = beginTool(run, 'asset_execute_shell', { session_id: session.id, command, description, reason })
  const operation: ExecutionApproval = {
    id: id(), tool_id: tool.id, session_id: session.id, action: 'execute_shell', target: session.name,
    digest: crypto.randomUUID(), mandatory: true, risk: 'medium', mode: 'request',
    decision: 'pending', status: 'prepared', expires_at: new Date(Date.now() + 300000).toISOString(),
    request: { host_id: session.resource.id, command, description, reason, transport: 'agent', cwd: session.cwd },
  }
  const decision = await ask(run, tool, operation)
  if (decision !== 'allowed') return decision
  const executionID = operation.id
  const base = { execution_id: executionID, tool_id: tool.id, session_id: session.id, description, reason }
  if (targetUnchanged() && canUseAgentTerminal(session.resource.id)) {
    publishExecution(conversation, run, {
      ...base, status: 'running', result: { session, execution_id: executionID, status: 'running', running: true },
    })
    await wait(1050)
    active(run)
  }
  const target = dockerContainers.find(item => item.id === container.id)
  const hasAccess = canUseAgentTerminal(session.resource.id)
  if (!hasAccess || !target || !targetUnchanged()) {
    operation.status = 'failed'
    const result = { execution_id: executionID, status: 'failed', running: false, code: hasAccess ? 'target_changed' : 'execution_invalid' }
    publishExecution(conversation, run, { ...base, status: 'failed', result })
    completeTool(run, tool, result, 'failed')
    publish(run, { type: 'approval', approval: operation })
    return hasAccess ? 'changed' : 'access_unavailable'
  }
  setContainerState(target, 'restart')
  const result = {
    session, execution_id: executionID, status: 'completed', running: false,
    result: { stdout: target.name + '\n', stderr: '', exit_code: 0, outcome_known: true, state_preserved: true, truncated: false },
  }
  operation.status = 'completed'
  publishExecution(conversation, run, { ...base, status: 'completed', result })
  completeTool(run, tool, result)
  publish(run, { type: 'approval', approval: operation })
  return 'completed'
}

async function respond(conversation: Conversation, run: Run) {
  publish(run, { type: 'start', turn: run.turn })
  await wait(180)
  active(run)
  await runScenario(run.turn, {
    say: text => write(run, text),
    read: (name, args, read) => readTool(run, name, args, read),
    newID: id,
    restart: proposal => requestRestart(conversation, run, proposal),
    report: () => workspaceReport(conversation, run),
  })
}

function finish(run: Run) {
  if (run.turn.status !== 'running') return
  run.turn.status = run.stopped ? 'cancelled' : 'completed'
  run.turn.phase = run.stopped ? 'stopped' : 'completed'
  run.turn.finished_at = now()
  publish(run, { type: 'done', turn: run.turn })
}

function start(conversation: Conversation, body: DemoRequest['body'], signal?: AbortSignal) {
  if (conversation.runs.some(({ turn }) => turn.status === 'running')) return problem(copy('Wait for the current demo reply.', '请等待当前演示回复完成。'), 409)
  const content = String(body.content ?? '').trim().slice(0, 4000)
  if (!content) return unavailable()
  const turn: AITurn = {
    id: id(), input: content, output: '', reasoning_summary: '', status: 'running', error: '',
    created_at: now(), model_id: modelID, phase: 'waiting', execution_mode: 'request', execution_mode_version: '1',
    tools: [], segments: [], references: Array.isArray(body.references) ? body.references : [],
    usage: {
      input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, reported: false,
      input_includes_cache: false, cache_read_reported: false, cache_write_reported: false,
      cache_miss_tokens: 0, cache_miss_reported: false,
    },
  }
  const run: Run = { turn, approvals: [], events: [], subscribers: new Set(), stopped: false }
  conversation.runs.push(run)
  if (!conversation.info.title_generated) {
    conversation.info.title = content.slice(0, 48)
    conversation.info.title_generated = true
  }
  conversation.info.updated_at = now()
  void respond(conversation, run).then(() => finish(run), () => {
    if (run.turn.status !== 'running') return
    run.turn.status = 'failed'
    run.turn.error = copy('The demo could not complete the reply.', '演示未能完成这次回复。')
    publish(run, { type: 'done', turn: run.turn })
  })
  return runStream(run, signal)
}

function stop(conversation: Conversation, run: Run) {
  run.stopped = true
  const approval = run.approvals.at(-1)
  if (approval && approval.status !== 'completed') {
    approval.status = 'cancelled'
    approval.decision = 'cancelled'
  }
  run.waitForDecision?.(false)
  if (run.execution?.status === 'running') {
    publishExecution(conversation, run, {
      ...run.execution, status: 'cancelled',
      result: { ...run.execution.result, status: 'cancelled', running: false },
    })
  }
  run.turn.tools?.filter(tool => tool.status === 'running').forEach(tool => { tool.status = 'interrupted' })
  finish(run)
}

export function aiRequest({ url, method, body, signal }: DemoRequest): Response | undefined {
  if (method === 'GET' && url.pathname === '/api/ai/models') return json([model()])
  if (url.pathname === '/api/ai/conversations') {
    if (method === 'POST') {
      const info: AIConversation = {
        id: id(), archived: false, model_id: modelID, model_name: model().name,
        title: '', title_generated: false, tool_version: toolVersion, reasoning: '', thinking_budget: 0, updated_at: now(),
      }
      conversations.set(info.id, { info, runs: [], attachments: new Map(), executionSubscribers: new Set() })
      return json(info)
    }
    if (method === 'GET') {
      const archiveFlag = url.searchParams.get('archived') ?? ''
      if (archiveFlag && archiveFlag !== 'true' && archiveFlag !== 'false') {
        return problem(copy('Invalid AI request.', '无效的 AI 请求。'), 400, 'invalid_arguments')
      }
      const archived = archiveFlag === 'true'
      const search = (url.searchParams.get('search') ?? '').trim().toLowerCase()
      const untitledLabel = url.searchParams.get('untitled_label')
      const items = [...conversations.values()].map(item => item.info)
        .filter(item => {
          const title = item.title_generated || !untitledLabel ? item.title : untitledLabel
          return item.archived === archived && title.toLowerCase().includes(search)
        }).reverse()
      return json({ items })
    }
  }
  const path = url.pathname.match(/^\/api\/ai\/conversations\/(\d+)(?:\/(.*))?$/)
  if (!path) return
  const [, conversationID, operation = ''] = path
  const conversation = conversations.get(conversationID)
  if (!conversation) return missing()
  const eventTurn = operation.match(/^turns\/(\d+)\/events$/)?.[1]
  if (method === 'GET') {
    if (eventTurn) {
      const run = conversation.runs.find(({ turn }) => turn.id === eventTurn)
      return run ? runStream(run, signal, Math.max(0, Number(url.searchParams.get('after')) || 0)) : missing()
    }
    if (!operation) return json(conversation.runs.map(({ turn }) => turn))
    if (operation === 'metadata') return json(conversation.info)
    if (operation === 'inputs') return json([])
    if (operation === 'execution/events') return sse<AIExecutionEvent>(signal, feed => {
      feed({ type: 'ready' })
      for (const { execution } of conversation.runs) {
        if (execution?.status === 'running') feed({ type: 'execution', execution })
      }
      conversation.executionSubscribers.add(feed)
      return () => conversation.executionSubscribers.delete(feed)
    })
    if (operation === 'execution') return json({
      mode: 'request', mode_version: '1',
      operations: conversation.runs.flatMap(run => run.approvals).reverse(),
    })
  }
  if (method === 'POST') {
    if (operation === 'messages') return start(conversation, body, signal)
    if (operation === 'execution/decisions') {
      const run = conversation.runs.find(item => item.approvals.at(-1)?.id === body.id)
      const approval = run?.approvals.at(-1)
      if (!run?.waitForDecision || !approval || approval.digest !== body.digest ||
        approval.decision !== 'pending' || Date.parse(approval.expires_at) <= Date.now() || typeof body.approve !== 'boolean') return unavailable()
      approval.decision = body.approve ? 'allowed' : 'denied'
      approval.status = body.approve ? 'running' : 'cancelled'
      publish(run, { type: 'approval', approval })
      run.waitForDecision(body.approve)
      return unchanged()
    }
    if (operation === 'stop') {
      conversation.runs.filter(run => run.turn.status === 'running').forEach(run => stop(conversation, run))
      return unchanged()
    }
  }
  if (!operation && method === 'PATCH') {
    if (typeof body.title === 'string') {
      conversation.info.title = body.title.slice(0, 100)
      conversation.info.title_generated = true
    }
    if (typeof body.archived === 'boolean') conversation.info.archived = body.archived
    return json(conversation.info)
  }
  if (!operation && method === 'DELETE') {
    conversation.runs.filter(run => run.turn.status === 'running').forEach(run => stop(conversation, run))
    conversations.delete(conversationID)
    return unchanged()
  }
}

// Only this fixed example is simulated. A prompt or a filename can never
// become executable code, and even a simulated write needs approval.
async function workspaceReport(conversation: Conversation, run: Run) {
  const path = 'book-sales.csv'
  const content = 'category,books\nfiction,32\nhistory,14\nscience,10\n'
  const command = `printf '%s' '${content}' > ${path} && wc -l ${path}`
  async function execute(name: 'workspace_execute_shell' | 'workspace_export', args: ExecutionApproval['request']) {
    const tool = beginTool(run, name, args)
    const approval: ExecutionApproval = {
      id: id(), tool_id: tool.id, action: name, target: 'AI Workspace',
      digest: crypto.randomUUID(), mandatory: true, mode: 'request',
      decision: 'pending', status: 'prepared', expires_at: new Date(Date.now() + 300000).toISOString(),
      request: { ...args, transport: 'workspace' },
    }
    if (await ask(run, tool, approval) !== 'allowed') return false
    await wait(1150)
    active(run)
    if (name === 'workspace_execute_shell') {
      conversation.report = content
      completeTool(run, tool, {
        execution_id: approval.id, status: 'completed', running: false,
        result: { stdout: `4 ${path}\n`, stderr: '', exit_code: 0, outcome_known: true },
      })
    } else {
      const attachment = { id: id(), name: path }
      conversation.attachments.set(attachment.id, content)
      completeTool(run, tool, { path, attachment, bytes: content.length })
    }
    approval.status = 'completed'
    publish(run, { type: 'approval', approval })
    return true
  }

  await readTool(run, 'workspace_list', { path: '.' }, () => ({
    path: '.', entries: conversation.report ? [{ name: path, directory: false, symlink: false }] : [],
  }))
  if (!await execute('workspace_execute_shell', {
    command,
    description: copy('Write sample sales and count the lines', '写入示例销量并统计行数'),
    reason: copy('May I write the sample CSV in this chat’s workspace?', '可以在本次会话的 Workspace 写入示例 CSV 吗？'),
  })) return write(run, copy('No file was written.', '未写入文件。'))
  await readTool(run, 'workspace_read_file', { path, start_line: 1, end_line: 4 }, () => ({
    path, content: conversation.report, total_lines: 4, truncated: false,
  }))
  await readTool(run, 'workspace_search', { query: 'fiction' }, () => ({
    path: '.', matches: [{ path, line: 2, text: 'fiction,32' }], truncated: false,
  }))
  if (!await execute('workspace_export', {
    path, description: copy('Attach the sales report', '将销量报表作为会话附件'),
    reason: copy('May I attach the checked CSV to this chat?', '可以将核对过的 CSV 添加到本次会话吗？'),
  })) return write(run, copy('The CSV remains in this workspace. No attachment was created.', 'CSV 已保留在本会话的 Workspace，未生成附件。'))
  await write(run, copy(
    'The CSV contains three categories totaling **56 books**. Fiction leads with 32, followed by history with 14 and science with 10.',
    'CSV 包含三个类别，共 **56 本**。其中小说 32 本、历史 14 本、科学 10 本。',
  ))
}
