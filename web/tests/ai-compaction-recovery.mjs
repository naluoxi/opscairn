import assert from 'node:assert/strict'
import { setImmediate } from 'node:timers/promises'

export function captureTurnEvents(observations) {
  return async (url, options = {}) => {
    let writer
    const body = new ReadableStream({ start(controller) { writer = controller } })
    observations.push({
      url, method: options.method ?? 'GET', signal: options.signal,
      sync(turnID) {
        const frame = JSON.stringify({ type: 'sync', turn_id: turnID })
        writer.enqueue(new TextEncoder().encode(`data: ${frame}\n\n`))
        writer.close()
      },
      disconnect() { writer.error(new TypeError('network disconnected')) },
    })
    return new Response(body, { headers: { 'Content-Type': 'text/event-stream' } })
  }
}

export async function verifyCompactionRecovery({ fixture, turn, aiApi, deferred, timers }) {
  const { compact, turns } = aiApi
  const originalFetch = globalThis.fetch
  const conversation = id => ({ id, model_id: 'm', tool_version: 5 })
  const running = { status: 'running', compacted: false }
  const done = { status: 'completed', compacted: true }
  const failed = { status: 'failed', compacted: false, error_code: 'compaction_interrupted' }
  const saved = { ...turn('saved-a'), sequence: 14, input: '保留原问题', output: '保留原回答' }
  const checkpoint = { model_id: 'm', model_version: '3', context_tokens: 31 }
  try {
    for (const embedded of [false, true]) {
      const posts = []
      const reads = []
      const observers = []
      globalThis.fetch = captureTurnEvents(observers)
      const acknowledgement = deferred()
      let history = [saved]
      aiApi.turns = async id => {
        reads.push(id)
        return id === 'a' ? structuredClone(history) : [turn('saved-b')]
      }
      aiApi.compact = id => {
        posts.push(id)
        history = [{ ...saved, manual_compaction_status: running }]
        return acknowledgement.promise
      }
      const first = await fixture({ embedded })
      await first.openConversation(conversation('a'))
      first.input.value = '/compact'
      const sending = first.send()
      await first.send()
      assert.deepEqual(posts, ['a'])
      await first.openConversation(conversation('b'))
      acknowledgement.resolve({ ...running, through_turn_id: saved.id })
      await sending
      assert.equal(first.current.value.id, 'b')
      assert.equal(first.compacting.value, false)
      assert.equal(observers.length, 0)

      // A new component discovers accepted work in the original saved turn.
      const fresh = await fixture({ embedded })
      fresh.models.value[0].version = '3'
      const readsBeforeOpen = reads.length
      await fresh.openConversation(conversation('a'))
      assert.deepEqual(reads.slice(readsBeforeOpen), ['a'])
      assert.equal(fresh.compacting.value, true)
      assert.equal(fresh.turns.value[0].status, 'completed')
      fresh.input.value = '/compact'
      await fresh.send()
      assert.deepEqual(posts, ['a'])
      assert.equal(observers.length, 1)

      // A lost observer reconnects to the same turn without resending a message.
      observers[0].disconnect()
      await setImmediate()
      assert.equal(fresh.compacting.value, true)
      const [timer, reconnect] = [...timers.entries()].at(-1)
      timers.delete(timer)
      await reconnect()
      await setImmediate()
      assert.equal(observers.length, 2)
      fresh.input.value = '重开后编辑的草稿'
      const activity = { duration_ms: 7000 }
      history = [{ ...saved, manual_compaction_status: done, manual_compaction: checkpoint, manual_compaction_activity: activity }]
      const readsBeforeSync = reads.length
      observers[1].sync(saved.id)
      await setImmediate()
      assert.deepEqual(reads.slice(readsBeforeSync), ['a'])
      assert.equal(fresh.compacting.value, false)
      assert.equal(fresh.commandNotice.value, '')
      assert.deepEqual(fresh.turns.value[0].manual_compaction_activity, activity)
      assert.deepEqual(fresh.turns.value[0].manual_compaction, checkpoint)
      assert.equal(fresh.contextReading.value.tokens, 31)
      assert.equal(fresh.contextEstimated.value, true)
      assert.equal(fresh.input.value, '重开后编辑的草稿')
      assert.deepEqual(fresh.turns.value.map(({ id, input, output }) => [id, input, output]), [[saved.id, saved.input, saved.output]])

      // Leave before completion. The old stream cannot change the newly selected chat.
      history = [{ ...saved, manual_compaction_status: running }]
      await fresh.openConversation(conversation('a'))
      const abandoned = observers.at(-1)
      await fresh.openConversation(conversation('b'))
      assert.equal(abandoned.signal.aborted, true)
      history = [{ ...saved, manual_compaction_status: failed }]
      abandoned.sync(saved.id)
      await setImmediate()
      assert.equal(fresh.compacting.value, false)
      assert.equal(fresh.error.value, '')
      assert.deepEqual(fresh.turns.value.map(item => item.id), ['saved-b'])

      const reopened = await fixture({ embedded })
      await reopened.openConversation(conversation('a'))
      assert.equal(reopened.error.value, '上下文压缩已中断')
      assert.equal(reopened.compacting.value, false)
      history.push(turn('later'))
      await reopened.openConversation(conversation('a'))
      assert.equal(reopened.error.value, '')
      assert.deepEqual(posts, ['a'])

      // A lost acceptance response is reconciled through the usual history read.
      aiApi.compact = async id => {
        posts.push(id)
        history = [saved, { ...turn('later'), manual_compaction_status: running }]
        throw Object.assign(new Error('network disconnected'), { code: 'ERR_NETWORK' })
      }
      reopened.input.value = '/compact'
      const readsBeforeLostAck = reads.length
      await reopened.send()
      assert.deepEqual(reads.slice(readsBeforeLostAck), ['a'])
      assert.equal(reopened.compacting.value, true)
      await reopened.send()
      assert.deepEqual(posts, ['a', 'a'])
      history = [saved, { ...turn('later'), manual_compaction_status: failed }]
      observers.at(-1).sync('later')
      await setImmediate()
      assert.equal(reopened.error.value, '上下文压缩已中断')
      assert.equal(reopened.compacting.value, false)
      assert.ok(observers.every(item => item.method === 'GET'))
      assert.deepEqual(observers.map(item => item.url), ['saved-a', 'saved-a', 'saved-a', 'later']
        .map(id => `/api/ai/conversations/a/turns/${id}/events?after=0`))

      // The old terminal failure carries no acknowledgement for a new submission.
      aiApi.compact = async id => {
        posts.push(id)
        throw Object.assign(new Error('network disconnected'), { code: 'ERR_NETWORK' })
      }
      reopened.input.value = '/compact'
      await reopened.send()
      assert.equal(reopened.error.value, '执行结果尚未确认。')
      assert.equal(reopened.input.value, '/compact')
      assert.deepEqual(posts, ['a', 'a', 'a'])
      assert.equal(observers.length, 4)
    }
  } finally {
    Object.assign(aiApi, { compact, turns })
    globalThis.fetch = originalFetch
  }
}
