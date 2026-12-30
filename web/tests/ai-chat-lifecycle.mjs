import assert from 'node:assert/strict'
import { setImmediate as flushEvents } from 'node:timers/promises'
import { captureTurnEvents, verifyCompactionRecovery } from './ai-compaction-recovery.mjs'
import { verifyContextRing } from './ai-context-ring.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { afterOpeningProcess } from './ai-open-process.mjs'
import { createSSRApp, nextTick, reactive } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { ElPopover, ID_INJECTION_KEY, ZINDEX_INJECTION_KEY } from 'element-plus'
import { routeLocationKey } from 'vue-router'

const server = await createSSRTestServer()
const globals = {
  window: globalThis.window,
  fetch: globalThis.fetch,
  setTimeout: globalThis.setTimeout,
  clearTimeout: globalThis.clearTimeout,
}
let aiApi
let originalApi
let aiPreferencesApi
let originalPreferencesApi
const states = []
try {
  const { default: component } = await server.ssrLoadModule('/src/views/AIChatView.vue')
  const api = await server.ssrLoadModule('/src/apis/ai.ts')
  aiApi = api.aiApi
  originalApi = { ...aiApi }
  aiPreferencesApi = (await server.ssrLoadModule('/src/apis/preferences.ts')).aiPreferencesApi
  originalPreferencesApi = { ...aiPreferencesApi }
  aiPreferencesApi.get = async () => ({ running_input_mode: 'steer', version: '0' })
  globalThis.window = { addEventListener() {} }
  const timers = new Map()
  let nextTimer = 1
  globalThis.setTimeout = (callback) => {
    const id = nextTimer++
    timers.set(id, callback)
    return id
  }
  globalThis.clearTimeout = (id) => timers.delete(id)
  aiApi.execution = async () => ({ mode: 'request', mode_version: '1', operations: [] })
  aiApi.conversations = async () => ({ items: [] })
  aiApi.executionEvents = async () => {}
  aiApi.inputs = async () => []

  const dialogs = await server.ssrLoadModule('/src/utils/dialogs.ts')
  function acknowledgeAlert(expected) {
    assert.match(dialogs.activeDialog.value?.message ?? '', expected)
    dialogs.finishDialog(true)
    dialogs.dialogClosed()
  }

  function deferred() {
    let resolve
    let reject
    const promise = new Promise((accept, fail) => {
      resolve = accept
      reject = fail
    })
    return { promise, resolve, reject }
  }
  const turn = (id, pending = false) => ({
    id,
    status: 'completed',
    background_pending: pending,
    input: '',
    output: '',
    reasoning_summary: '',
  })
  async function fixture(options = {}) {
    timers.clear()
    let state
    const chatProps = reactive({ embedded: options.embedded ?? false, workspaceContext: [] })
    const app = createSSRApp({
      setup(props, context) {
        state = component.setup(chatProps, context)
        return () => null
      },
    })
    app.provide(routeLocationKey, { params: { conversationId: options.conversationId ?? 'new' }, query: options.query ?? {} })
    await renderToString(app)
    state.chatProps = chatProps
    states.push(state)
    state.current.value = { id: 'a', model_id: 'm', tool_version: 5 }
    state.models.value = [{ id: 'm', name: '测试模型', protocol: 'responses' }]
    state.modeVersion.value = '1'
    state.selectedModel.value = 'm'
    state.turns.value = [turn('old', true)]
    return state
  }
  function beginPoll(state, response) {
    aiApi.turns = () => response.promise
    state.schedulePoll()
    const [id, callback] = [...timers.entries()].at(-1)
    timers.delete(id)
    return callback()
  }
  const completedReply = () => new Response('data: {"type":"done"}\n\n')

  // Filtering and wrapping use the whole registry, including commands that share a prefix.
  {
    const { matchingChatCommands, moveCommandSelection } = await server.ssrLoadModule('/src/ai/chatCommands.ts')
    const commands = ['/compact', '/compare', '/clear', '/help'].map(name => ({ name }))
    const matches = input => matchingChatCommands(commands, input).map(command => command.name)
    assert.deepEqual(matches('/'), commands.map(command => command.name))
    assert.deepEqual(matches('/c'), ['/compact', '/compare', '/clear'])
    assert.deepEqual(matches('/com'), ['/compact', '/compare'])
    for (const input of ['', 'compact', 'run /compact', '/other', '/compact details', '/com\n']) {
      assert.deepEqual(matches(input), [])
    }
    assert.equal(moveCommandSelection(0, 1, 3), 1)
    assert.equal(moveCommandSelection(0, -1, 3), 2)
    assert.equal(moveCommandSelection(2, 1, 3), 0)
  }

  {
    const state = await fixture()
    const executed = []
    for (const name of ['/compare', '/clear', '/help']) {
      state.chatCommands.push({ name, run() { executed.push(name) } })
    }
    state.draftFocused.value = true
    state.input.value = '/c'
    const press = key => state.keydown({ key, preventDefault() {}, stopPropagation() {} })
    press('ArrowUp')
    assert.equal(state.selectedCommand.value, 2)
    press('ArrowDown')
    assert.equal(state.selectedCommand.value, 0)
    press('ArrowDown')
    press('Enter')
    assert.deepEqual(executed, ['/compare'])
  }

  for (const embedded of [false, true]) {
    const state = await fixture({ embedded })
    const previousFetch = globalThis.fetch
    const observations = []
    globalThis.fetch = captureTurnEvents(observations)
    state.models.value[0].version = '3'
    const saved = { ...turn('old'), input: '已保存的问题', status: 'failed', error: '模型响应不完整', error_code: 'model_response_incomplete' }
    state.turns.value = [saved]
    const auto = await renderChat(embedded, false, [{ ...turn('auto'), status: 'running', compacting: true }])
    const activityContent = /<div class="activity compaction-activity"[^>]*>([\s\S]*?)<\/div>/
    const automaticContent = auto.match(activityContent)?.[1]
    assert.match(automaticContent, /<svg[\s\S]+ai-activity-shimmer[^>]*>正在优化对话</)
    async function checkHistory(pending) {
      const context = {}
      const html = await renderChatState(embedded, () => state, context)
      const completed = !!state.turns.value[0].manual_compaction_activity
      assert.equal(context.modules.has('src/components/AIActivity.vue'), pending || completed)
      const thread = html.slice(html.indexOf('class="chat-thread"'), html.indexOf('class="composer-area"'))
      assert.deepEqual([...thread.matchAll(/data-turn-id="([^"]+)"/g)].map(match => match[1]), ['old'])
      assert.match(thread, /已保存的问题[\s\S]+模型响应不完整/)
      assert.doesNotMatch(thread, /\/compact/)
      assert.doesNotMatch(html, /正在压缩上下文/)
      assert.equal(html.split('正在优化对话').length - 1, pending ? 1 : 0)
      assert.equal(thread.split('已优化对话').length - 1, completed ? 1 : 0)
      assert.doesNotMatch(html.slice(html.indexOf('class="composer-area"')), /已优化对话|上下文已压缩/)
      if (pending) {
        assert.equal(thread.match(activityContent)?.[1], automaticContent)
        assert.ok(thread.indexOf('正在优化对话') > thread.indexOf('模型响应不完整'))
        assert.doesNotMatch(html, /上下文已压缩|没有需要压缩的上下文/)
      }
    }
    const summary = deferred()
    const requests = []
    aiApi.compact = id => { requests.push(id); return summary.promise }
    state.draftFocused.value = true
    state.input.value = '/com'
    assert.equal(state.commandMenuOpen.value, true)
    assert.deepEqual(state.commandMatches.value.map(command => command.name), ['/compact'])
    const key = (name, overrides = {}) => {
      let intercepted = false
      state.keydown({ key: name, preventDefault() { intercepted = true }, stopPropagation() {}, ...overrides })
      return intercepted
    }
    assert.equal(key('Enter', { isComposing: true }), false)
    assert.equal(key('Enter', { keyCode: 229, ctrlKey: true }), false)
    assert.equal(key('Enter', { shiftKey: true }), false)
    assert.equal(key('Escape'), true)
    assert.equal(state.commandMenuOpen.value, false)
    assert.equal(key('Enter'), false)
    assert.deepEqual(requests, [])
    state.input.value = '/compact'
    assert.equal(key('ArrowUp'), true)
    assert.equal(key('ArrowDown'), true)
    assert.equal(key('Enter'), true)
    await state.send()
    assert.deepEqual(requests, ['a'])
    await checkHistory(false)
    aiApi.turns = async () => [{ ...saved, manual_compaction_status: { status: 'running', compacted: false } }]
    summary.resolve({ status: 'running', through_turn_id: 'old', compacted: false })
    await flushEvents()
    await checkHistory(true)
    aiApi.turns = async () => [{
      ...saved, manual_compaction: { model_id: 'm', model_version: '3', context_tokens: 31 },
      manual_compaction_status: { status: 'completed', compacted: true },
      manual_compaction_activity: { duration_ms: 2500 },
    }]
    observations.at(-1).sync('old')
    await flushEvents()
    await checkHistory(false)
    assert.equal(state.input.value, '')
    assert.equal(state.turns.value.length, 1)
    assert.equal(state.contextTokens.value, 31)
    assert.equal(state.contextEstimated.value, true)
    // The covered checkpoint survives a later turn that has no fresh measurement.
    state.turns.value = JSON.parse(JSON.stringify(state.turns.value))
    assert.equal(state.contextTokens.value, 31)
    state.models.value[0].version = '4'
    assert.notEqual(state.contextTokens.value, 31)
    state.models.value[0].version = '3'
    state.turns.value.push(turn('next'))
    assert.equal(state.contextTokens.value, 31)
    state.turns.value.pop()
    assert.equal(state.commandNotice.value, '')
    state.input.value = '/compact'
    aiApi.compact = async () => ({ status: 'completed', compacted: false, through_turn_id: 'old' })
    await state.send()
    assert.match(state.commandNotice.value, /没有需要压缩/)
    assert.equal(state.turns.value[0].manual_compaction_status.compacted, true)
    assert.equal(state.contextReading.value.tokens, 31)
    assert.equal(observations.length, 1)
    const failure = deferred()
    aiApi.compact = () => failure.promise
    state.input.value = '/compact'
    const failing = state.send()
    await checkHistory(false)
    failure.reject({ response: { status: 400, data: { code: 'invalid_request' } } })
    await failing
    await checkHistory(false)
    assert.equal(state.input.value, '/compact')
    assert.match(state.error.value, /压缩失败/)
    state.turns.value[0].status = 'running'
    await state.send()
    assert.equal(state.input.value, '/compact')
    assert.equal(state.userMessages.value.length, 0)
    state.current.value = undefined
    state.turns.value = []
    await state.send()
    assert.equal(state.current.value, undefined)
    assert.match(state.commandNotice.value, /没有需要压缩/)
    globalThis.fetch = previousFetch
  }

  await verifyCompactionRecovery({ fixture, turn, aiApi, deferred, timers })
  await verifyContextRing({ fixture, turn, aiApi })

  // The temporary server title has the same text a user can intentionally choose.
  {
    const state = await fixture()
    state.current.value = undefined
    assert.equal(state.conversationTitle.value, '')
    state.current.value = { id: 'a', model_id: 'm', title: '新对话', title_generated: false }
    assert.equal(state.conversationTitle.value, '')
    const { applyAccountLocale } = await server.ssrLoadModule('/src/i18n/index.ts')
    const pending = state.current.value
    const chosen = { ...pending, id: 'b', title_generated: true }
    state.conversations.value = [pending, chosen]
    for (const [language, label] of [['en-US', 'New chat'], ['zh-TW', '新對話'], ['zh-CN', '新聊天']]) {
      applyAccountLocale(language)
      assert.equal(state.historyTitle(pending), label)
      assert.equal(state.historyTitle(chosen), '新对话')
      state.search.value = label
      assert.deepEqual(state.filtered.value.map(item => item.id), ['a'])
    }
    state.search.value = ''
    state.current.value.title_generated = true
    assert.equal(state.conversationTitle.value, '新对话')
    state.current.value.title = '核对服务配置'
    state.toggleHistory()
    assert.equal(state.historyVisible.value, false)
    assert.equal(state.conversationTitle.value, '核对服务配置')
    state.toggleHistory()
    assert.equal(state.historyVisible.value, true)
    assert.equal(state.conversationTitle.value, '核对服务配置')
  }

  // Old saved usage still supplies a numeric estimate and the sub-one-percent display.
  {
    const state = await fixture()
    state.models.value[0].max_context_tokens = 10000
    state.turns.value = []
    assert.match(state.contextHeading.value, /草稿估算/)
    assert.equal(state.contextPercent.value, 0)
    const legacy = { ...turn('used'), model_id: 'm', usage: { context_tokens: 100 } }
    state.turns.value = [legacy]
    assert.equal(state.contextHeading.value, '上下文使用量（估算）')
    assert.equal(state.contextTokens.value, 100)
    assert.equal(state.contextPercent.value, 1)
    state.turns.value[0].usage.context_tokens = 5
    assert.equal(state.contextUnderOnePercent.value, true)
    state.models.value[0].max_context_tokens = 0
    assert.equal(state.contextMaximum.value, 0)
  }

  // Clear a disconnected original and fetch a whole snapshot before resuming.
  {
    const state = await fixture()
    const previousFetch = globalThis.fetch
    const previousTurns = aiApi.turns
    try {
      state.turns.value = [{ ...turn('observed'), status: 'running', sequence: 4, phase: 'reasoning', public_thinking: '当时的原文' }]
      const requests = []
      globalThis.fetch = async url => {
        requests.push(url)
        throw new TypeError('disconnected')
      }
      await state.resumeTurn('a', state.turns.value[0], 4)
      assert.equal(state.turns.value[0].public_thinking, undefined)
      let snapshots = 0
      aiApi.turns = async () => {
        snapshots++
        return [turn('observed')]
      }
      const [id, refresh] = [...timers.entries()].at(-1)
      timers.delete(id)
      await refresh()
      assert.equal(snapshots, 1)
      assert.equal(requests.length, 1)
      assert.equal(state.turns.value[0].status, 'completed')
    } finally {
      aiApi.turns = previousTurns
      globalThis.fetch = previousFetch
    }
  }

  // A sync marker replaces the authorized snapshot without blanking a published title during the GET.
  {
    const state = await fixture()
    const previousFetch = globalThis.fetch
    const previousTurns = aiApi.turns
    try {
      const summary = { type: 'reasoning', summary_state: 'done', text: '核对服务' }
      state.turns.value = [{ ...turn('t'), phase: 'waiting', status: 'running', sequence: 4, segments: [summary] }]
      const started = deferred()
      const result = deferred()
      aiApi.turns = () => { started.resolve(); return result.promise }
      globalThis.fetch = async () => new Response('data: {"type":"sync","turn_id":"t","sequence":5}\n\n')
      const read = state.resumeTurn('a', state.turns.value[0], 4)
      await started.promise
      assert.equal(state.turns.value[0].segments[0].summary_state, 'done')
      result.resolve([turn('t')])
      await read
      assert.equal(state.turns.value[0].status, 'completed')
    } finally {
      globalThis.fetch = previousFetch
      aiApi.turns = previousTurns
    }
  }

  // POST and resumed GET events use the same reducer. A completed summary
  // stays separate from the next one even when no tool or text intervenes.
  {
    const state = await fixture()
    const live = { ...turn('live'), status: 'running', segments: [] }
    const apply = event => state.applyDisplayEvent(live, event)
    apply({ type: 'reasoning', phase: 'reasoning', text: 'unmarked' })
    apply({ type: 'reasoning', summary_state: 'streaming', text: 'First' })
    apply({ type: 'reasoning', summary_state: 'done', text: ' summary' })
    apply({ type: 'summary_done', summary_state: 'done' })
    apply({ type: 'reasoning', summary_state: 'done', text: 'Second summary' })
    apply({ type: 'summary_done', summary_state: 'done' })
    apply({ type: 'text', phase: 'output', text: 'Answer' })
    assert.deepEqual(live.segments.map(part => [part.type, part.text]), [
      ['reasoning', 'First summary'], ['reasoning', 'Second summary'], ['text', 'Answer'],
    ])
    assert.equal(live.reasoning_summary, 'First summarySecond summary')
    assert.deepEqual(live.segments.slice(0, 2).map(part => part.summary_state), ['done', 'done'])
    const publicText = { ...turn('deepseek'), status: 'running', segments: [] }
    const receive = event => state.applyDisplayEvent(publicText, event)
    receive({ type: 'thinking', phase: 'reasoning', text: '公开' })
    receive({ type: 'thinking', phase: 'reasoning', text: '原文' })
    assert.equal(publicText.public_thinking, '公开原文')
    assert.deepEqual(publicText.segments, [])
    assert.equal(publicText.reasoning_summary, '')
    receive({ type: 'thinking_done', phase: 'waiting' })
    assert.equal(publicText.public_thinking, undefined)
    assert.equal(publicText.phase, 'waiting')
    for (const event of [{ type: 'tool' }, { type: 'text', phase: 'output', text: '结果' }, { type: 'done' }]) {
      receive({ type: 'thinking', phase: 'reasoning', text: '新块原文' })
      receive(event)
      assert.equal(publicText.public_thinking, undefined)
    }
  }

  // Reconnects accept only contiguous public deltas for this exact turn. A gap
  // or a sync frame requests a fresh snapshot without dispatching another POST.
  {
    const delta = (sequence, turn_id = 't') => ({ type: 'text', sequence, turn_id, text: 'x' })
    for (const frames of [
      [delta(4), delta(5), delta(5), delta(6), { type: 'sync', turn_id: 't' }],
      [delta(5), delta(6), delta(8)],
      [delta(5), delta(6), delta(7, 'other')],
    ]) {
      globalThis.fetch = async (url, options) => {
        assert.ok(url.endsWith('/conversations/a/turns/t/events?after=4'))
        assert.equal(options.body, undefined)
        assert.ok(!options.method || options.method === 'GET')
        return new Response(frames.map(frame => `data: ${JSON.stringify(frame)}\n\n`).join(''))
      }
      const received = []
      await api.observeAITurn('a', 't', 4, new AbortController().signal, event => received.push(event.sequence))
      assert.deepEqual(received, [5, 6])
    }
  }

  const inputMessage = (id, mode = 'steer', status = 'pending') => ({
    id, mode, status, content: '补充要求', target_turn_id: 'running', created_at: '2026-10-29T12:00:00Z',
  })

  const workspaceTarget = () => ({ kind: 'host', id: '123456789', name: '本地 Agent', transport: 'agent' })
  const attachment = () => ({ id: 'draft-context', reference: { kind: 'terminal_excerpt', source: workspaceTarget(), text: 'selected-output-marker' } })

  // An existing executable conversation needs a verified mode before sending.
  {
    const state = await fixture()
    state.turns.value = []
    state.input.value = '保留这个草稿'
    state.modeVersion.value = undefined
    let calls = 0
    globalThis.fetch = async () => { calls++; return completedReply() }
    await state.send()
    assert.equal(calls, 0)
    assert.equal(state.input.value, '保留这个草稿')
    assert.equal(state.modeUnknown.value, true)
    await state.refreshExecution()
    assert.equal(state.modeUnknown.value, false)
    globalThis.fetch = async (_, opts) => {
      assert.equal(JSON.parse(opts.body).expected_mode_version, '1')
      return new Response('{"code":"execution_mode_changed","error":"审批方式已变化"}', { status: 409 })
    }
    aiApi.execution = async () => ({ mode: 'full', mode_version: '2', operations: [] })
    await state.send()
    assert.equal(state.input.value, '保留这个草稿')
    assert.equal(state.executionMode.value, 'full')
    aiApi.execution = async () => ({ mode: 'request', mode_version: '1', operations: [] })
  }

  // Steering belongs to the running turn; a queued turn binds the visible mode.
  for (const mode of ['steer', 'queue']) {
    const state = await fixture()
    state.turns.value = [{ ...turn('running'), status: 'running', execution_mode: 'request' }]
    state.input.value = '检查这台机器'
    state.inputMode.value = mode
    state.modeVersion.value = '7'
    state.executionMode.value = 'review'
    let posted
    aiApi.sendInput = async (_, data) => {
      posted = data
      return inputMessage(data.request_id, mode)
    }
    await state.sendRunningInput()
    assert.equal(posted.expected_mode_version, mode === 'queue' ? '7' : undefined)
  }

  // A new selection replaces the preview without overwriting the draft.
  {
    const state = await fixture({ embedded: true })
    state.input.value = '保留我的问题'
    state.chatProps.workspaceContext = [attachment()]
    const next = attachment()
    next.reference.text = 'later terminal output'
    state.chatProps.workspaceContext = [next]
    assert.equal(state.input.value, '保留我的问题')
    assert.equal(state.workspaceAttachments.value[0].reference.text, 'later terminal output')
    state.chatProps.workspaceContext = []
    assert.equal(state.workspaceAttachments.value.length, 0)
  }

  // One user message carries the attached snapshot. The next draft follows the workspace.
  {
    const state = await fixture()
    state.turns.value = [turn('idle')]
    state.input.value = '解释这个输出'
    state.chatProps.workspaceContext = [attachment()]
    let body
    globalThis.fetch = async (url, options) => {
      body = JSON.parse(options.body)
      return completedReply()
    }
    await state.send()
    assert.equal(body.content, '解释这个输出')
    assert.deepEqual(body.references, [attachment().reference])
    assert.equal(state.input.value, '')
    assert.equal(state.workspaceAttachments.value.length, 1)
  }

  // Admission failure preserves the original draft and attachment separately.
  {
    const state = await fixture()
    state.turns.value = [turn('idle')]
    state.input.value = '解释这个输出'
    state.chatProps.workspaceContext = [attachment()]
    globalThis.fetch = async () => { throw new Error('connection lost') }
    aiApi.turns = async () => [turn('idle')]
    await state.send()
    assert.equal(state.input.value, '解释这个输出')
    assert.equal(state.workspaceAttachments.value[0].reference.text, 'selected-output-marker')
  }

  // Unknown running-input results retain the exact composed body and key.
  {
    const state = await fixture()
    state.turns.value = [{ ...turn('running'), status: 'running' }]
    state.input.value = '继续检查'
    state.chatProps.workspaceContext = [attachment()]
    const attempts = []
    aiApi.sendInput = async (id, data) => {
      attempts.push(JSON.parse(JSON.stringify(data)))
      throw { response: { status: 503, data: { code: 'input_outcome_unknown' } } }
    }
    await state.sendRunningInput()
    assert.equal(state.inputUncertain.value, true)
    assert.equal(state.workspaceAttachments.value.length, 1)
    const replacement = attachment()
    replacement.reference = { kind: 'target', target: { kind: 'host', id: '2', name: 'DSM' } }
    state.chatProps.workspaceContext = [replacement]
    assert.equal(state.workspaceAttachments.value[0].reference.text, 'selected-output-marker')
    state.input.value = 'a later draft must not rewrite the receipt'
    await state.sendRunningInput()
    assert.deepEqual(attempts[1], attempts[0])
    assert.equal(attempts[0].content, '继续检查')
    assert.deepEqual(attempts[0].references, [attachment().reference])
  }

  // A late failed request cannot restore the previous account's attachment.
  {
    const state = await fixture()
    state.user.value = { id: 'original-owner' }
    state.turns.value = [turn('idle')]
    state.input.value = '原账号的草稿'
    state.chatProps.workspaceContext = [attachment()]
    const response = deferred()
    globalThis.fetch = () => response.promise
    const sending = state.send()
    state.user.value = { id: 'next-owner' }
    state.chatProps.workspaceContext = []
    response.reject(new Error('late failure'))
    await sending
    assert.equal(state.workspaceAttachments.value.length, 0)
    assert.equal(state.input.value, '')
    state.user.value = null
  }

  // Switching a conversation retains the current workspace context.
  {
    const state = await fixture()
    state.chatProps.workspaceContext = [attachment()]
    aiApi.turns = async () => []
    await state.select({ id: 'another', model_id: 'm', tool_version: 8 })
    assert.equal(state.workspaceAttachments.value.length, 1)
  }

  // Generated titles update the open chat without replacing local settings or drafts.
  {
    const state = await fixture({ embedded: true })
    state.current.value = { ...state.current.value, title: '新对话', title_generated: false, reasoning: 'high', thinking_budget: 1200 }
    const current = state.current.value
    state.reasoning.value = 'high'
    state.thinkingBudget.value = 1200
    state.input.value = '尚未发送的问题'
    state.chatProps.workspaceContext = [attachment()]
    aiApi.conversations = async () => ({ items: [{ ...current, title: '生成的会话名称', title_generated: true, model_id: 'server-model', reasoning: 'low', thinking_budget: 0 }] })
    await state.refreshConversations()
    assert.equal(state.current.value, current)
    assert.equal(state.current.value.title, '生成的会话名称')
    assert.equal(state.current.value.title_generated, true)
    assert.equal(state.current.value.model_id, 'm')
    assert.equal(state.current.value.reasoning, 'high')
    assert.equal(state.current.value.thinking_budget, 1200)
    assert.equal(state.reasoning.value, 'high')
    assert.equal(state.thinkingBudget.value, 1200)
    assert.equal(state.input.value, '尚未发送的问题')
    assert.equal(state.workspaceAttachments.value.length, 1)
  }

  // An older list response cannot overwrite the latest generated title.
  {
    const state = await fixture({ embedded: true })
    state.current.value.title = '新对话'
    const older = deferred()
    const newer = deferred()
    let request = 0
    aiApi.conversations = () => request++ ? newer.promise : older.promise
    const oldRefresh = state.refreshConversations()
    const newRefresh = state.refreshConversations()
    newer.resolve({ items: [{ ...state.current.value, title: '最新标题', title_generated: true }] })
    await newRefresh
    older.resolve({ items: [{ ...state.current.value, title: '旧标题', title_generated: false }] })
    await oldRefresh
    assert.equal(state.current.value.title, '最新标题')
    assert.equal(state.conversations.value[0].title, '最新标题')
  }

  // A successful rename invalidates title reads started before that edit.
  {
    const state = await fixture({ embedded: true })
    state.current.value.title = '新对话'
    state.conversations.value = [{ ...state.current.value }]
    const history = deferred()
    aiApi.conversations = () => history.promise
    aiApi.update = async () => {}
    const refreshing = state.refreshConversations()
    const renaming = state.conversationAction('rename', state.conversations.value[0])
    const dialogs = await server.ssrLoadModule('/src/utils/dialogs.ts')
    dialogs.finishDialog(true, '人工会话名称')
    await renaming
    dialogs.dialogClosed()
    history.resolve({ items: [{ ...state.current.value, title: '迟到的旧标题', title_generated: true }] })
    await refreshing
    assert.equal(state.historyLoading.value, false)
    assert.equal(state.current.value.title, '人工会话名称')
    assert.equal(state.conversations.value[0].title, '人工会话名称')
  }

  // A list refresh while the prompt is open must not detach the renamed row.
  {
    const state = await fixture({ embedded: true })
    state.current.value.title = '新对话'
    state.conversations.value = [{ ...state.current.value }]
    const item = state.conversations.value[0]
    const updates = []
    aiApi.update = async (id, data) => { updates.push({ id, data }) }
    const renaming = state.conversationAction('rename', item)
    aiApi.conversations = async () => ({ items: [{ ...item, title: '后台生成标题', title_generated: true }] })
    await state.refreshConversations()
    const refreshedItem = state.conversations.value[0]
    assert.notEqual(refreshedItem, item)
    const dialogs = await server.ssrLoadModule('/src/utils/dialogs.ts')
    dialogs.finishDialog(true, '确认的新名称')
    await renaming
    dialogs.dialogClosed()
    assert.deepEqual(updates, [{ id: item.id, data: { title: '确认的新名称' } }])
    assert.equal(state.current.value.title, '确认的新名称')
    assert.equal(state.conversations.value[0], refreshedItem)
    assert.equal(refreshedItem.title, '确认的新名称')
    assert.equal(refreshedItem.title_generated, true)
  }
  aiApi.conversations = async () => ({ items: [] })

  function renderChat(embedded, loading, turns = [], operations = [], draft = '', ssrContext = {}) {
    return renderChatState(embedded, (props, context) => {
      const state = component.setup(props, context)
      state.loading.value = loading
      state.input.value = draft
      state.turns.value = turns
      state.operations.value = operations
      if (operations.length) state.current.value = { id: 'a', model_id: 'm', tool_version: 5 }
      states.push(state)
      return state
    }, ssrContext)
  }

  function renderChatState(embedded, setup, ssrContext = {}) {
    const app = createSSRApp({ ...component, setup }, { embedded })
    app.component('ElPopover', ElPopover)
    app.provide(ID_INJECTION_KEY, { prefix: 0, current: 0 })
    app.provide(ZINDEX_INJECTION_KEY, { current: 0 })
    app.directive('loading', { getSSRProps: () => ({}) })
    app.config.warnHandler = () => {}
    return renderToString(app, ssrContext)
  }

  // Initial loading cannot switch the embedded chat before its attachment drains.
  for (const loading of [true, false]) {
    const ssrContext = {}
    const html = await renderChat(true, loading, [], [], '', ssrContext)
    assert.doesNotMatch(html, /class="embedded-chat-actions"/)
    const toolbar = ssrContext.teleports?.['#workspace-copilot-tools']
    const actions = toolbar?.match(/<div class="embedded-chat-actions"[^>]*>([\s\S]*?)<\/div>/)?.[1]
    assert.ok(actions)
    const buttons = [...actions.matchAll(/<button\b[^>]*>/g)]
    assert.equal(buttons.length, 2)
    assert.equal(buttons.every(([button]) => /\sdisabled(?:\s|>|=)/.test(button)), loading)
  }

  // Chat and Copilot always show terminal states. Usage and duration follow
  // the same account display preference in both views.
  const { useAppearance } = await server.ssrLoadModule('/src/stores/appearance.ts')
  const { showAIOutputDetails } = useAppearance()
  for (const embedded of [false, true]) {
    const turns = ['completed', 'cancelled', 'failed', 'interrupted', 'running'].map(status => ({
      ...turn(status), status, phase: status === 'running' ? 'waiting' : undefined,
      source: status === 'completed' ? 'execution' : 'user',
      usage: { reported: false },
      error: status === 'failed' || status === 'cancelled' ? 'recorded public message' : '',
      error_code: { failed: 'model_request_failed', cancelled: 'turn_stopped' }[status],
      error_http_status: status === 'failed' ? 503 : undefined,
      created_at: '2026-10-25T10:00:00Z', finished_at: '2026-10-25T10:00:12Z',
    }))
    const html = await renderChat(embedded, false, turns)
    const replies = [...html.matchAll(/<article class="message assistant-message"[^>]*>([\s\S]*?)<\/article>/g)]
    assert.equal(replies.length, turns.length)
    for (const [, reply] of replies) assert.doesNotMatch(reply, /OpsCairn|message-label|running-label/)
    assert.equal(html.split('思考中').length - 1, 1)
    assert.doesNotMatch(html, /用时 12 秒|用量未返回|tok\/s/)
    assert.match(replies[1][1], /已停止/)
    assert.doesNotMatch(replies[1][1], /turn-error/)
    assert.match(replies[2][1], /模型请求失败（HTTP 503）/)
    assert.doesNotMatch(html, /recorded public message/)
    showAIOutputDetails.value = true
    const detailed = await renderChat(embedded, false, turns)
    assert.match(detailed, /用时 12 秒/)
    assert.doesNotMatch(detailed, /用量未返回|tok\/s|缓存读取|缓存写入/)
    const usage = {
      reported: true, input_tokens: 110, output_tokens: 10, model_duration_ms: 2000,
      cache_read_reported: true, cache_read_tokens: 0, cache_write_reported: false,
    }
    const metered = await renderChat(embedded, false, [{ ...turns[0], usage }])
    assert.match(metered, /缓存读取 0/)
    assert.match(metered, /5.0 tok\/s/)
    assert.doesNotMatch(metered, /缓存写入/)
    const partial = await renderChat(embedded, false, [{ ...turns[0], usage: { ...usage, reported_requests: 1, model_requests: 2 } }])
    assert.match(partial, /仅含已上报用量/)
    assert.doesNotMatch(partial, /tok\/s/)
    showAIOutputDetails.value = false
  }

  // Manual compactions remain after their covered turn when the conversation grows.
  for (const embedded of [false, true]) {
    const history = [
      { ...turn('first'), manual_compaction_activity: { duration_ms: 7000 } },
      turn('middle'),
      { ...turn('second'), manual_compaction_activity: { duration_ms: 12000 } },
      { ...turn('failed'), manual_compaction_status: { status: 'failed', compacted: false, error_code: 'model_request_failed' } },
      { ...turn('noop'), manual_compaction_status: { status: 'completed', compacted: false } },
      turn('later'),
    ]
    const html = await renderChat(embedded, false, history)
    const positions = [...html.matchAll(/data-(turn-id|through-turn-id)="([^"]+)"/g)]
    assert.deepEqual(positions.map(([, kind, id]) => [kind, id]), [
      ['turn-id', 'first'], ['through-turn-id', 'first'], ['turn-id', 'middle'],
      ['turn-id', 'second'], ['through-turn-id', 'second'], ['turn-id', 'failed'],
      ['turn-id', 'noop'], ['turn-id', 'later'],
    ])
    assert.match(html.slice(positions[1].index, positions[2].index), /已用时 7 秒[\s\S]+已优化对话/)
    assert.match(html.slice(positions[4].index, positions[5].index), /已用时 12 秒[\s\S]+已优化对话/)
    assert.equal(html.split('已优化对话').length - 1, 2)
    const legacy = await renderChat(embedded, false, [{ ...turn('legacy'), manual_compaction_activity: {} }])
    assert.match(legacy, /已优化对话/)
    assert.doesNotMatch(legacy, /已用时|compaction-duration/)
  }

  // Each automatic compaction occupies its original process position, including after reload.
  const { default: turnContent } = await server.ssrLoadModule('/src/components/AITurnContent.vue')
  const renderOpenedTurn = item => renderToString(createSSRApp(afterOpeningProcess(turnContent), {
    turn: item, resourceNames: {}, executionProgress: {},
  }))
  for (const embedded of [false, true]) {
    const state = await fixture({ embedded })
    const live = { ...turn('compact'), status: 'running', usage: {} }
    const apply = event => state.applyDisplayEvent(live, event)
    apply({ type: 'reasoning', summary_state: 'done', text: '检查调度' })
    apply({ type: 'compacting' })
    const active = await renderChat(embedded, false, [live])
    assert.equal(active.split('正在优化对话').length - 1, 1)
    assert.doesNotMatch(active, /检查调度|思考中|上下文已压缩/)
    const failed = await renderChat(embedded, false, [{ ...live, status: 'failed' }])
    assert.doesNotMatch(failed, /正在优化对话|上下文已压缩/)
    apply({ type: 'compacted', phase: 'waiting' })
    live.tools = [{ id: 'assets', name: 'asset_list', arguments: {}, status: 'completed' }]
    live.segments.push({ type: 'tool', tool_id: 'assets' })
    apply({ type: 'compacting' })
    apply({ type: 'compacted', phase: 'waiting' })
    assert.deepEqual(live.segments.map(item => item.type), ['reasoning', 'compacted', 'tool', 'compacted'])
    const saved = { ...live, status: 'completed', usage: { compacted: true } }
    const restored = await renderChat(embedded, false, [saved])
    assert.match(restored, /查看过程/)
    assert.doesNotMatch(restored, /上下文已压缩|class="activity-heading"/)
    assert.doesNotMatch(restored, /正在优化对话|ai-activity-shimmer/)
    const opened = await renderOpenedTurn(saved)
    assert.equal(opened.split('上下文已压缩').length - 1, 2)
    assert.match(opened, /上下文已压缩[\s\S]*class="activity-heading"[\s\S]*上下文已压缩/)
    const legacy = await renderOpenedTurn({ ...saved, segments: [] })
    assert.equal(legacy.split('上下文已压缩').length - 1, 1)
  }

  // Only a tool with a matching actionable card waits for human approval.
  {
    const tool = { id: 'pending-tool', name: 'asset_execute_shell', status: 'running', arguments: { command: 'pwd' } }
    const operation = {
      id: 'request', tool_id: tool.id, status: 'prepared', decision: 'pending',
      mode: 'request', action: 'execute_shell', target: '测试机', request: tool.arguments,
    }
    const state = await fixture()
    state.operations.value = [
      operation,
      { ...operation, id: 'other', tool_id: 'foreign' },
      { ...operation, id: 'auto', tool_id: 'reviewed', review: { status: 'reviewing' } },
      { ...operation, id: 'done', tool_id: 'done', status: 'completed', decision: 'allowed' },
    ]
    const tools = [tool, { ...tool, id: 'reviewed' }, { ...tool, id: 'done' }]
    assert.deepEqual(state.turnPendingToolIds({ tools }), [tool.id])
    for (const phase of ['tool', 'waiting']) {
      const item = { ...turn('running'), status: 'running', phase, tools: [tool] }
      const html = await renderChat(true, false, [item], [operation])
      const activity = html.match(/<article class="message assistant-message"[^>]*>([\s\S]*?)<\/article>/)?.[1]
      assert.match(activity, /等待批准/)
      assert.doesNotMatch(activity, /ai-activity-shimmer|正在等待模型响应|思考中/)
      assert.match(html, /允许一次/)
    }
    for (const embedded of [false, true]) {
      const queued = { ...operation, id: 'second', tool_id: 'second-tool', request: { command: 'hostname' } }
      const html = await renderChat(embedded, false, [], [queued, operation])
      assert.equal(html.split('允许一次').length - 1, 1)
      assert.match(html, /aria-label="上一项请求"[^>]*disabled/)
      assert.match(html, /aria-label="下一项请求"/)
      assert.match(html, /1 \/ 2/)
      assert.match(html, />pwd<\/pre>/)
      assert.doesNotMatch(html, />hostname<\/pre>/)
      assert.match(html, /room-for-review/)
      assert.match(html, /approval-input-actions/)
      const withDraft = await renderChat(embedded, false, [], [operation], '补充检查项')
      assert.match(withDraft, /补充检查项/)
      assert.doesNotMatch(withDraft, /room-for-review|approval-input-actions/)
    }
  }

  // An affirmative decision closes either entry point before the POST settles.
  {
    const execution = aiApi.execution
    const decide = aiApi.decide
    const decidePersonalAccess = aiApi.decidePersonalAccess
    const turns = aiApi.turns
    const fetch = globalThis.fetch
    const approval = {
      id: 'operation', tool_id: 'tool', action: 'execute_shell', digest: 'sealed-request',
      status: 'prepared', decision: 'pending', request: { command: 'pwd' },
    }
    const snapshot = (...operations) => ({ mode: 'request', mode_version: '1', operations })
    try {
      for (const embedded of [false, true]) {
        const state = await fixture({ embedded })
        const operation = embedded ? { ...approval, action: 'personal_request_access' } : approval
        const items = [{ path: '/notes', directory: false, version: 'one' }]
        const response = deferred()
        const requests = []
        aiApi.decide = (...args) => { requests.push(args); return response.promise }
        aiApi.decidePersonalAccess = (...args) => { requests.push(args); return response.promise }
        state.operations.value = [operation]
        assert.equal(state.pendingDecisions.value.length, 1)
        const submission = state.decide(operation, true, items)
        assert.deepEqual(state.pendingDecisions.value, [])
        assert.equal(state.operations.value[0].decision, 'pending')
        await state.decide(operation, false)
        assert.deepEqual(requests, [embedded ? ['a', operation.tool_id, true, items] : ['a', operation, true]])

        const lateRead = deferred()
        aiApi.execution = () => lateRead.promise
        const reading = state.refreshExecution()
        const completed = { ...operation, status: 'completed', decision: 'allowed' }
        aiApi.execution = async () => embedded ? snapshot() : snapshot(completed)
        response.resolve()
        await submission
        lateRead.resolve(snapshot(operation))
        await reading
        assert.deepEqual(state.pendingDecisions.value, [])
        assert.deepEqual(state.operations.value, embedded ? [] : [completed])
      }

      {
        const state = await fixture()
        state.turns.value = []
        state.input.value = '查询状态'
        let stream
        globalThis.fetch = async () => new Response(new ReadableStream({ start(controller) { stream = controller } }))
        const event = value => stream.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(value)}\n\n`))
        const send = state.send()
        await new Promise(resolve => setImmediate(resolve))
        event({ type: 'start', turn: { ...turn('approving'), status: 'running' } })
        event({ type: 'approval', approval })
        await new Promise(resolve => setImmediate(resolve))
        assert.deepEqual(state.pendingDecisions.value, [approval])
        const completed = { ...approval, status: 'completed', decision: 'allowed' }
        aiApi.decide = async () => {}
        aiApi.execution = async () => snapshot(completed)
        await state.decide(approval, true)
        event({ type: 'approval', approval })
        await new Promise(resolve => setImmediate(resolve))
        assert.deepEqual(state.operations.value, [completed], 'A delayed stream event cannot restore an approved request')
        assert.deepEqual(state.pendingDecisions.value, [])
        event({ type: 'done', turn: turn('approving') })
        stream.close()
        await send
        assert.equal(state.decisionSubmissions.size, 0)
      }

      const state = await fixture()
      state.operations.value = [approval]
      aiApi.decide = async () => { throw { response: { status: 409, data: { error: '决定未被接受' } } } }
      aiApi.execution = async () => snapshot(approval)
      await state.decide(approval, true)
      assert.equal(state.error.value, '决定未被接受')
      assert.deepEqual(state.pendingDecisions.value, [approval])

      let requests = 0
      aiApi.decide = async () => { requests++; throw new TypeError('response lost') }
      await state.decide(approval, true)
      assert.equal(state.decisionOutcomeUnknown.value, true)
      assert.deepEqual(state.pendingDecisions.value, [])
      await state.decide(approval, true)
      assert.equal(requests, 1, 'A pending snapshot does not settle an uncertain POST')

      aiApi.turns = async () => []
      aiApi.execution = async id => id === 'a' ? snapshot(approval) : snapshot()
      const conversation = state.current.value
      await state.select({ ...conversation, id: 'b' })
      assert.equal(state.decisionOutcomeUnknown.value, false)
      await state.select(conversation)
      assert.equal(state.decisionOutcomeUnknown.value, true)
      assert.deepEqual(state.pendingDecisions.value, [])
      aiApi.execution = async () => snapshot({ ...approval, status: 'running', decision: 'allowed' })
      await state.refreshExecution()
      assert.equal(state.decisionOutcomeUnknown.value, false)
      assert.deepEqual(state.pendingDecisions.value, [])
      assert.equal(state.decisionSubmissions.size, 0)
    } finally {
      Object.assign(aiApi, { execution, decide, decidePersonalAccess, turns })
      globalThis.fetch = fetch
    }
  }

  // A new draft is independent of the sidebar in both entrances. Models alone gate its first send.
  for (const embedded of [false, true]) {
    const state = await fixture({ embedded })
    const available = [...state.models.value]
    const oldModels = aiApi.models
    const oldConversations = aiApi.conversations
    const models = deferred()
    const history = deferred()
    aiApi.models = () => models.promise
    aiApi.conversations = () => history.promise
    state.current.value = undefined
    state.turns.value = []
    state.models.value = []
    state.selectedModel.value = ''
    const loading = state.load()
    state.input.value = '稍后检查配置'
    await state.chooseMode('review')
    assert.equal(state.loading.value, false)
    assert.equal(state.composerActionDisabled.value, true)
    models.resolve(available)
    await loading
    assert.equal(state.historyLoading.value, true)
    assert.equal(state.composerActionDisabled.value, false)
    history.reject(new Error('list unavailable'))
    await nextTick()
    assert.equal(state.historyFailed.value, true)
    assert.equal(state.composerActionDisabled.value, false)
    assert.equal(state.input.value, '稍后检查配置')
    assert.equal(state.executionMode.value, 'review')
    Object.assign(aiApi, { models: oldModels, conversations: oldConversations })
  }
  // An unresolved or unavailable chat link never sends to a new conversation.
  {
    const state = await fixture({ conversationId: '999' })
    const oldModels = aiApi.models
    const oldConversations = aiApi.conversations
    const history = deferred()
    aiApi.models = async () => [...state.models.value]
    aiApi.conversation = () => history.promise
    state.current.value = undefined
    state.turns.value = []
    state.input.value = '此会话中的后续请求'
    const opening = state.load()
    assert.equal(state.loading.value, true)
    assert.equal(state.composerActionDisabled.value, true)
    history.reject(new Error('not found'))
    await opening
    aiApi.conversation = originalApi.conversation
    assert.equal(state.loading.value, false)
    assert.equal(state.conversationFailed.value, true)
    assert.equal(state.composerActionDisabled.value, true)
    Object.assign(aiApi, { models: oldModels, conversations: oldConversations })
  }

  // A deep link can only choose a conversation returned for this account.
  {
    const state = await fixture({ conversationId: '123' })
    state.current.value = undefined
    aiApi.conversation = async id => {
      if (id !== '123') throw new Error('not found')
      return { id, model_id: 'm', tool_version: 8, archived: false }
    }
    const opened = []
    aiApi.turns = async id => { opened.push(id); return [] }
    await state.selectRequestedConversation()
    assert.deepEqual(opened, ['123'])
    assert.equal(state.currentConversationId.value, '123')
    const foreign = await fixture({ conversationId: '456' })
    aiApi.conversations = async () => ({ items: [] })
    await foreign.selectRequestedConversation()
    aiApi.conversation = originalApi.conversation
    assert.deepEqual(opened, ['123'])
    assert.ok(foreign.error.value.includes('无权查看'))
    const embedded = await fixture({ embedded: true, conversationId: '456' })
    await embedded.selectRequestedConversation()
    assert.deepEqual(opened, ['123'])
  }

  // The popup role stays within Element Plus's supported roles, with one menu.
  {
    const { default: inputMode } = await server.ssrLoadModule('/src/components/AIInputMode.vue')
    const app = createSSRApp(inputMode, { mode: 'steer', defaultMode: 'steer', visible: true, teleported: false })
    app.component('ElPopover', ElPopover)
    app.provide(ID_INJECTION_KEY, { prefix: 0, current: 0 })
    app.provide(ZINDEX_INJECTION_KEY, { current: 0 })
    const warnings = []
    app.config.warnHandler = message => warnings.push(message)
    const html = await renderToString(app)
    assert.equal(warnings.some(message => message.includes('Invalid prop') && message.includes('role')), false)
    assert.equal(html.split('role="menu"').length - 1, 1)
  }

  // Compact controls retain their current state in accessible names and titles.
  {
    async function renderControl(path, props) {
      const { default: control } = await server.ssrLoadModule(path)
      const app = createSSRApp(control, props)
      app.component('ElPopover', ElPopover)
      app.provide(ID_INJECTION_KEY, { prefix: 0, current: 0 })
      app.provide(ZINDEX_INJECTION_KEY, { current: 0 })
      app.config.warnHandler = () => {}
      return renderToString(app)
    }
    for (const [mode, label] of [['request', '请求批准'], ['review', '帮我批准'], ['full', '完全访问权限']]) {
      const html = await renderControl('/src/components/AIExecutionMode.vue', { mode })
      assert.ok(html.includes(`aria-label="执行权限：${label}"`))
      assert.ok(html.includes(`title="${label}"`))
      assert.ok(html.includes('execution-mode-copy'))
    }
    for (const [mode, label] of [['steer', '引导'], ['queue', '排队']]) {
      const html = await renderControl('/src/components/AIInputMode.vue', { mode })
      assert.ok(html.includes(`aria-label="运行中消息发送方式：${label}"`))
      assert.ok(html.includes(`title="${label}"`))
      assert.ok(html.includes('input-mode-icon'))
    }
    const name = '需要省略显示的很长模型名称'
    const html = await renderControl('/src/components/ModelSettings.vue', {
      models: [{ id: 'm', name, protocol: 'responses' }],
      modelId: 'm', setting: { reasoning: '', thinking_budget: 0 },
    })
    assert.ok(html.includes(`title="${name}，服务商默认"`))
    assert.ok(html.includes('provider-default'))
  }

  // Copy the visible final Markdown through a real selection, then restore the editor.
  {
    const { default: button } = await server.ssrLoadModule('/src/components/AIReplyCopy.vue')
    const text = '**最终回复**\n第二行'
    const sourceTurn = reactive({
      ...turn('copy'), output: `先检查环境\n\n${text}`,
      segments: [{ type: 'text', text: '先检查环境' }, { type: 'compacted' }, { type: 'text', text }],
    })
    let control
    const initial = await renderToString(createSSRApp({
      ...button,
      setup(props, context) {
        control = button.setup(props, context)
        return control
      },
    }, { turn: sourceTurn }))
    assert.match(initial, /aria-label="复制回复" title="复制回复"/)
    const writes = []
    const previousDocument = globalThis.document
    const previousClipboard = navigator.clipboard
    const previousWindow = globalThis.window
    let attached
    const editor = {
      matches: () => true, selectionStart: 1, selectionEnd: 4, selectionDirection: 'backward',
      focus() { native.activeElement = this },
      setSelectionRange(start, end, direction) {
        Object.assign(this, { selectionStart: start, selectionEnd: end, selectionDirection: direction })
      },
    }
    const native = {
      activeElement: editor, getSelection: () => null,
      body: { append(node) { attached = node } },
      createElement(tag) {
        assert.equal(tag, 'textarea')
        return {
          style: {}, selectionStart: 0, selectionEnd: 0,
          focus() {
            native.activeElement = this
            editor.setSelectionRange(0, 0, 'none')
          },
          select() {
            this.selectionEnd = this.value.length
            window.scrollY = 100
          },
          remove() { attached = undefined },
        }
      },
    }
    try {
      globalThis.document = native
      globalThis.window = {
        ...previousWindow, scrollX: 0, scrollY: 12,
        scrollTo({ left, top }) {
          this.scrollX = left
          this.scrollY = top
        },
      }
      const nativeCopy = command => {
        assert.equal(command, 'copy')
        assert.equal(native.activeElement, attached)
        assert.equal(attached.readOnly, true)
        writes.push(['native', attached.value.slice(attached.selectionStart, attached.selectionEnd)])
        return true
      }
      native.execCommand = nativeCopy
      navigator.clipboard = { writeText: async value => { writes.push(['api', value]) } }
      await control.copy()
      assert.deepEqual(writes, [['native', text]])
      assert.equal(attached, undefined)
      assert.equal(native.activeElement, editor)
      assert.deepEqual([editor.selectionStart, editor.selectionEnd, editor.selectionDirection], [1, 4, 'backward'])
      assert.equal(window.scrollY, 12)
      assert.equal(control.label.value, '已复制')
      const clearFeedback = [...timers.values()].at(-1)
      clearFeedback()
      assert.equal(control.label.value, '复制回复')

      native.execCommand = () => false
      await control.copy()
      assert.deepEqual(writes, [['native', text], ['api', text]])
      navigator.clipboard.writeText = async () => { throw new Error('denied') }
      const manual = []
      control.manualText.value = { focus: () => manual.push('focus'), select: () => manual.push('select') }
      await control.copy()
      assert.equal(control.label.value, '重新复制回复')
      assert.deepEqual(manual, ['focus', 'select'])
      const failed = await renderToString(createSSRApp({
        ...button,
        setup(props, context) {
          const view = button.setup(props, context)
          view.state.value = 'failed'
          return view
        },
      }, { turn: sourceTurn }))
      assert.match(failed, /<textarea[^>]*readonly[^>]*aria-label="手动复制回复"[^>]*>\*\*最终回复\*\*\n第二行<\/textarea>/)
      assert.doesNotMatch(failed, /先检查环境/)

      navigator.clipboard = undefined
      native.execCommand = nativeCopy
      sourceTurn.segments = []
      sourceTurn.output = '旧记录只有输出'
      await control.copy()
      assert.deepEqual(writes.at(-1), ['native', sourceTurn.output])
      assert.equal(control.label.value, '已复制')
    } finally {
      globalThis.document = previousDocument
      globalThis.window = previousWindow
      if (previousClipboard) navigator.clipboard = previousClipboard
      else delete navigator.clipboard
    }
  }

  // Adopted guidance stays visible at its actual segment, as escaped user text.
  {
    const message = { ...inputMessage('guide', 'steer', 'included'), content: '<b>用户补充</b>' }
    const live = { ...turn('guide-turn'), status: 'running', segments: [{ type: 'user_message', message_id: message.id }], user_messages: [message] }
    const html = await renderToString(createSSRApp(turnContent, {
      turn: live,
      resourceNames: {}, executionProgress: {},
    }))
    assert.match(html, /class="user-message"[^>]*>[\s\S]*class="user-text"/)
    assert.match(html, /aria-label="你的引导"/)
    assert.match(html, /data-message-anchor="turn-guide-turn-message-guide"/)
    assert.doesNotMatch(html, /你 · 引导/)
    assert.equal(html.split('&lt;b&gt;用户补充&lt;/b&gt;').length - 1, 1)
    assert.equal(html.includes('<b>用户补充</b>'), false)
    assert.equal(html.includes('turn-process'), false)
    const saved = {
      ...live, status: 'completed', usage: {},
      created_at: '2026-10-25T10:00:00Z', finished_at: '2026-10-25T10:01:03Z',
    }
    showAIOutputDetails.value = true
    const closed = await renderChat(false, false, [saved])
    showAIOutputDetails.value = false
    assert.equal(closed.split('用时 1 分钟 03 秒').length - 1, 1)
    assert.doesNotMatch(closed, /用户补充/)
    const opened = await renderOpenedTurn(saved)
    assert.match(opened, /class="process-content"[\s\S]*&lt;b&gt;用户补充&lt;\/b&gt;[\s\S]*<\/details>/)
    assert.match(opened, /data-message-anchor="turn-guide-turn-message-guide"/)
  }

  // Archived cancelled input remains readable without a cancellation action.
  {
    const { default: pending } = await server.ssrLoadModule('/src/components/AIRunningInputs.vue')
    const waiting = await renderToString(createSSRApp(pending, {
      messages: [inputMessage('steer-pending', 'steer', 'pending')],
    }))
    assert.match(waiting, /class="user-message steer-bubble"[^>]*>[\s\S]*class="user-text"[^>]*>补充要求<\/div>[\s\S]*<\/article>[\s\S]*引导 · 等待发送/)
    assert.match(waiting, /aria-label="取消引导消息"/)
    const html = await renderToString(createSSRApp(pending, {
      messages: [inputMessage('cancelled', 'queue', 'cancelled')], readOnly: true,
    }))
    assert.ok(html.includes('排队 · 已取消'))
    assert.equal(html.includes('cancel-input'), false)
    assert.equal(html.split('补充要求').length - 1, 1)
  }

  // A temporary choice does not persist until the explicit default action.
  {
    const state = await fixture()
    assert.equal(state.inputMode.value, 'steer')
    aiPreferencesApi.get = async () => ({ running_input_mode: 'queue', version: '7' })
    state.user.value = { id: 'preferences-owner' }
    await state.loadInputPreferences()
    assert.equal(state.inputMode.value, 'queue')
    const saved = []
    aiPreferencesApi.update = async (value) => {
      saved.push(value)
      return { ...value, version: '8' }
    }
    state.chooseInputMode('steer')
    assert.equal(saved.length, 0)
    await state.saveInputDefault()
    assert.deepEqual(saved, [{ running_input_mode: 'steer', version: '7' }])
    assert.equal(state.inputPreferences.value.version, '8')
    state.user.value = null
    aiPreferencesApi.get = async () => ({ running_input_mode: 'steer', version: '0' })
  }

  // A preference response from a previous owner is discarded on identity change.
  {
    const state = await fixture()
    const response = deferred()
    aiPreferencesApi.get = () => response.promise
    state.user.value = { id: 'old-owner' }
    const loading = state.loadInputPreferences()
    state.user.value = null
    response.resolve({ running_input_mode: 'queue', version: '10' })
    await loading
    assert.equal(state.inputMode.value, 'steer')
    assert.equal(state.inputPreferences.value.version, '0')
    assert.equal(state.inputPreferencesReady.value, false)
    aiPreferencesApi.get = async () => ({ running_input_mode: 'steer', version: '0' })
  }

  // A running-input POST has a separate lifetime from the long SSE stream.
  {
    const state = await fixture()
    state.sending.value = true
    state.turns.value = [{ ...turn('running'), status: 'running' }]
    const originalTurn = state.turns.value[0]
    const response = deferred()
    const requests = []
    aiApi.sendInput = (id, data) => {
      requests.push({ id, data })
      return response.promise
    }
    aiApi.inputs = async () => [inputMessage('accepted')]
    state.input.value = '补充要求'
    const posting = state.send()
    assert.equal(state.sending.value, true)
    assert.equal(state.inputSubmitting.value, true)
    assert.equal(requests[0].id, 'a')
    assert.equal(requests[0].data.target_turn_id, 'running')
    assert.equal(requests[0].data.mode, 'steer')
    await state.send()
    assert.equal(requests.length, 1)
    response.resolve(inputMessage('accepted'))
    await posting
    assert.equal(state.sending.value, true)
    assert.equal(state.turns.value[0], originalTurn)
    assert.equal(state.input.value, '')
    assert.equal(state.userMessages.value[0].id, 'accepted')
  }

  // An uncertain write is manually checked using the exact original request.
  {
    const state = await fixture()
    state.turns.value = [{ ...turn('running'), status: 'running' }]
    state.input.value = '保留精确消息'
    state.chooseInputMode('queue')
    const requests = []
    aiApi.sendInput = async (id, data) => {
      requests.push(JSON.parse(JSON.stringify({ id, data })))
      if (requests.length === 1) throw new Error('reply lost')
      return inputMessage('receipt', 'queue')
    }
    aiApi.inputs = async () => [inputMessage('receipt', 'queue')]
    await state.send()
    assert.equal(state.inputUncertain.value, true)
    assert.equal(state.sendLabel.value, '核实发送结果')
    assert.equal(state.input.value, '保留精确消息')
    state.turns.value = [turn('running')]
    await state.send()
    assert.deepEqual(requests[1], requests[0])
    assert.equal(state.inputUncertain.value, false)
    assert.equal(state.input.value, '')
  }

  // The running turn may finish while its input POST is still awaiting a reply.
  {
    const state = await fixture()
    state.turns.value = [{ ...turn('running'), status: 'running' }]
    state.input.value = '提交期间运行结束'
    const response = deferred()
    aiApi.sendInput = () => response.promise
    const posting = state.send()
    state.turns.value = [turn('running')]
    let normalSend = false
    globalThis.fetch = async () => {
      normalSend = true
      return completedReply()
    }
    await state.send()
    assert.equal(normalSend, false)
    state.newConversation()
    assert.equal(state.current.value.id, 'a')
    response.resolve(inputMessage('late-accepted'))
    await posting
  }

  // Finishing the target does not silently create a new normal message.
  {
    const state = await fixture()
    state.turns.value = [{ ...turn('running'), status: 'running' }]
    state.input.value = '本轮结束时的草稿'
    aiApi.sendInput = async () => { throw { response: { status: 409, data: { code: 'input_target_finished' } } } }
    aiApi.turns = async () => [turn('finished')]
    let sent = false
    globalThis.fetch = async () => {
      sent = true
      return completedReply()
    }
    await state.send()
    assert.equal(sent, false)
    assert.equal(state.input.value, '本轮结束时的草稿')
    assert.equal(state.inputUncertain.value, false)
    assert.equal(state.active.value, false)
  }

  // Cancelled inputs leave the composer even if a pending snapshot arrives late.
  for (const mode of ['steer', 'queue']) {
    const state = await fixture()
    const message = inputMessage('cancel', mode)
    state.mergeUserMessage({ ...message })
    aiApi.cancelInput = async () => {}
    aiApi.inputs = async () => [message]
    await state.cancelRunningInput(message)
    assert.deepEqual(state.visibleInputs.value, [])
    state.userMessages.value = []
    aiApi.inputs = async () => [{ ...message, status: 'cancelled' }]
    await state.refreshInputs()
    assert.deepEqual(state.visibleInputs.value, [])
    state.current.value.archived = true
    assert.equal(state.visibleInputs.value[0].status, 'cancelled')
  }
  aiApi.inputs = async () => []

  // Included queue content is displayed by the new turn, not twice in a list.
  {
    const state = await fixture()
    const queued = { ...inputMessage('queue', 'queue', 'included'), applied_turn_id: 'next' }
    const guidance = { ...inputMessage('guide', 'steer', 'included'), applied_turn_id: 'old' }
    state.userMessages.value = [queued, guidance]
    assert.equal(state.missingQueuedTurn.value, true)
    assert.equal(state.visibleInputs.value.length, 2)
    assert.equal(state.stopAvailable.value, true)
    state.turns.value = [
      { ...turn('old'), segments: [{ type: 'user_message', message_id: 'guide' }] },
      { ...turn('next'), input: queued.content },
    ]
    assert.equal(state.missingQueuedTurn.value, false)
    assert.deepEqual(state.visibleInputs.value, [])
  }

  // A late pending snapshot cannot undo a received terminal input state.
  {
    const state = await fixture()
    const response = deferred()
    aiApi.inputs = () => response.promise
    const observing = state.refreshInputs()
    state.mergeUserMessage(inputMessage('guide', 'steer', 'included'))
    response.resolve([inputMessage('guide')])
    await observing
    assert.equal(state.userMessages.value[0].status, 'included')
  }

  // A stream event received after GET starts cannot be lost to its older list.
  {
    const state = await fixture()
    const response = deferred()
    aiApi.inputs = () => response.promise
    const observing = state.refreshInputs()
    state.mergeUserMessage(inputMessage('new-guide', 'steer', 'included'))
    response.resolve([])
    await observing
    assert.equal(state.userMessages.value[0].id, 'new-guide')
  }

  // Input observations must not keep postponing the new queue turn's poll.
  {
    const state = await fixture()
    state.turns.value = [turn('original')]
    const queued = { ...inputMessage('queue', 'queue', 'included'), applied_turn_id: 'next' }
    aiApi.inputs = async () => [queued]
    await state.refreshInputs()
    const firstTurnPoll = state.poll
    assert.ok(firstTurnPoll)
    await state.refreshInputs()
    assert.equal(state.poll, firstTurnPoll)
    aiApi.turns = async () => [{ ...turn('next'), input: queued.content, status: 'running' }]
    const callback = timers.get(firstTurnPoll)
    timers.delete(firstTurnPoll)
    await callback()
    assert.equal(state.turns.value[0].id, 'next')
    assert.equal(state.visibleInputs.value.length, 0)
  }

  // Replies to a previous conversation cannot populate the new input list.
  {
    const state = await fixture()
    const response = deferred()
    aiApi.inputs = () => response.promise
    const observing = state.refreshInputs()
    state.newConversation()
    response.resolve([inputMessage('private')])
    await observing
    assert.deepEqual(state.userMessages.value, [])
  }
  aiApi.inputs = async () => []

  // Actual send() invalidates an already running background poll.
  for (const fails of [false, true]) {
    const state = await fixture()
    const old = deferred()
    const polling = beginPoll(state, old)
    const reply = deferred()
    globalThis.fetch = () => reply.promise
    state.input.value = '继续检查'
    const sending = state.send()
    assert.equal(state.sending.value, true)
    state.error.value = '当前发送状态'
    const expected = state.turns.value
    if (fails) old.reject(new Error('stale poll failure'))
    else old.resolve([turn('stale')])
    await polling
    assert.equal(state.turns.value, expected)
    assert.equal(state.error.value, '当前发送状态')
    state.disposed = true
    reply.resolve(completedReply())
    await sending
  }

  // Only an explicit failure to read the conversation clears cached content.
  const unreadable = (code, status = 403) => ({ response: { status, data: { code } } })
  for (const code of ['context_revoked', 'access_denied', 'not_found']) {
    const state = await fixture()
    state.current.value.title = '私有记忆标题'
    state.conversations.value = [{ ...state.current.value }]
    state.operations.value = [{ id: 'private-operation' }]
    state.executionProgress.value = { private: { result: { stdout: '私有内容' } } }
    const history = deferred()
    aiApi.conversations = () => history.promise
    const refreshing = state.refreshConversations()
    const response = deferred()
    const polling = beginPoll(state, response)
    response.reject(unreadable(code, code === 'not_found' ? 404 : 403))
    await polling
    assert.deepEqual(state.turns.value, [])
    assert.deepEqual(state.operations.value, [])
    assert.deepEqual(state.executionProgress.value, {})
    assert.equal(state.conversationFailed.value, true)
    assert.equal(state.current.value.title, '会话不可用')
    assert.equal(state.conversations.value[0].title, '会话不可用')
    history.resolve({ items: [{ ...state.current.value, title: '迟到的私有标题' }] })
    await refreshing
    assert.equal(state.conversations.value[0].title, '会话不可用')
    let sent = false
    globalThis.fetch = async () => {
      sent = true
      return completedReply()
    }
    state.input.value = '不能继续发送'
    await state.send()
    assert.equal(sent, false)
  }
  aiApi.conversations = async () => ({ items: [] })
  for (const cause of [new Error('network disconnected'), unreadable('operation_denied'), unreadable('context_revoked', 500)]) {
    const state = await fixture()
    const expected = state.turns.value
    const response = deferred()
    const polling = beginPoll(state, response)
    response.reject(cause)
    await polling
    assert.equal(state.turns.value, expected)
    assert.equal(state.conversationFailed.value, false)
  }

  // Failure to read live execution state blocks a new operation, while the transcript stays readable.
  {
    const state = await fixture()
    const execution = aiApi.execution
    const transcript = state.turns.value
    state.input.value = '后续请求'
    aiApi.execution = async () => { throw unreadable('access_denied') }
    await state.refreshExecution()
    assert.equal(state.turns.value, transcript)
    assert.equal(state.conversationFailed.value, false)
    assert.equal(state.modeReadFailed.value, true)
    assert.equal(state.composerActionDisabled.value, true)
    aiApi.execution = execution
  }

  // A rejected action and an unavailable follow-up read do not revoke the owner's history.
  {
    const state = await fixture()
    state.current.value.title = '本人会话'
    aiApi.turns = async () => { throw new Error('history disconnected') }
    globalThis.fetch = async () => new Response(JSON.stringify({
      error: '资源不可访问', code: 'access_denied',
    }), { status: 403, headers: { 'Content-Type': 'application/json' } })
    state.input.value = '继续检查'
    await state.send()
    assert.equal(state.turns.value[0].id, 'old')
    assert.equal(state.conversationFailed.value, false)
    assert.equal(state.current.value.title, '本人会话')
    assert.equal(state.input.value, '继续检查')
    assert.equal(state.error.value, '无权访问')
    const { applyAccountLocale } = await server.ssrLoadModule('/src/i18n/index.ts')
    applyAccountLocale('en-US')
    assert.equal(state.error.value, 'Access denied')
    applyAccountLocale('zh-CN')
  }

  for (const [response, expected] of [
    [new Response(': connected\n\n'), '连接已中断。'],
    [new Response('private upstream detail', { status: 502 }), '请求失败（502）'],
  ]) {
    const state = await fixture()
    globalThis.fetch = async () => response
    state.input.value = '继续检查'
    await state.send()
    assert.equal(state.error.value, expected)
  }

  // Stop invalidates the old response before its own refresh completes.
  {
    const state = await fixture()
    const old = deferred()
    const polling = beginPoll(state, old)
    const stopped = deferred()
    aiApi.stop = () => stopped.promise
    const stopping = state.stop()
    const expected = state.turns.value
    old.resolve([turn('stale')])
    await polling
    assert.equal(state.turns.value, expected)
    aiApi.turns = async () => [turn('stopped')]
    stopped.resolve()
    await stopping
    assert.equal(state.turns.value[0].id, 'stopped')
  }

  // A failed Stop never resumes from a cursor whose original or summary was discarded.
  for (const content of [
    { public_thinking: '停止前的原文' },
    { segments: [{ type: 'reasoning', summary_state: 'streaming', text: '停止前的摘要' }] },
    { segments: [{ type: 'reasoning', summary_state: 'done', duration_ms: 6, text: '停止前已传完的摘要' }] },
  ]) {
    const state = await fixture()
    const active = { ...turn('observed'), status: 'running', phase: 'reasoning', sequence: 8, ...content }
    state.turns.value = [active]
    const stopped = deferred()
    aiApi.stop = () => stopped.promise
    const attempt = state.stop()
    assert.equal(state.turns.value[0].public_thinking, undefined)
    assert.notEqual(state.turns.value[0].segments?.[0].summary_state, 'streaming')
    stopped.reject(new Error('stop disconnected'))
    await attempt
    acknowledgeAlert(/停止结果未知/)
    let snapshots = 0
    aiApi.turns = async () => {
      snapshots++
      return [turn('observed')]
    }
    const [id, refresh] = [...timers.entries()].at(-1)
    timers.delete(id)
    await refresh()
    assert.equal(snapshots, 1)
    assert.equal(state.turns.value[0].status, 'completed')
  }

  // An originating POST can stop observing an admitted turn without redispatching it.
  {
    const state = await fixture()
    const previousFetch = globalThis.fetch
    const stopped = deferred()
    try {
      state.turns.value = []
      state.input.value = '查一下状态'
      let posts = 0
      globalThis.fetch = async (_url, { signal, method }) => {
        assert.equal(method, 'POST')
        posts++
        return new Response(new ReadableStream({ start(controller) {
          const events = [
            { type: 'start', turn: { ...turn('sending'), status: 'running' } },
            { type: 'thinking', phase: 'reasoning', text: '正在发送的原文' },
          ]
          controller.enqueue(new TextEncoder().encode(events.map(event => 'data: ' + JSON.stringify(event) + '\n\n').join('')))
          signal.addEventListener('abort', () => controller.error(signal.reason), { once: true })
        } }))
      }
      aiApi.stop = () => stopped.promise
      aiApi.turns = async () => [{ ...turn('sending'), status: 'cancelled' }]
      const sending = state.send()
      await new Promise(resolve => setImmediate(resolve))
      assert.equal(state.turns.value[0].public_thinking, '正在发送的原文')
      const stopping = state.stop()
      assert.equal(state.turns.value[0].public_thinking, undefined)
      await sending
      assert.equal(state.stopping.value, true)
      stopped.resolve()
      await stopping
      assert.equal(state.turns.value[0].status, 'cancelled')
      assert.equal(posts, 1)
    } finally {
      globalThis.fetch = previousFetch
    }
  }

  // Switching conversations preserves the newly selected history.
  {
    const state = await fixture()
    const old = deferred()
    const polling = beginPoll(state, old)
    aiApi.turns = async () => [turn('selected')]
    await state.select({ id: 'b', model_id: 'm', tool_version: 5 })
    old.resolve([turn('stale')])
    await polling
    assert.equal(state.current.value.id, 'b')
    assert.equal(state.turns.value[0].id, 'selected')
  }

  // Reloaded running turns stop the reply, including automatic execution turns.
  {
    const state = await fixture()
    for (const source of ['user', 'execution']) {
      aiApi.turns = async () => [{ ...turn('resumed', true), source, status: 'running' }]
      await state.select({ id: 'a', model_id: 'm', tool_version: 5 })
      assert.equal(state.sending.value, false)
      assert.equal(state.active.value, true)
      assert.equal(state.stopLabel.value, '停止回复')
    }
    state.turns.value = [turn('waiting', true)]
    assert.equal(state.active.value, false)
    assert.equal(state.stopLabel.value, '停止后台任务')
  }

  // A Stop refresh cannot replace a conversation selected while it was in flight.
  {
    const state = await fixture()
    const old = deferred()
    aiApi.stop = async () => {}
    aiApi.turns = () => old.promise
    const stopping = state.stop()
    await Promise.resolve()
    aiApi.turns = async () => [turn('selected')]
    await state.select({ id: 'b', model_id: 'm', tool_version: 5 })
    old.resolve([turn('stopped-old-conversation')])
    await stopping
    assert.equal(state.current.value.id, 'b')
    assert.equal(state.turns.value[0].id, 'selected')
  }

  // Creating a new conversation while Stop waits does not dereference the old one.
  {
    const state = await fixture()
    const stopped = deferred()
    aiApi.stop = () => stopped.promise
    const stopping = state.stop()
    state.newConversation()
    stopped.resolve()
    await stopping
    assert.equal(state.current.value, undefined)
    assert.equal(state.turns.value.length, 0)
  }

  // A current response still updates history and ends polling when idle.
  {
    const state = await fixture()
    const response = deferred()
    const polling = beginPoll(state, response)
    response.resolve([turn('fresh')])
    await polling
    assert.equal(state.turns.value[0].id, 'fresh')
    assert.equal(timers.size, 0)
  }

  // Execution observations have their own lifetime and cannot update another
  // conversation after selection or after opening an empty conversation.
  {
    const observers = []
    aiApi.executionEvents = (id, signal, receive) => {
      const pending = deferred()
      observers.push({ id, signal, receive, pending })
      return pending.promise
    }
    const state = await fixture()
    state.observeExecution()
    const first = observers[0]
    const snapshot = (id, text) => ({
      type: 'execution',
      execution: {
        execution_id: id,
        session_id: 'session',
        tool_id: 'command-tool',
        status: 'running',
        description: '检查原命令',
        reason: '核对输出',
        result: { result: { stdout: text } },
      },
    })
    // Output snapshots update data without moving the page, even near its bottom.
    for (const scrollTop of [100, 850]) {
      state.scrollPane.value = { scrollHeight: 1000, clientHeight: 100, scrollTop }
      first.receive(snapshot('a-execution', 'old output'))
      await nextTick()
      assert.equal(state.scrollPane.value.scrollTop, scrollTop)
    }
    assert.equal(state.executionProgress.value['a-execution'].result.result.stdout, 'old output')
    aiApi.turns = async () => [turn('selected')]
    await state.select({ id: 'b', model_id: 'm', tool_version: 5 })
    assert.equal(first.signal.aborted, true)
    first.receive(snapshot('a-execution', 'late output'))
    assert.deepEqual(state.executionProgress.value, {})
    const second = observers.at(-1)
    assert.equal(second.id, 'b')
    second.receive({ type: 'ready' })
    second.receive(snapshot('b-execution', 'current output'))
    assert.equal(state.executionProgress.value['b-execution'].result.result.stdout, 'current output')
    second.receive(snapshot('revoked', 'temporary output'))
    second.receive({ type: 'removed', execution_id: 'revoked' })
    assert.deepEqual(Object.keys(state.executionProgress.value), ['b-execution'])
    assert.equal(state.turns.value[0].id, 'selected')
    second.receive({ type: 'ready' })
    assert.equal(state.executionProgress.value['b-execution'].result.result.stdout, 'current output')
    state.newConversation()
    assert.equal(second.signal.aborted, true)
    second.receive(snapshot('b-execution', 'late output'))
    assert.deepEqual(state.executionProgress.value, {})
  }

  // A revoked observation is not retried. A network disconnect retries only
  // the independent GET observer, retaining the last displayed snapshot.
  for (const revoked of [false, true]) {
    const attempts = []
    aiApi.executionEvents = (id, signal, receive) => {
      const pending = deferred()
      attempts.push({ id, signal, receive, pending })
      return pending.promise
    }
    const state = await fixture()
    state.observeExecution()
    attempts[0].receive({ type: 'ready' })
    attempts[0].receive({ type: 'execution', execution: { execution_id: 'prior', status: 'running' } })
    attempts[0].pending.reject(revoked ? new api.AIStreamError('目标不可访问', 403) : new Error('network disconnected'))
    await Promise.resolve()
    await Promise.resolve()
    if (revoked) {
      assert.equal(state.executionError.value, '目标不可访问')
      assert.equal(state.executionReconnecting.value, false)
      assert.equal(timers.size, 0)
    } else {
      assert.equal(state.executionError.value, '')
      assert.equal(state.executionReconnecting.value, true)
      const [id, retry] = [...timers.entries()].at(-1)
      timers.delete(id)
      retry()
      assert.equal(attempts.length, 2)
      assert.equal(attempts[1].id, 'a')
      assert.equal(attempts[0].signal.aborted, true)
      assert.equal(state.executionProgress.value.prior.status, 'running')
      assert.equal(state.executionReconnecting.value, true)
      attempts[1].receive({ type: 'ready' })
      assert.equal(state.executionReconnecting.value, false)
      assert.deepEqual(state.executionProgress.value, {})
    }
    state.newConversation()
    assert.equal(state.executionReconnecting.value, false)
  }
  // Archived history is discoverable, read-only until the existing restore
  // request succeeds, and restored records leave the archive list.
  {
    const state = await fixture()
    const archived = { id: 'archived', model_id: 'm', tool_version: 5, archived: true }
    const requested = []
    aiApi.conversations = async (onlyArchived) => {
      requested.push(onlyArchived)
      return { items: onlyArchived ? [archived] : [] }
    }
    await state.toggleArchive()
    assert.equal(state.showArchived.value, true)
    assert.deepEqual(requested, [true])
    assert.equal(state.conversations.value[0].id, archived.id)
    aiApi.turns = async () => [turn('archived-history')]
    await state.select(archived)
    let sent = false
    globalThis.fetch = async () => {
      sent = true
      return completedReply()
    }
    state.input.value = '不应发送到归档会话'
    await state.send()
    assert.equal(sent, false)
    aiApi.update = async () => {
      throw new Error('restore rejected')
    }
    await state.conversationAction('restore', archived)
    acknowledgeAlert(/请求失败/)
    assert.equal(state.current.value.archived, true)
    assert.equal(state.conversations.value.length, 1)
    const updates = []
    aiApi.update = async (id, data) => {
      updates.push({ id, data })
    }
    await state.conversationAction('restore', archived)
    assert.deepEqual(updates, [{ id: archived.id, data: { archived: false } }])
    assert.equal(state.current.value.id, archived.id)
    assert.equal(state.current.value.archived, false)
    assert.equal(state.conversations.value.length, 0)
    await state.startConversation()
    assert.equal(state.showArchived.value, false)
    assert.equal(state.current.value, undefined)
    assert.deepEqual(requested, [true, false])
  }

  // A late active-list refresh must not replace a newly opened archive list.
  {
    const state = await fixture()
    const stale = deferred()
    aiApi.conversations = (archived) => archived
      ? Promise.resolve({ items: [{ id: 'archive-only', archived: true }] })
      : stale.promise
    const refreshing = state.refreshConversations()
    await state.toggleArchive()
    stale.resolve({ items: [{ id: 'stale-active', archived: false }] })
    await refreshing
    assert.equal(state.conversations.value[0].id, 'archive-only')
  }
  console.log('AI chat lifecycle passed, including manual compaction recovery, per-request context measurements, checkpoint estimates, reconnects and independent execution observers.')
} finally {
  for (const state of states) state.disposed = true
  if (aiApi && originalApi) Object.assign(aiApi, originalApi)
  if (aiPreferencesApi && originalPreferencesApi) Object.assign(aiPreferencesApi, originalPreferencesApi)
  Object.assign(globalThis, globals)
  await server.close()
}
