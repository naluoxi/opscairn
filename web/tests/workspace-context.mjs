import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const {
    createWorkspaceAttachment,
    snapshotWorkspaceReferences,
    workspaceReferenceTitle,
    WORKSPACE_SELECTION_LIMIT,
    WORKSPACE_MESSAGE_LIMIT,
  } = await server.ssrLoadModule('/src/ai/workspaceContext.ts')
  const pve = { kind: 'host', id: '123', name: 'PVE', transport: 'ssh', connectionId: 'private-connection' }
  const dsm = { kind: 'host', id: '124', name: 'DSM' }
  const database = { kind: 'database', id: '567', name: '业务库', credential: 'private-credential' }
  const selection = { text: '  first\nsecond\n' }
  const terminal = createWorkspaceAttachment(pve, selection)
  const target = createWorkspaceAttachment(dsm)
  const sql = createWorkspaceAttachment(database, { text: 'SELECT 1;\n', startLine: 3, endLine: 3 })
  pve.name = 'changed'
  selection.text = 'replacement'

  const draft = '请解释这段内容，先不要执行。\n'
  const refs = snapshotWorkspaceReferences(draft, [terminal, target, sql])
  assert.deepEqual(refs, [
    { kind: 'terminal_excerpt', source: { kind: 'host', id: '123', name: 'PVE' }, text: '  first\nsecond\n' },
    { kind: 'target', target: dsm },
    { kind: 'sql_excerpt', source: { kind: 'database', id: '567', name: '业务库' }, text: 'SELECT 1;\n', start_line: 3, end_line: 3 },
  ])
  assert.deepEqual(snapshotWorkspaceReferences('', [terminal]), [refs[0]])
  assert.deepEqual(snapshotWorkspaceReferences(draft, []), [])
  assert.ok(Object.isFrozen(refs))
  assert.ok(Object.isFrozen(terminal.reference.source))
  assert.throws(() => { terminal.reference.text = 'changed' }, TypeError)
  assert.deepEqual(refs.map(workspaceReferenceTitle), ['PVE · 终端片段', 'DSM · 目标', '业务库 · SQL 片段'])

  for (const text of ['', ' \t\n', 'a\0b']) {
    assert.throws(() => createWorkspaceAttachment(pve, { text }), /文本无效/)
  }
  for (const range of [{ startLine: 0, endLine: 1 }, { startLine: 3, endLine: 2 }, { startLine: 1.5, endLine: 2 }, { startLine: 1 }, { endLine: 2 }]) {
    assert.throws(() => createWorkspaceAttachment(database, { text: 'selected', ...range }), /行号/)
  }
  const limit = createWorkspaceAttachment(pve, { text: 'a'.repeat(WORKSPACE_SELECTION_LIMIT) })
  const unicode = '界'.repeat(Math.floor(WORKSPACE_SELECTION_LIMIT / 3))
  assert.ok(createWorkspaceAttachment(pve, { text: unicode }))
  assert.throws(() => createWorkspaceAttachment(pve, { text: unicode + '界' }), /16 KiB/)
  assert.throws(() => snapshotWorkspaceReferences('', Array(5).fill(target)), /最多添加 4/)
  assert.throws(() => snapshotWorkspaceReferences('', Array(4).fill(limit)), /64 KiB/)
  assert.deepEqual(snapshotWorkspaceReferences('a'.repeat(WORKSPACE_MESSAGE_LIMIT), []), [])
  assert.throws(() => snapshotWorkspaceReferences('你'.repeat(22000), []), /64 KiB/)
  const remaining = WORKSPACE_MESSAGE_LIMIT - dsm.name.length
  assert.ok(snapshotWorkspaceReferences('a'.repeat(remaining), [target]))
  assert.throws(() => snapshotWorkspaceReferences('a'.repeat(remaining + 1), [target]), /64 KiB/)
  assert.throws(() => createWorkspaceAttachment({ ...pve, id: 'invalid' }), /引用无效/)
  console.log('Workspace reference roles, snapshots and UTF-8 budgets passed')
} finally {
  await server.close()
}
