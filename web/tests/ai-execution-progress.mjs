import assert from 'node:assert/strict'
import { assertNoElements } from './html-assertions.mjs'
import { encodeSSE } from '../fixtures/panel.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { afterOpeningProcess } from './ai-open-process.mjs'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'

const server = await createSSRTestServer()
const originalFetch = globalThis.fetch
try {
  const { updateExecutionSnapshot, progressForTool, executionOutput } = await server.ssrLoadModule('/src/ai/execution.ts')
  const { toolState } = await server.ssrLoadModule('/src/ai/activity.ts')
  const { default: Activity } = await server.ssrLoadModule('/src/components/AIActivity.vue')
  const { default: Output } = await server.ssrLoadModule('/src/components/AIExecutionOutput.vue')
  const { default: TurnContent } = await server.ssrLoadModule('/src/components/AITurnContent.vue')
  const { aiApi, AIStreamError } = await server.ssrLoadModule('/src/apis/ai.ts')
  const tool = Object.freeze({
    id: 'front-tool',
    name: 'asset_execute_shell',
    status: 'running',
    arguments: Object.freeze({ session_id: 'session', command: 'printf progress' }),
  })
  const originalTool = JSON.stringify(tool)
  const snapshot = (executionId, stdout, status = 'running', extra = {}) => ({
    execution_id: executionId,
    tool_id: tool.id,
    session_id: 'session',
    status,
    description: '检查原命令',
    reason: '查看实时输出',
    result: {
      execution_id: executionId,
      running: status === 'running',
      status,
      result: { stdout, stderr: '', outcome_known: status === 'completed', ...extra },
    },
  })

  // Before the synchronous tool has a result, its stored Tool ID identifies output.
  const first = snapshot('execution-front', '资产 <script>alert(1)</script>', 'running', { stderr: '警告 & 注意' })
  let snapshots = updateExecutionSnapshot(Object.freeze({}), first)
  assert.equal(tool.result, undefined)
  assert.equal(progressForTool(tool, snapshots), first)
  assert.equal(executionOutput(tool, snapshots), '资产 <script>alert(1)</script>\n[stderr]\n警告 & 注意')
  assert.equal(toolState(tool, first), '执行中')
  const workspaceTool = { ...tool, name: 'workspace_execute_shell' }
  assert.equal(toolState(workspaceTool, first), '执行中')
  assert.equal(toolState({ ...workspaceTool, status: 'completed' }, first), '已转入后台')
  assert.equal(executionOutput(workspaceTool, snapshots), executionOutput(tool, snapshots))
  assert.equal(toolState({ ...tool, status: 'completed' }, first), '已转入后台')
  assert.equal(toolState({ ...tool, name: 'execution_get_output', status: 'completed' }, first), '仍在运行')

  // A running tool and incoming output never open the activity automatically.
  for (const active of [false, true]) {
    const html = await renderToString(createSSRApp({ render: () => h(Activity, {
      segment: { type: 'tool', tools: [tool] },
      active,
      resourceNames: {},
      executionProgress: snapshots,
    }) }))
    assert.match(html, /aria-expanded="false"/)
    assert.doesNotMatch(html, /class="execution-output"/)
  }
  const html = await renderToString(createSSRApp({ render: () => h(Output, {
    text: executionOutput(tool, snapshots),
  }) }))
  assert.match(html, /资产 &lt;script&gt;alert\(1\)&lt;\/script&gt;/)
  assert.match(html, /警告 &amp; 注意/)
  assertNoElements(html, 'script')
  assert.equal(JSON.stringify(tool), originalTool)

  // Tool records survive every turn status, while the prior summary disappears.
  const completed = {
    status: 'completed',
    created_at: '2026-10-25T10:00:00+08:00',
    finished_at: '2026-10-25T10:05:27+08:00',
    tools: [tool],
    segments: [
      { type: 'reasoning', text: '检查环境', summary_state: 'done' },
      { type: 'tool', tool_id: tool.id },
    ],
  }
  for (const status of ['running', 'completed', 'failed', 'cancelled', 'interrupted']) {
    const rendered = await renderToString(createSSRApp({ render: () => h(TurnContent, {
      turn: { ...completed, status, phase: status === 'running' ? 'tool' : undefined },
      resourceNames: {}, executionProgress: snapshots,
    }) }))
    if (status === 'completed') {
      assert.match(rendered, /class="turn-process"[^>]*>[\s\S]*已用时 5 分钟 27 秒/)
      assert.doesNotMatch(rendered, /class="activity"/)
    } else {
      assert.doesNotMatch(rendered, /class="turn-process"/)
      assert.equal((rendered.match(/aria-expanded="false"/g) ?? []).length, 1)
    }
    assert.doesNotMatch(rendered, /正在执行工具…|检查环境/)
  }
  const renderPhase = (turn) => renderToString(createSSRApp(TurnContent, {
    turn, resourceNames: {}, executionProgress: {},
  }))
  const lastSummary = { type: 'reasoning', text: '检查调度', summary_state: 'streaming' }
  const summaryTurn = { status: 'running', phase: 'reasoning', segments: [lastSummary] }
  assert.match(await renderPhase(summaryTurn), /检查调度/)
  for (const prefix of ['*', '**', '#', '## ', '**\n #\n']) {
    const marked = await renderPhase({ ...summaryTurn, segments: [{ ...lastSummary, text: prefix }] })
    assert.match(marked, /思考中/)
    assert.doesNotMatch(marked, /class="activity"/)
  }
  const firstWords = await renderPhase({ ...summaryTurn, segments: [{ ...lastSummary, text: '**\n #\n**分析磁盘' }] })
  assert.match(firstWords, /分析磁盘/)
  assert.doesNotMatch(firstWords, /思考中|\*\*/)
  const closedSummary = { ...summaryTurn, segments: [{ ...lastSummary, summary_state: 'done' }] }
  const closed = await renderPhase(closedSummary)
  assert.match(closed, /检查调度/)
  assert.doesNotMatch(closed, /思考中/)
  assert.match(await renderPhase({ ...closedSummary, phase: 'waiting' }), /检查调度/)
  for (const phase of ['tool', 'output']) {
    assert.match(await renderPhase({ ...closedSummary, phase }), /检查调度/)
  }
  assert.doesNotMatch(await renderPhase({ ...summaryTurn, status: 'completed' }), /检查调度|正在思考|class="activity"/)
  const raw = await renderPhase({ ...closedSummary, public_thinking: '供应商当前公开原文' })
  assert.equal((raw.match(/正在思考/g) || []).length, 1)
  assert.doesNotMatch(raw, /供应商当前公开原文|检查调度/)

  // The current title uses one row across repeated tool and model events.
  const finishedTool = { ...tool, status: 'completed' }
  const secondTool = { ...tool, id: 'second', arguments: { command: 'printf next' } }
  const firstCall = { type: 'tool', tool_id: tool.id }
  const secondCall = { type: 'tool', tool_id: secondTool.id }
  const beforeCommand = [closedSummary.segments[0], firstCall]
  const nextSummary = { ...lastSummary, text: '核对下一项' }
  const nextSummaryDone = { ...nextSummary, summary_state: 'done' }
  const duringNextCommand = [...beforeCommand, nextSummaryDone, secondCall]
  const stages = [
    [{ phase: 'reasoning', segments: [firstCall], tools: [finishedTool] }, '思考中'],
    [{ phase: 'tool', segments: beforeCommand, tools: [tool] }, '正在运行命令 · printf progress', snapshots],
    [{ phase: 'tool', segments: beforeCommand, tools: [finishedTool] }, '检查调度'],
    [{ phase: 'waiting', segments: beforeCommand, tools: [finishedTool] }, '检查调度'],
    [{ phase: 'reasoning', segments: beforeCommand, tools: [finishedTool], public_thinking: '供应商当前公开原文' }, '正在思考'],
    [{ phase: 'reasoning', segments: [...beforeCommand, nextSummary], tools: [finishedTool] }, '检查调度'],
    [{ phase: 'reasoning', segments: [...beforeCommand, nextSummaryDone], tools: [finishedTool] }, '核对下一项'],
    [{ phase: 'tool', segments: duringNextCommand, tools: [finishedTool, secondTool] }, '执行命令 · printf next'],
    [{ phase: 'waiting', segments: duringNextCommand, tools: [finishedTool, { ...secondTool, status: 'completed' }] }, '核对下一项'],
    [{ phase: 'completed', status: 'completed', segments: duringNextCommand, tools: [finishedTool, { ...secondTool, status: 'completed' }] }, '已运行命令 2 次'],
  ]
  for (const [stage, title, progress] of stages) {
    const component = stage.status === 'completed' ? afterOpeningProcess(TurnContent) : TurnContent
    const rendered = await renderToString(createSSRApp(component, {
      turn: { status: 'running', ...stage }, resourceNames: {}, executionProgress: progress ?? {},
    }))
    assert.equal((rendered.match(/class="activity"/g) || []).length, 1)
    assert.equal(rendered.match(/class="[^"]*activity-title[^>]*>([^<]*)/)?.[1], title, rendered)
    assert.doesNotMatch(rendered, /phase-label|供应商当前公开原文/)
  }

  // Cumulative snapshots replace output, including on reconnect, without appending.
  const prior = snapshots
  const replacement = snapshot('execution-front', '资产完成')
  snapshots = updateExecutionSnapshot(snapshots, replacement)
  snapshots = updateExecutionSnapshot(snapshots, replacement)
  assert.equal(executionOutput(tool, snapshots), '资产完成')
  assert.equal(prior['execution-front'], first)
  assert.equal(Object.keys(snapshots).length, 1)
  assert.equal(executionOutput(tool, { 'execution-front': snapshot('execution-front', '', 'running', { preview: '预览', truncated: true }) }), '预览\n[输出已截断]')
  let bounded = {}
  for (let index = 0; index < 65; index++) {
    bounded = updateExecutionSnapshot(bounded, snapshot(`execution-${index}`, String(index)))
  }
  assert.equal(Object.keys(bounded).length, 64)
  assert.equal(bounded['execution-0'], undefined)
  bounded = updateExecutionSnapshot(bounded, snapshot('execution-1', 'refreshed'))
  bounded = updateExecutionSnapshot(bounded, snapshot('execution-65', 'new'))
  assert.equal(Object.keys(bounded).length, 64)
  assert.equal(bounded['execution-1'].result.result.stdout, 'refreshed')
  assert.equal(bounded['execution-2'], undefined)

  // Durable terminal results take precedence over late running observations.
  for (const [status, label] of [['completed', '已完成'], ['failed', '失败'], ['unknown', '未知'], ['cancelled', '已取消']]) {
    const stored = Object.freeze({
      ...tool,
      status: 'completed',
      result: Object.freeze({ execution_id: 'execution-front', running: false, status, result: Object.freeze({ stdout: '已保存结果' }) }),
    })
    const before = JSON.stringify(stored)
    assert.equal(progressForTool(stored, snapshots), undefined)
    assert.equal(executionOutput(stored, snapshots), '已保存结果')
    assert.equal(toolState(stored, progressForTool(stored, snapshots)), label)
    assert.equal(JSON.stringify(stored), before)
  }
  const outputLookup = { ...tool, id: 'lookup', arguments: { execution_id: 'execution-front' } }
  assert.equal(progressForTool(outputLookup, snapshots), replacement)

  // Exercise the real GET parser with byte-split UTF-8 and heartbeat frames.
  const calls = []
  const events = []
  const signal = new AbortController().signal
  let observed = {}
  async function receiveStream(wire) {
    let controller
    const body = new ReadableStream({ start(value) { controller = value } })
    globalThis.fetch = async (url, options) => {
      calls.push({ url, options })
      return new Response(body, { headers: { 'Content-Type': 'text/event-stream' } })
    }
    const pending = aiApi.executionEvents('conversation', signal, (event) => {
      events.push(event)
      if (event.execution) observed = updateExecutionSnapshot(observed, event.execution)
    })
    const bytes = new TextEncoder().encode(wire)
    for (let index = 0; index < bytes.length; index++) controller.enqueue(bytes.subarray(index, index + 1))
    controller.close()
    return pending
  }
  const wire = ': heartbeat\n\n' + encodeSSE({ type: 'ready' }) + encodeSSE({ type: 'execution', execution: first })
  for (let connection = 0; connection < 2; connection++) {
    await assert.rejects(receiveStream(wire), (error) => error instanceof AIStreamError && error.status === undefined)
  }
  assert.deepEqual(events.map((event) => event.type), ['ready', 'execution', 'ready', 'execution'])
  assert.equal(executionOutput(tool, observed), '资产 <script>alert(1)</script>\n[stderr]\n警告 & 注意')
  assert.equal(Object.keys(observed).length, 1)
  const preserved = JSON.stringify(observed)
  const received = events.length
  globalThis.fetch = async (url, options) => {
    calls.push({ url, options })
    return new Response(JSON.stringify({ error: '目标不可访问' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
  }
  await assert.rejects(aiApi.executionEvents('conversation', signal, (event) => events.push(event)),
    (error) => error instanceof AIStreamError && error.status === 403 && error.message === '目标不可访问')
  await assert.rejects(receiveStream('data: {"type":"error","status":403,"error":"资源权限已撤销"}\n\n'),
    (error) => error instanceof AIStreamError && error.status === 403)
  assert.equal(events.length, received)
  assert.equal(JSON.stringify(observed), preserved)
  assert.equal(JSON.stringify(tool), originalTool)
  assert.equal(calls.length, 4)
  for (const { url, options } of calls) {
    assert.match(url, /\/api\/ai\/conversations\/conversation\/execution\/events$/)
    assert.equal(options.method ?? 'GET', 'GET')
    assert.equal(options.credentials, 'same-origin')
    assert.equal(options.signal, signal)
    assert.equal(options.body, undefined)
  }
  console.log('AI execution progress passed: closed tool output, completed process grouping, bounded snapshots, terminal precedence and GET-only SSE.')
} finally {
  globalThis.fetch = originalFetch
  await server.close()
}
