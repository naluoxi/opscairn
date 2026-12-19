import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
const originalFetch = globalThis.fetch
try {
  const { startFileTransfer, finishFileTransfer, fileTransferTone, clearFileTransfers } = await server.ssrLoadModule('/src/stores/fileTransfers.ts')
  const { runFileCopyBatch } = await server.ssrLoadModule('/src/utils/fileCopyBatch.ts')
  const { useDirectoryHistory } = await server.ssrLoadModule('/src/composables/useDirectoryHistory.ts')
  const { copyDestinationProblem } = await server.ssrLoadModule('/src/utils/fileCopySelection.ts')
  const history = useDirectoryHistory()
  const independent = useDirectoryHistory()
  assert.equal(history.previous.value, undefined)
  history.commit('/')
  history.commit('/配置')
  history.commit('/配置/生产')
  const back = history.previous.value
  history.commit(back.path, back.index)
  assert.equal(history.next.value.path, '/配置/生产')
  history.commit('/配置')
  assert.equal(history.next.value.path, '/配置/生产', 're-reading the same directory does not duplicate navigation')
  history.commit('/日志')
  assert.equal(history.next.value, undefined, 'a new successful navigation truncates the forward branch')
  assert.equal(history.previous.value.path, '/配置')
  assert.equal(independent.previous.value, undefined, 'separate panels have separate history')
  history.reset()
  assert.equal(history.previous.value, undefined)
  assert.equal(history.next.value, undefined)
  history.commit('/new-root')
  assert.equal(history.previous.value, undefined, 'changing source starts a new history root')
  const asset = { kind: 'asset', path: '/data', target: { hostId: '1', agentId: '2' } }
  const directory = [{ name: 'logs', path: '/data/logs', directory: true }]
  assert.ok(copyDestinationProblem(asset, { ...asset, path: '/data/' }, directory))
  assert.ok(copyDestinationProblem(asset, { ...asset, path: '/data/logs/child' }, directory))
  assert.equal(copyDestinationProblem(asset, { ...asset, path: '/backup' }, directory), '')
  assert.equal(copyDestinationProblem(asset, { ...asset, target: { hostId: '1', connectionId: '3' } }, directory), '', 'other account roots must be resolved by the backend')
  assert.ok(copyDestinationProblem({ kind: 'personal', path: '/' }, { kind: 'personal', path: '/backup' }, directory))
  const source = { kind: 'personal', path: '/' }
  const destination = { kind: 'asset', path: '/target', target: { hostId: '1', agentId: '2' } }
  const files = [{ name: 'first.txt', path: '/first.txt' }, { name: 'second.txt', path: '/second.txt' }]
  const response = (event) => new Response(`${JSON.stringify(event)}\n`, { headers: { 'Content-Type': 'application/x-ndjson' } })
  let calls = 0
  globalThis.fetch = async () => {
    calls++
    return response({ state: 'completed', loaded: 4, total: 4, skipped: ['/source/link'] })
  }
  const skipped = await runFileCopyBatch(source, destination, files, new AbortController().signal, () => {})
  assert.equal(calls, 2)
  assert.equal(skipped.completed, 2)
  assert.equal(skipped.state, '部分跳过')
  assert.equal(fileTransferTone(skipped), 'warning', 'skipped entries must not render as complete success')
  assert.ok(skipped.details.includes('已跳过链接或特殊文件：/source/link'))

  calls = 0
  globalThis.fetch = async () => {
    calls++
    return response({ state: 'unknown', error: '结果未确认', loaded: 2, total: 4 })
  }
  const unknown = await runFileCopyBatch(source, destination, files, new AbortController().signal, () => {})
  assert.equal(calls, 1, 'an unknown result stops the batch without retrying or dispatching the next file')
  assert.equal(unknown.state, '未知')
  assert.equal(fileTransferTone(unknown), 'warning')
  assert.equal(unknown.completed, 0)
  assert.deepEqual(unknown.details, ['/first.txt：刷新目标目录，检查复制结果'])

  calls = 0
  globalThis.fetch = async () => {
    calls++
    return Response.json({ code: 'outcome_unknown', error: 'internal message' }, { status: 400 })
  }
  const uncertain = await runFileCopyBatch(source, destination, files, new AbortController().signal, () => {})
  assert.equal(calls, 1)
  assert.equal(fileTransferTone(uncertain), 'warning')
  assert.deepEqual(uncertain.details, unknown.details)

  calls = 0
  globalThis.fetch = async () => {
    calls++
    return response(calls === 1 ? { state: 'failed', error: '同名目标已存在' } : { state: 'completed', loaded: 4, total: 4 })
  }
  const partial = await runFileCopyBatch(source, destination, files, new AbortController().signal, () => {})
  assert.equal(calls, 2, 'a known per-file failure still permits the next root entry')
  assert.equal(partial.completed, 1)
  assert.equal(fileTransferTone(partial), 'warning')

  const controller = new AbortController()
  controller.abort()
  const cancelled = await runFileCopyBatch(source, destination, files, controller.signal, () => {})
  assert.equal(calls, 2, 'a cancelled batch must not send a new request')
  assert.equal(fileTransferTone(cancelled), 'cancelled')
  assert.equal(cancelled.percentage, 0, 'cancellation must not fabricate 100% completion')
  const inFlightController = new AbortController()
  globalThis.fetch = async () => {
    calls++
    inFlightController.abort()
    throw new DOMException('Aborted after dispatch', 'AbortError')
  }
  const pending = await runFileCopyBatch(source, destination, files, inFlightController.signal, () => {})
  assert.equal(calls, 3, 'cancelling an in-flight request must not send another file')
  assert.equal(pending.state, '未知', 'browser cancellation cannot establish the remote publish outcome')
  assert.equal(fileTransferTone(pending), 'warning')
  assert.deepEqual(pending.details, ['刷新目标目录，检查复制结果'])
  const failed = startFileTransfer('上传文件')
  failed.percentage = 45
  finishFileTransfer(failed, '上传失败', true)
  assert.equal(fileTransferTone(failed), 'error')
  assert.equal(failed.percentage, 45)
  finishFileTransfer(failed, '已完成')
  assert.equal(fileTransferTone(failed), 'success')
  assert.equal(failed.percentage, 100)
  clearFileTransfers()
  console.log('File management checks passed: panel history/branches/isolation, destination guards, skipped/partial/unknown/cancelled outcomes and no unknown retry.')
} finally {
  globalThis.fetch = originalFetch
  await server.close()
}
