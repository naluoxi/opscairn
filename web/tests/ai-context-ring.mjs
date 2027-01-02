import assert from 'node:assert/strict'
import { setImmediate } from 'node:timers/promises'

const model = { id: 'm', version: '3', max_context_tokens: 10000 }
const estimate = { model_id: model.id, model_version: model.version, context_tokens: 2200 }
function report(request_index, context_tokens) {
  return { model_id: model.id, model_version: model.version, request_index, context_tokens }
}
function cacheEvent(requests, context_report) {
  const stats = { requests, reported_requests: requests, read_tokens: '300', input_tokens: String(3000 * requests) }
  return { type: 'cache_usage', turn_id: 'live', cache_usage: { turn: stats, conversation: stats, context_report } }
}
function eventStream() {
  let writer
  const stream = new ReadableStream({ start(controller) { writer = controller } })
  return {
    response: new Response(stream),
    async frame(event) {
      writer.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(event)}\n\n`))
      await setImmediate()
    },
    close() { writer.close() },
  }
}
function expectRing(state, tokens, estimated) {
  assert.equal(state.contextTokens.value, tokens)
  assert.equal(state.contextPercent.value, Math.round(tokens / 100))
  assert.equal(state.contextEstimated.value, estimated)
  assert.equal(state.contextHeading.value, estimated ? '上下文使用量（估算）' : '上下文使用量')
  const description = state.chatCommands[0].description
  assert.ok(description.includes(`${state.contextPercent.value}%`))
  assert.equal(description.includes('估算'), estimated)
}

export async function verifyContextRing({ fixture, turn, aiApi }) {
  const previousFetch = globalThis.fetch
  const previousTurns = aiApi.turns
  const before = { ...turn('prior'), model_id: model.id, usage: { context_report: report(3, 800) }, manual_compaction: estimate }
  const running = { ...turn('live'), model_id: model.id, status: 'running', phase: 'waiting', usage: {} }
  try {
    for (const embedded of [false, true]) {
      const state = await fixture({ embedded })
      Object.assign(state.models.value[0], model)
      state.turns.value = [structuredClone(before)]
      expectRing(state, 2200, true)
      state.input.value = '/com'
      expectRing(state, 2200, true)
      const { response, frame, close } = eventStream()
      globalThis.fetch = async (url, options) => {
        assert.match(url, /\/conversations\/a\/messages$/)
        assert.equal(options.method, 'POST')
        return response
      }
      state.input.value = '继续'
      const sending = state.send()
      await frame({ type: 'start', turn_id: 'live', turn: running })
      assert.equal(state.turns.value.at(-1).status, 'running')
      expectRing(state, 2200, true)
      const original = state.turns.value.at(-1)
      state.replaceTurns([structuredClone(before), { ...structuredClone(running), sequence: 3, output: 'snapshot text' }])
      assert.notEqual(state.turns.value.at(-1), original)
      await frame({ type: 'text', turn_id: 'live', sequence: 3, text: 'snapshot text' })
      assert.equal(state.turns.value.at(-1).output, 'snapshot text')
      await frame(cacheEvent(1))
      expectRing(state, 2200, true)
      await frame({ ...cacheEvent(2, report(2, 1150)), sequence: 4 })
      expectRing(state, 1150, false)
      assert.equal(original.usage.context_report, undefined)
      await frame({ type: 'tool', turn_id: 'live', tool: { id: 'list', name: 'asset_list', status: 'completed' } })
      expectRing(state, 1150, false)
      await frame(cacheEvent(3))
      expectRing(state, 1150, false)
      await frame(cacheEvent(4, report(4, 700)))
      expectRing(state, 700, false)
      for (const stale of [report(2, 1150), report(4, 900)]) {
        await frame(cacheEvent(4, stale))
        expectRing(state, 700, false)
      }
      for (const invalid of [report(5, 0), report(5, -1), report(5, 2.5), report(0, 811)]) {
        await frame(cacheEvent(5, invalid))
        expectRing(state, 700, false)
      }
      await frame({ ...cacheEvent(9, report(9, 4400)), turn_id: 'other-turn' })
      expectRing(state, 700, false)
      assert.equal(state.turns.value.at(-1).usage.cache_stats.requests, 5)
      const failed = { ...running, status: 'failed', error: 'model unavailable', usage: {
        context_tokens: 9999, context_estimated: true, input_tokens: 6300,
        context_report: embedded ? report(6, 625) : report(2, 1150),
      } }
      await frame({ type: 'done', turn_id: 'live', turn: failed })
      close()
      await sending
      expectRing(state, embedded ? 625 : 700, false)
    }

    // A new component reads the durable GET result with no previous SSE state.
    const fresh = await fixture()
    Object.assign(fresh.models.value[0], model)
    const item = { id: 'a', model_id: model.id, tool_version: 5 }
    aiApi.turns = async () => [structuredClone(before), { ...running, status: 'failed', usage: { context_estimated: true, context_tokens: 9999 } }]
    await fresh.openConversation(item)
    expectRing(fresh, 2200, true)
    aiApi.turns = async () => [structuredClone(before), { ...running, status: 'failed', usage: { context_report: report(4, 700) } }]
    await fresh.openConversation(item)
    expectRing(fresh, 700, false)
    fresh.input.value = 'abcd'
    expectRing(fresh, 701, true)
    fresh.input.value = '你好呀'
    expectRing(fresh, 703, true)
    fresh.input.value = '/com'
    expectRing(fresh, 700, false)
    fresh.input.value = ''
    fresh.models.value.push({ ...model, id: 'other-model' })
    fresh.selectedModel.value = 'other-model'
    assert.notEqual(fresh.contextTokens.value, 700)
    fresh.selectedModel.value = model.id
    expectRing(fresh, 700, false)
    fresh.models.value[0].version = 'new-revision'
    assert.notEqual(fresh.contextTokens.value, 700)
    assert.notEqual(fresh.contextTokens.value, 2200)
    fresh.models.value[0].version = '3'
    expectRing(fresh, 700, false)

    fresh.replaceTurns([{ ...running, status: 'completed', usage: { context_report: report(4, 700) } }])
    fresh.selectedModel.value = 'other-model'
    expectRing(fresh, 700, true)
    fresh.models.value[1].max_context_tokens = 640
    assert.equal(fresh.contextPercent.value, 100)
    fresh.selectedModel.value = model.id
    expectRing(fresh, 700, false)

    const reconnectTurn = { ...running, sequence: 10, usage: { context_report: report(1, 950) } }
    fresh.turns.value = [structuredClone(before), reconnectTurn]
    const events = eventStream()
    globalThis.fetch = async url => {
      assert.match(url, /\/turns\/live\/events\?after=10$/)
      return events.response
    }
    aiApi.turns = async () => [structuredClone(before), { ...running, status: 'completed', usage: { context_report: report(1, 950) } }]
    const original = fresh.turns.value.at(-1)
    const observer = fresh.resumeTurn('a', original, 10)
    await events.frame({ ...cacheEvent(2, report(2, 830)), sequence: 11 })
    expectRing(fresh, 830, false)
    // The observer is mid-stream when another GET installs a new Vue object for the same turn.
    fresh.replaceTurns([structuredClone(before), {
      ...structuredClone(running), sequence: 12, output: 'already displayed', usage: { context_report: report(2, 830) },
    }])
    const visible = fresh.turns.value.at(-1)
    assert.notEqual(visible, original)
    await events.frame({ type: 'text', turn_id: 'live', sequence: 12, text: 'already displayed' })
    assert.equal(visible.output, 'already displayed')
    await events.frame({ ...cacheEvent(3, report(3, 635)), sequence: 13 })
    expectRing(fresh, 635, false)
    assert.equal(visible.sequence, 13)
    assert.equal(original.sequence, 11)
    assert.equal(original.usage.context_report.context_tokens, 830)
    await events.frame({ ...cacheEvent(3, report(3, 710)), sequence: 14 })
    expectRing(fresh, 635, false)
    const reading = (revision, tokens, estimated = true) => ({
      revision, tokens, estimated, model_id: model.id, model_version: model.version,
    })
    await events.frame({ type: 'compacting', sequence: 15, turn_id: 'live' })
    await events.frame({ type: 'context_usage', sequence: 16, turn_id: 'live', context_reading: reading(2, 635, false) })
    await events.frame({ type: 'compacted', sequence: 17, turn_id: 'live', context_reading: reading(3, 220) })
    expectRing(fresh, 220, true)
    fresh.replaceTurns([{ ...structuredClone(running), sequence: 17, usage: { context_reading: reading(2, 635, false) } }])
    expectRing(fresh, 220, true)
    await events.frame({ type: 'text', sequence: 18, text: 'new', turn_id: 'live', context_reading: reading(4, 232) })
    expectRing(fresh, 232, true)
    const measured = cacheEvent(5, report(5, 201))
    measured.cache_usage.context_reading = reading(5, 201, false)
    await events.frame({ ...measured, sequence: 19 })
    expectRing(fresh, 201, false)
    aiApi.turns = async () => [{ ...running, status: 'completed', usage: { context_reading: reading(5, 201, false) } }]
    await events.frame({ type: 'sync', sequence: 20, turn_id: 'live' })
    events.close()
    await observer
    expectRing(fresh, 201, false)
    aiApi.turns = async () => []
    await fresh.openConversation({ ...item, id: 'another-conversation' })
    assert.equal(fresh.contextTokens.value, 0)
    assert.match(fresh.contextHeading.value, /草稿估算/)
    assert.equal(fresh.chatCommands[0].description, '压缩此聊天的上下文')
  } finally {
    aiApi.turns = previousTurns
    globalThis.fetch = previousFetch
  }
}
