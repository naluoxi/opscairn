import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
const oldWindow = globalThis.window
const oldFetch = globalThis.fetch
globalThis.window = new EventTarget()
try {
  const { captureFiles, fileClipboard, clipboardBusy, pasteFiles, pasteProblem, clearFileClipboard } = await server.ssrLoadModule('/src/stores/fileClipboard.ts')
  const { filesApi } = await server.ssrLoadModule('/src/apis/files.ts')
  const source = { kind: 'asset', path: '/source', target: { hostId: '1', agentId: 'a' } }
  const destination = { ...source, path: '/target' }
  const files = [{ name: 'a', path: '/source/a' }, { name: 'b', path: '/source/b' }]
  let requests = 0
  globalThis.fetch = async () => { requests++; return new Response(JSON.stringify({ state: 'completed', loaded: 1, total: 1 }) + '\n', { headers: { 'Content-Type': 'application/x-ndjson' } }) }
  captureFiles('copy', source, files)
  assert.equal(requests, 0, 'recording clipboard has zero remote side effects')
  source.path = '/changed'
  files[0].name = 'changed'
  assert.equal(fileClipboard.value.source.path, '/source')
  assert.equal(fileClipboard.value.files[0].name, 'a')
  await pasteFiles(destination, true)
  assert.equal(requests, 2)
  assert.equal(fileClipboard.value.files.length, 2, 'copy clipboard supports later explicit paste')
  clearFileClipboard()
  captureFiles('cut', fileClipboard.value?.source ?? { ...source, path: '/source' }, [{ name: 'a', path: '/source/a' }, { name: 'b', path: '/source/b' }])
  assert.ok(pasteProblem({ ...destination, target: { hostId: '2', agentId: 'b' } }, true))
  assert.ok(pasteProblem(destination, false))
  filesApi.moveAttributes = async (_, path) => ({ path, version: 'v' })
  let moves = 0
  filesApi.move = async () => { moves++; if (moves === 2) throw { response: { status: 403 }, message: 'denied' } }
  await pasteFiles(destination, true)
  assert.equal(moves, 2)
  assert.deepEqual(fileClipboard.value.files.map(file => file.name), ['b'], 'known successes removed, refused and unattempted cut entries retained')
  filesApi.move = async () => { throw { response: { status: 400, data: { code: 'outcome_unknown' } }, message: 'unknown' } }
  await pasteFiles(destination, true)
  assert.equal(fileClipboard.value.unknown, true)
  assert.ok(pasteProblem(destination, true))
  clearFileClipboard()
  captureFiles('copy', { ...source, path: '/source' }, [{ name: 'a', path: '/source/a' }, { name: 'b', path: '/source/b' }])
  requests = 0
  globalThis.fetch = async () => { requests++; return new Response(JSON.stringify({ state: 'unknown', loaded: 0, total: 1 }) + '\n', { headers: { 'Content-Type': 'application/x-ndjson' } }) }
  await pasteFiles(destination, true)
  assert.equal(requests, 1, 'unknown stops queue and never retries')
  assert.equal(fileClipboard.value.unknown, true)
  clipboardBusy.value = true
  clearFileClipboard()
  assert.ok(fileClipboard.value, 'cannot replace clipboard during an operation')
  clipboardBusy.value = false
  clearFileClipboard()
  captureFiles('copy', { ...source, path: '/source' }, [{ name: 'a', path: '/source/a' }])
  let release
  requests = 0
  globalThis.fetch = async () => {
    requests++
    await new Promise(resolve => { release = resolve })
    return new Response(JSON.stringify({ state: 'completed', loaded: 1, total: 1 }) + '\n', { headers: { 'Content-Type': 'application/x-ndjson' } })
  }
  const running = pasteFiles(destination, true)
  await pasteFiles(destination, true)
  captureFiles('cut', source, files)
  assert.equal(requests, 1, 'concurrent paste does not dispatch a duplicate')
  assert.equal(fileClipboard.value.mode, 'copy', 'capture cannot replace an active operation')
  release()
  await running
  for (const [status, code] of [[502, undefined], [400, 'outcome_unknown']]) {
    clearFileClipboard()
    captureFiles('copy', { ...source, path: '/source' }, [{ name: 'a', path: '/source/a' }])
    globalThis.fetch = async () => new Response(JSON.stringify({ error: 'unconfirmed', code }), { status, headers: { 'Content-Type': 'application/json' } })
    await pasteFiles(destination, true)
    assert.equal(fileClipboard.value.unknown, true, 'HTTP ambiguity cannot be treated as a safe failure')
  }
  const { tr } = await server.ssrLoadModule('/src/i18n/index.ts')
  const { fileTransfers } = await server.ssrLoadModule('/src/stores/fileTransfers.ts')
  for (const [status, code] of [[503, 'agent_updating'], [503, 'outcome_unknown'], [503, undefined], [408, undefined]]) {
    globalThis.fetch = async () => Response.json({ code }, { status })
    filesApi.move = async () => { throw { response: { status, data: { code } } } }
    for (const mode of ['copy', 'cut']) {
      captureFiles(mode, { ...source, path: '/source' }, [{ name: 'a', path: '/source/a' }])
      await pasteFiles(destination, true)
      assert.equal(fileClipboard.value.unknown, code !== 'agent_updating')
      const transfer = fileTransfers.value.at(-1)
      assert.equal(transfer.failed, true)
      if (code === 'agent_updating') assert.ok(transfer.details[0].endsWith(tr('common.forms.agentUpdating')))
      if (code === 'outcome_unknown') {
        assert.equal(transfer.state, tr('common.status.unknown'))
        assert.ok(transfer.details[0].endsWith(tr('files.fileClipboard.resultWeiConfirm')))
      }
    }
  }
  console.log('Clipboard capture/clone, destination limits, partial cut retention, unknown stop and busy guards passed')
} finally {
  globalThis.window = oldWindow
  globalThis.fetch = oldFetch
  await server.close()
}
