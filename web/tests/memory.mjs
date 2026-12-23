import assert from 'node:assert/strict'
import { createSSRApp, h } from 'vue'
import { renderToString } from '@vue/server-renderer'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()

try {
  const { turnMemoryChanges } = await server.ssrLoadModule('/src/ai/memoryChanges.ts')
  const { toolPresentation } = await server.ssrLoadModule('/src/ai/toolPresentation.ts')
  const { toolSummary } = await server.ssrLoadModule('/src/ai/activity.ts')
  const { default: MemoryChanges } = await server.ssrLoadModule('/src/components/AIMemoryChanges.vue')
  const entry = { id: '2111318984589451264', kind: 'personal', summary: '优先报告当前结果', body: '随后说明剩余事项。', fact_type: 'fact', related_host_ids: [], version: '1' }
  const { default: EntryContent } = await server.ssrLoadModule('/src/components/MemoryEntryContent.vue')
  const renderEntry = source => renderToString(createSSRApp(EntryContent, {
    entry: { ...entry, content: "完整记忆内容", source, created_at: '2026-11-01T00:00:00Z', updated_at: '2026-11-01T10:00:00Z' },
    hostNames: {},
  }))
  assert.match(await renderEntry(undefined), /完整记忆内容/)
  assert.doesNotMatch(await renderEntry(undefined), /人工维护|AI 维护|MCP/)
  assert.doesNotMatch(await renderEntry({ kind: 'unknown' }), /人工维护|AI 维护|MCP/)
  assert.match(await renderEntry({ kind: 'manual' }), /人工维护/)
  assert.match(await renderEntry({ kind: 'ai' }), /AI 维护/)
  const mcpEntry = await renderEntry({ kind: 'mcp', tool_call_id: 'internal-call' })
  assert.match(mcpEntry, /通过 MCP 维护/)
  assert.doesNotMatch(mcpEntry, /人工维护|AI 维护|internal-call/)
  const created = { id: entry.id, kind: entry.kind, summary: entry.summary, action: 'created', version: '1', after: entry }
  const saved = Object.freeze([created])
  assert.deepEqual(turnMemoryChanges({ status: 'running', memory_changes: saved }), [])
  assert.deepEqual(turnMemoryChanges({ status: 'completed', output: '我已经记住了。' }), [], 'Model claims never manufacture persisted effects')
  for (const status of ['completed', 'failed', 'cancelled', 'interrupted']) {
    assert.equal(turnMemoryChanges({ status, memory_changes: saved }), saved, 'Committed changes remain visible after a later failure or stop')
  }
  assert.equal(await renderToString(createSSRApp(MemoryChanges, { changes: [] })), '<!---->')
  const updated = {
    ...created,
    action: 'updated', version: '2',
    before: entry,
    after: { ...entry, summary: '<img src=x onerror=alert(1)>', body: '<script>not executable</script>', version: '2' },
  }
  const html = await renderToString(createSSRApp(MemoryChanges, { changes: [updated] }))
  assert.ok(html.includes('本轮记忆修改'))
  assert.ok(html.includes('修改前') && html.includes('修改后') && html.includes('更新'))
  assert.ok(html.includes(entry.body))
  assert.ok(html.includes('&lt;script&gt;not executable&lt;/script&gt;'))
  assert.ok(!html.includes('<script>not executable</script>'))
  assert.ok(html.includes('&lt;img src=x onerror=alert(1)&gt;'))
  for (const action of ['created', 'deleted', 'restored']) {
    const rendered = await renderToString(createSSRApp(MemoryChanges, { changes: [{ ...created, action }] }))
    assert.ok(rendered.includes({ created: '新增', deleted: '删除', restored: '恢复' }[action]))
  }

  const changedFact = await renderToString(createSSRApp(MemoryChanges, { changes: [{
    ...updated, before: entry, after: { ...entry, fact_type: 'hypothesis', version: '2' },
  }] }))
  assert.ok(changedFact.includes('内容性质：事实') && changedFact.includes('内容性质：待验证推测'))
  assert.ok(!html.includes('内容性质：'), 'Unchanged metadata does not add repeated fields')
  const changedHosts = await renderToString(createSSRApp(MemoryChanges, { changes: [{
    ...updated,
    before: { ...entry, related_host_ids: ['private-host-before'] },
    after: { ...entry, related_host_ids: ['private-host-after'], version: '2' },
  }] }))
  assert.ok(changedHosts.includes('关联资产：1 个') && changedHosts.includes('关联资产已调整：1 个'), 'Equal counts still identify a changed asset set')
  assert.ok(!changedHosts.includes('private-host-before') && !changedHosts.includes('private-host-after'), 'Asset references are not disclosed in change summaries')
  const reorderedHosts = await renderToString(createSSRApp(MemoryChanges, { changes: [{
    ...updated,
    before: { ...entry, related_host_ids: ['a', 'b'] },
    after: { ...entry, related_host_ids: ['b', 'a'], version: '2' },
  }] }))
  assert.ok(!reorderedHosts.includes('关联资产已调整'), 'Asset set order does not manufacture a change')

  const content = '完整记忆内容'
  const currentList = toolPresentation({ name: 'memory_list', arguments: {}, result: { items: [{ content, fact_type: 'fact' }] } }, {})
  assert.deepEqual(currentList.tables[0].rows, [[content, '事实']])
  const currentRead = toolPresentation({ name: 'memory_read', arguments: { memory_id: entry.id }, result: { content } }, {})
  assert.ok(currentRead.messages.includes(content))
  // Existing conversations retain their original tool results.
  const listed = toolPresentation({ name: 'memory_list', arguments: { kind: 'machine' }, result: { items: [{ summary: '配置入口在 /etc/demo.conf', fact_type: 'fact', body: 'large body should not be listed' }], next_offset: null } }, {})
  assert.deepEqual(listed.tables[0], { columns: ['记忆内容', '性质'], rows: [['配置入口在 /etc/demo.conf', '事实']] })
  assert.ok(!JSON.stringify(listed).includes('large body should not be listed'))
  const read = toolPresentation({ name: 'memory_read', arguments: { memory_id: entry.id }, result: entry }, {})
  assert.ok(read.fields.some(field => field.label === '摘要' && field.value === entry.summary))
  assert.ok(read.messages.includes(entry.body))
  const noChange = toolPresentation({ name: 'memory_save', arguments: {}, result: { changed: false, entry } }, {})
  assert.ok(noChange.fields.some(field => field.value === '内容未变化'))
  const unknown = toolPresentation({ name: 'memory_save', arguments: {}, result: { error: { code: 'tool_error', reason_code: 'memory_outcome_unknown', message: 'internal English diagnostic' } } }, {})
  assert.equal(unknown.state, '未知')
  assert.deepEqual(unknown.messages, ['请先查看记忆记录。'])
  assert.ok(!unknown.messages.includes('internal English diagnostic'))
  assert.equal(toolSummary({ name: 'memory_list', arguments: { kind: 'environment', query: '应用链路' } }, {}), '环境记忆 · 应用链路')

  // Exercise the actual component state after another editor advances the
  // content version. Reloading readers must also advance the version used by
  // the next sharing mutation; a list-only reload would conflict forever.
  const previousWindow = globalThis.window
  globalThis.window = new EventTarget()
  try {
    const { memoryApi } = await server.ssrLoadModule('/src/apis/memory.ts')
    const { userApi } = await server.ssrLoadModule('/src/apis/users.ts')
    const { default: MemoryList } = await server.ssrLoadModule('/src/components/MemoryList.vue')
    const requests = []
    const current = { ...entry, kind: 'environment', version: '2', can_write: true }
    memoryApi.list = async () => ({ items: [] })
    memoryApi.read = async () => {
      requests.push('entry')
      return current
    }
    memoryApi.readers = async () => {
      requests.push('readers')
      return { user_ids: ['2'] }
    }
    userApi.list = async () => [{ id: '2', username: 'reader', role: 'user', enabled: true }]
    memoryApi.setReaders = async (entry, readers) => {
      assert.equal(entry.version, '2', 'The resumed sharing mutation uses the reloaded content version')
      assert.deepEqual(readers, ['2', '3'])
      return { ...entry, version: '3' }
    }
    let state
    // Rendering is irrelevant to this state transition; snapshots above cover
    // the change-list rendering. Keep real setup, route hooks and API calls.
    const originalRender = MemoryList.ssrRender
    MemoryList.ssrRender = () => {}
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: MemoryList, props: { kind: 'environment', hosts: [] } }] })
    const app = createSSRApp({ render: () => h(RouterView) })
    app.use(router)
    app.mixin({ created() { if (this.$options.__name === 'MemoryList') state = this.$.setupState } })
    await router.push('/')
    await router.isReady()
    await renderToString(app)
    MemoryList.ssrRender = originalRender
    assert.equal(state.sourceLabel({ kind: 'manual' }), '人工')
    assert.equal(state.sourceLabel({ kind: 'ai' }), 'AI')
    assert.equal(state.sourceLabel({ kind: 'mcp' }), 'MCP')
    assert.equal(state.sourceLabel({ kind: 'unknown' }), '—')
    assert.equal(state.sourceLabel(undefined), '—')
    state.selected = { ...current, version: '1' }
    await state.reloadReaders()
    assert.deepEqual(requests, ['entry', 'readers'])
    assert.equal(state.selected.version, '2')
    state.readers = ['2', '3']
    await state.saveReaders()
    assert.equal(state.selected.version, '3')
    requests.length = 0
    memoryApi.read = async () => { throw { response: { status: 403 } } }
    await state.loadReaders()
    assert.deepEqual(requests, [], 'Denied detail reads do not continue fetching sharing data')
    assert.equal(state.selected, undefined)
    assert.deepEqual(state.readers, [])
  } finally {
    globalThis.window = previousWindow
  }
  console.log('Memory UI checks passed: persisted effects, post-stop display, escaped snapshots, compact tool results and memory failure presentation.')
} finally {
  await server.close()
}
