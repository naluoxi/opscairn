import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'

const server = await createSSRTestServer()
const oldTimeout = globalThis.setTimeout
const oldClearTimeout = globalThis.clearTimeout
const timers = new Map()
let nextTimer = 0
globalThis.setTimeout = callback => {
  timers.set(++nextTimer, callback)
  return nextTimer
}
globalThis.clearTimeout = id => timers.delete(id)
const controllers = []

function deferred() {
  let resolve
  let reject
  const promise = new Promise((accept, fail) => { resolve = accept; reject = fail })
  return { promise, resolve, reject }
}

const requestID = '11111111-1111-4111-8111-111111111111'
const change = {
  operation_id: 'source-operation', asset_id: 'host-1', asset_name: '测试主机',
  path: '/tmp/settings.conf', before: 'A\n', after: 'C\n', net_known: true, added: 1, removed: 1,
}
const operation = (status = 'prepared', extra = {}) => ({
  id: 'undo-operation', source_operation_id: change.operation_id, request_id: requestID,
  status, ...extra,
})
const responseError = (status, code) => ({ response: { status, data: { code } } })
const flush = async () => { for (let i = 0; i < 8; i++) await Promise.resolve() }

try {
  const { createFileUndoController } = await server.ssrLoadModule('/src/ai/fileUndo.ts')
  const { default: FileChanges } = await server.ssrLoadModule('/src/components/AIFileChanges.vue')

  function fixture(overrides = {}, saved = new Map()) {
    timers.clear()
    const states = new Map()
    const calls = { start: [], read: [], request: [] }
    const denied = []
    const api = {
      async startFileUndo(...args) { calls.start.push(args); return operation() },
      async fileUndo(...args) { calls.read.push(args); return operation('completed') },
      async fileUndoRequest(...args) { calls.request.push(args); return operation('completed') },
      ...overrides.api,
    }
    const controller = createFileUndoController({
      api,
      uuid: () => requestID,
      changed(source, value) {
        if (value) states.set(source, value)
        else states.delete(source)
      },
      denied: cause => denied.push(cause),
      storage: {
        getItem: key => saved.get(key) ?? null,
        setItem: (key, value) => saved.set(key, value),
        removeItem: key => saved.delete(key),
      },
      ...overrides.options,
    })
    controllers.push(controller)
    controller.scope('actor-1', 'conversation-1')
    controller.synchronize([{ ...change }])
    return { controller, states, calls, denied, saved, state: () => states.get(change.operation_id) }
  }

  // One direct click starts one request; an acknowledgement never fabricates success.
  {
    const pending = deferred()
    const calls = []
    const f = fixture({ api: { startFileUndo: (...args) => { calls.push(args); return pending.promise } } })
    const starting = f.controller.start(change.operation_id)
    await f.controller.start(change.operation_id)
    assert.equal(calls.length, 1)
    assert.equal(calls[0][0], 'conversation-1')
    assert.equal(calls[0][1], change.operation_id)
    assert.equal(calls[0][2], requestID)
    assert.equal(f.state().submitting, true)
    assert.equal(f.state().operation, undefined)
    pending.resolve(operation())
    await starting
    assert.equal(f.state().operation.status, 'prepared')
    assert.equal(timers.size, 1)
    const callback = [...timers.values()][0]
    timers.clear()
    callback()
    await flush()
    assert.equal(f.calls.read.length, 1)
    assert.equal(f.state().operation.status, 'completed')
    f.controller.synchronize([{ ...change, undo: operation() }])
    assert.equal(f.state().operation.status, 'completed', 'An older projection cannot regress a terminal result')
    assert.deepEqual(change.before, 'A\n')
    assert.deepEqual(change.after, 'C\n')
  }

  // A lost reply only permits reads of the same request, including after reload.
  {
    const saved = new Map()
    const f = fixture({ api: { startFileUndo: async (...args) => { f.calls.start.push(args); throw new Error('connection lost') } } }, saved)
    await f.controller.start(change.operation_id)
    assert.equal(f.state().uncertain, true)
    await f.controller.start(change.operation_id)
    assert.equal(f.calls.start.length, 1)
    assert.deepEqual([...saved.values()], [requestID], 'Do not persist file contents or target credentials')
    f.controller.dispose()
    const restored = fixture({}, saved)
    await flush()
    assert.equal(restored.calls.start.length, 0)
    assert.equal(restored.calls.request[0][1], requestID)
    assert.equal(restored.state().operation.status, 'completed')
  }

  // A query miss is not proof that the original POST cannot still commit.
  {
    const f = fixture({ api: {
      startFileUndo: async () => { throw new Error('timeout') },
      fileUndoRequest: async (...args) => { f.calls.request.push(args); throw responseError(404, 'not_found') },
    } })
    await f.controller.start(change.operation_id)
    await f.controller.query(change.operation_id)
    assert.equal(f.state().uncertain, true)
    assert.equal(f.state().requestID, requestID)
    assert.equal(f.denied.length, 0)
    assert.match(f.state().error, /稍后查询/)
  }

  // A persisted unknown effect is read-only and must never become another POST.
  {
    const f = fixture()
    f.controller.synchronize([{ ...change, undo: operation('unknown') }])
    await f.controller.start(change.operation_id)
    assert.equal(f.calls.start.length, 0)
    await f.controller.query(change.operation_id)
    assert.equal(f.calls.read.length, 1)
    assert.equal(f.state().operation.status, 'completed')
  }

  // Reloads recover the latest undo association while the full round's A→C history stays intact.
  {
    const inverse = { path: change.path, before: 'C\n', after: 'A\n' }
    const projected = { ...change, undo: operation('completed') }
    const f = fixture({ api: { fileUndo: async () => operation('completed', { file_diff: inverse }) } })
    f.controller.synchronize([projected])
    await f.controller.start(change.operation_id)
    assert.equal(f.calls.start.length, 0, 'An already completed source cannot be submitted again')
    await f.controller.query(change.operation_id)
    assert.deepEqual(f.state().operation.file_diff, inverse, 'Use the server whole-round reverse diff')
    assert.equal(projected.before, 'A\n')
    assert.equal(projected.after, 'C\n')
    assert.equal(projected.added, 1)
    assert.equal(projected.removed, 1)
  }

  // Retrying a known failure, then losing its reply, must query the new request, not the old operation.
  {
    const second = '33333333-3333-4333-8333-333333333333'
    let generation = 0
    const f = fixture({
      api: {
        startFileUndo: async () => { throw new Error('timeout') },
        fileUndoRequest: async (...args) => {
          f.calls.request.push(args)
          return operation('completed', { request_id: second })
        },
      },
      options: { uuid: () => generation++ ? requestID : second },
    })
    f.controller.synchronize([{ ...change, undo: operation('failed', { code: 'agent_offline' }) }])
    await f.controller.start(change.operation_id)
    assert.equal(f.state().operation, undefined)
    f.controller.synchronize([{ ...change, undo: operation('failed') }])
    assert.equal(f.state().operation, undefined, 'An older projection cannot replace an unresolved request')
    await f.controller.query(change.operation_id)
    assert.equal(f.calls.request[0][1], second)
    assert.equal(f.calls.read.length, 0)
  }

  // Another entrance may already own the mutation; recover the server association.
  {
    let reads = 0
    const existing = operation('completed', { id: 'other-undo', request_id: '22222222-2222-4222-8222-222222222222' })
    const f = fixture({
      api: { startFileUndo: async () => { throw responseError(409, 'file_undo_already_started') } },
      options: { recover: async () => { reads++; return existing } },
    })
    await f.controller.start(change.operation_id)
    assert.equal(reads, 1)
    assert.equal(f.state().operation.id, existing.id)
    await f.controller.start(change.operation_id)
    assert.equal(reads, 1)
  }

  // Known conflicts remain failures, rather than claimed reversions or retries.
  {
    const f = fixture({ api: { startFileUndo: async () => { throw responseError(409, 'file_undo_file_changed') } } })
    await f.controller.start(change.operation_id)
    assert.match(f.state().error, /文件已变化/)
    assert.equal(f.state().uncertain, false)
    assert.equal(f.state().operation, undefined)
    assert.equal(f.saved.size, 0)
  }

  // A pre-dispatch upgrade refusal is conclusive even though it is HTTP 503.
  for (const code of ['agent_updating', 'outcome_unknown']) {
    const f = fixture({ api: { startFileUndo: async () => { throw responseError(503, code) } } })
    await f.controller.start(change.operation_id)
    assert.equal(f.state().uncertain, code === 'outcome_unknown')
    if (code === 'agent_updating') {
      assert.match(f.state().error, /Agent 正在升级/)
      assert.equal(f.saved.size, 0)
    }
  }

  // Switching account/conversation or unmounting discards late replies and diffs.
  for (const next of ['actor', 'conversation', 'dispose']) {
    const pending = deferred()
    const f = fixture({ api: { startFileUndo: () => pending.promise } })
    const starting = f.controller.start(change.operation_id)
    if (next === 'dispose') f.controller.dispose()
    else f.controller.scope(next === 'actor' ? 'actor-2' : 'actor-1', next === 'conversation' ? 'conversation-2' : 'conversation-1')
    pending.resolve(operation('completed', { file_diff: { path: change.path, before: 'C\n', after: 'A\n' } }))
    await starting
    assert.equal(f.states.size, 0)
  }

  // Resource denial belongs to this file. An expired login invalidates the session.
  {
    const f = fixture({ api: { startFileUndo: async () => { throw responseError(403, 'access_denied') } } })
    await f.controller.start(change.operation_id)
    assert.equal(f.state().error, '已无权访问此资源')
    assert.equal(f.denied.length, 0)
  }
  {
    const f = fixture({ api: { fileUndo: async () => { throw responseError(403, 'access_denied') } } })
    f.controller.synchronize([{ ...change, undo: operation('unknown') }])
    await f.controller.query(change.operation_id)
    assert.equal(f.state().error, '已无权访问此资源')
    assert.equal(f.state().operation.status, 'unknown')
    assert.equal(f.denied.length, 0)
  }
  {
    const f = fixture({ api: { fileUndo: async () => { throw responseError(401, 'unauthorized') } } })
    f.controller.synchronize([{ ...change, undo: operation('unknown') }])
    await f.controller.query(change.operation_id)
    assert.equal(f.states.size, 0)
    assert.equal(f.denied.length, 1)
  }

  // Both AI entrances render this shared row, with no AI approval or confirmation step.
  const render = undo => renderToString(createSSRApp(FileChanges, {
    changes: [{ ...change, undo }], conversationId: 'conversation-1', actorId: 'actor-1',
  }))
  const idle = await render()
  assert.match(idle, /撤销本轮对/)
  assert.doesNotMatch(idle, /批准本次|确认撤销|预览/)
  const completed = await render(operation('completed'))
  assert.match(completed, /已撤销/)
  assert.match(completed, /\+1/)
  assert.match(completed, /-1/)
  const preparing = await render(operation('prepared'))
  assert.match(preparing, /撤销中/)
  const unknown = await render(operation('unknown'))
  assert.match(unknown, /结果待确认/)
  assert.match(unknown, /查询/)
  assert.doesNotMatch(unknown, /撤销本轮对/)
  assert.equal(timers.size, 0, 'SSR must not start polling')
  console.log('File undo passed: direct action, exact request recovery, polling, conflicts, owner isolation and shared-row rendering.')
} finally {
  controllers.forEach(controller => controller.dispose())
  globalThis.setTimeout = oldTimeout
  globalThis.clearTimeout = oldClearTimeout
  await server.close()
}
