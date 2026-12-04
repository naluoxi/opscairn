import assert from 'node:assert/strict'
import { Marked } from 'marked'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { activitySegments, turnTimeline, turnDuration, canonicalToolName, finishLiveReasoning, tokenRate, toolResourceNames, toolState, toolSummary } = await server.ssrLoadModule('/src/ai/activity.ts')
  const { messageAnchorKey, messageNavigation } = await server.ssrLoadModule('/src/ai/messageNavigation.ts')
  const guide = id => ({ id, mode: 'steer', status: 'included', content: '引导 ' + id })
  const marker = id => ({ type: 'user_message', message_id: id })
  const reply = text => ({ type: 'text', text })
  const opening = {
    id: 't1', input: '请核对站点', output: '旧的累积输出不参与分段归属',
    user_messages: [guide('m2'), guide('m1'), { ...guide('q'), mode: 'queue', status: 'pending' }],
    segments: [
      { type: 'reasoning', text: '隐藏推理' }, { type: 'tool', tool_id: 'tool' },
      reply(' '), reply('**已确认**[入口](https://example.test)正常。\n| 节点 | 峰值 |\n| --- | --- |\n| A | 9 |'),
      reply('后续的工具说明'), marker('m1'), marker('m2'), { type: 'compacted' }, reply('最新答复'),
    ],
  }
  const items = messageNavigation([
    opening, { id: 'bg', source: 'execution', input: '后台执行结束', output: '执行完成' },
    { id: 't2', input: '新的排队发言', output: '旧格式的真实输出' },
    { id: 't3', input: '', images: [{}, {}], output: '' },
  ])
  assert.deepEqual(items, [
    { key: messageAnchorKey('t1'), turnId: 't1', title: opening.input, reply: '已确认入口正常。' },
    { key: messageAnchorKey('t1', 'm1'), turnId: 't1', messageId: 'm1', title: '引导 m1' },
    { key: messageAnchorKey('t1', 'm2'), turnId: 't1', messageId: 'm2', title: '引导 m2', reply: '最新答复' },
    { key: messageAnchorKey('t2'), turnId: 't2', title: '新的排队发言', reply: '旧格式的真实输出' },
    { key: messageAnchorKey('t3'), turnId: 't3', title: '2 张图片' },
  ])
  const liveNavigation = { id: 'stream', status: 'running', input: '实时', output: '不会补入的旧正文',
    public_thinking: '临时推理', segments: [{ type: 'reasoning', text: '隐藏摘要' }] }
  const [waiting] = messageNavigation([liveNavigation])
  assert.equal(waiting.reply, undefined)
  liveNavigation.segments.push(reply('首'))
  assert.equal(messageNavigation([liveNavigation])[0].reply, '首')
  liveNavigation.segments.at(-1).text += '句'
  assert.deepEqual(messageNavigation([liveNavigation])[0], { ...waiting, reply: '首句' })
  liveNavigation.segments.push(reply('没有归属到另一条用户发言'))
  assert.deepEqual(messageNavigation([structuredClone(liveNavigation)]), messageNavigation([liveNavigation]))
  const cjk = reply('**少算原因：**')
  const streamed = { ...liveNavigation, segments: [cjk] }
  assert.equal(messageNavigation([streamed])[0].reply, '少算原因：')
  cjk.text += '原简报'
  assert.equal(messageNavigation([streamed])[0].reply, '少算原因：原简报')
  assert.equal(messageNavigation([{ id: 'saved', input: '问题', output: cjk.text }])[0].reply, '少算原因：原简报')

  const { cjkStrong } = await server.ssrLoadModule('/src/ai/cjkStrong.ts')
  const markdown = new Marked(cjkStrong, { breaks: true })
  const standard = new Marked({ breaks: true })
  for (const [text, html] of [
    ['另见**「说明**及细节', '另见<strong>「说明</strong>及细节'],
    ['原因は**「集計漏れ」**です', '原因は<strong>「集計漏れ」</strong>です'],
    ['**결과:**다음', '<strong>결과:</strong>다음'],
    ['**告警：**Panel，**摘要：**原简报', '<strong>告警：</strong>Panel，<strong>摘要：</strong>原简报'],
  ]) {
    assert.equal(markdown.parse(text).trim(), '<p>' + html + '</p>', text)
  }
  for (const text of [
    '**Reason:** original report', '**Reason:**original report', '**少算原因**：原简报',
    'A**(注：**后', '** 原因：**后', '**原因： **后', '**未闭合：',
    '*原因：*后', '__原因：__后', '_原因：_后', '***原因：***后', '***原因：**后', '~~原因：~~后',
    '**_原因_：**后', '**[来源](https://example.test/)：**后', '**`代码`：**后',
    '\\*\\*原因：\\*\\*后', '\\***原因：**后', '**原因：\\**后', '`**原因：**后`', '```text\n**原因：**后\n```',
  ]) {
    assert.equal(markdown.parse(text), standard.parse(text), text)
  }
  const background = { ...liveNavigation, source: 'execution', user_messages: [guide('extra')], segments: [
    reply('后台自己的回复'), marker('extra'), reply('回复你的引导'),
  ] }
  assert.deepEqual(messageNavigation([background]).map(item => [item.title, item.reply]), [['引导 extra', '回复你的引导']])
  assert.deepEqual(messageNavigation([{ ...liveNavigation, segments: [reply('![附件](https://example.test/internal.png)'), reply('真正的回复')] }])[0].reply, '真正的回复')
  assert.deepEqual(messageNavigation([{ ...liveNavigation, input: '🌿'.repeat(180), segments: [] }])[0].title, '🌿'.repeat(159) + '…')
  const tools = ['1', '2', '3'].map(id => ({ id, status: 'completed', name: 'list_assets', arguments: {} }))
  const segments = [
    { type: 'reasoning', text: 'first', summary_state: 'done', started_at_ms: 1000 },
    { type: 'reasoning', text: 'second', summary_state: 'done' },
    { type: 'tool', tool_id: '1' }, { type: 'tool', tool_id: '2' },
    { type: 'text', text: 'progress' }, { type: 'tool', tool_id: '3' },
    { type: 'reasoning', text: 'last', summary_state: 'done' }, { type: 'text', text: 'answer' },
  ]
  const groups = activitySegments({ segments, tools })
  assert.deepEqual(groups.map(group => group.type), ['tool', 'text', 'tool', 'text'])
  assert.deepEqual(groups[0].tools.map(tool => tool.id), ['1', '2'])
  assert.equal(groups[1].text, 'progress')
  assert.equal(groups[2].tools[0].id, '3')
  assert.equal(groups[3].text, 'answer')
  const completed = {
    status: 'completed', segments, tools,
    created_at: '2026-10-25T10:00:00+08:00',
    finished_at: '2026-10-25T10:05:27.700+08:00',
  }
  const original = JSON.stringify(completed)
  assert.deepEqual(activitySegments(completed), groups)
  assert.deepEqual(turnTimeline(completed), { process: groups.slice(0, -1), reply: groups[3], foldable: true })
  assert.equal(turnDuration(completed), '5 分钟 27 秒')
  assert.equal(turnDuration({ ...completed, finished_at: '2026-10-25T10:00:18.900+08:00' }), '18 秒')
  assert.equal(turnDuration({ ...completed, finished_at: '2026-10-25T10:00:59.999+08:00' }), '59 秒')
  assert.equal(turnDuration({ ...completed, finished_at: '2026-10-25T10:01:00+08:00' }), '1 分钟 00 秒')
  assert.equal(turnDuration({ ...completed, finished_at: '2026-10-25T10:01:02+08:00' }), '1 分钟 02 秒')
  assert.equal(JSON.stringify(completed), original)
  for (const status of ['running', 'failed', 'cancelled', 'interrupted']) {
    assert.deepEqual(activitySegments({ ...completed, status }), groups)
    assert.deepEqual(turnTimeline({ ...completed, status }), { process: groups.slice(0, -1), reply: groups[3], foldable: false })
  }
  assert.equal(turnTimeline({ status: 'completed', output: 'plain' }).foldable, false)
  assert.deepEqual(activitySegments({ status: 'completed', output: 'plain' }).map(part => part.text), ['plain'])
  const guided = activitySegments({ ...completed, segments: [
    segments[0], segments[2], { type: 'user_message', message_id: 'guide' }, segments[5], segments[7],
  ] })
  assert.deepEqual(guided.map(part => part.type), ['tool', 'user_message', 'tool', 'text'])
  assert.deepEqual(turnTimeline(completed, guided), { process: guided.slice(0, -1), reply: guided[3], foldable: true })
  const compacted = turnTimeline({ status: 'completed', output: 'answer', tools, usage: { compacted: true } })
  assert.deepEqual(compacted.process.map(part => part.type), ['tool', 'compacted'])
  assert.equal(compacted.reply.text, 'answer')
  const oldCompleted = activitySegments({ status: 'completed', reasoning_summary: 'unmarked', output: 'answer', tools })
  assert.deepEqual(oldCompleted.map(part => part.type), ['tool', 'text'])
  assert.equal(oldCompleted[1].text, 'answer')
  const mixed = activitySegments({ tools, segments: [
    { type: 'reasoning', text: 'unmarked' },
    { type: 'tool', tool_id: 'missing' }, segments[2], segments[2],
    { type: 'reasoning', text: 'unknown marker', summary_state: 'other' },
    { type: 'reasoning', text: 'partial summary', summary_state: 'partial' },
  ] })
  assert.deepEqual(mixed.map(part => part.type), ['tool'])
  assert.equal(mixed[0].tools.length, 1)
  const interruptedBySummaries = activitySegments({ status: 'completed', tools, segments: [
    segments[2], segments[0], segments[3], segments[1], segments[5], segments[7],
  ] })
  assert.deepEqual(interruptedBySummaries.map(part => part.type), ['tool', 'text'])
  assert.deepEqual(interruptedBySummaries[0].tools.map(tool => tool.id), ['1', '2', '3'])
  const first = { type: 'reasoning', text: '第一步', summary_state: 'streaming' }
  const second = { ...first, text: '第二步' }
  const thinking = { status: 'running', phase: 'reasoning', segments: [first, second] }
  assert.deepEqual(activitySegments(thinking).map(part => part.summaryText), ['第二步'])
  const done = { ...first, summary_state: 'done', duration_ms: 7 }
  const next = { ...second, summary_state: 'done', duration_ms: 5 }
  const visible = (parts) => activitySegments({ ...thinking, segments: parts, tools })
    .map(part => [part.summaryText, part.sourceIndex, part.summaryIndex])
  assert.deepEqual(visible([done]), [['第一步', 0, 0]])
  assert.deepEqual(visible([done, { ...second, text: '**' }]), [['第一步', 0, 0]])
  assert.deepEqual(visible([done, next]), [['第二步', 0, 1]])
  const longText = '这是后续到达的详细摘要。'.repeat(7)
  const longSummary = { ...next, text: longText }
  assert.deepEqual(visible([longSummary]), [[longText, 0, 0]])
  assert.deepEqual(visible([done, { ...second, text: '这是后续' }]), [['第一步', 0, 0]])
  assert.deepEqual(visible([done, { ...longSummary, summary_state: 'streaming' }]), [['第一步', 0, 0]])
  assert.deepEqual(visible([done, longSummary, next]), [['第二步', 0, 2]])
  assert.deepEqual(visible([done, next, longSummary]), [['第二步', 0, 1]])
  assert.deepEqual(visible([longSummary, done]), [['第一步', 0, 1]])
  for (const heading of ['**检查连接**', '## 检查连接'])
    assert.deepEqual(visible([{ ...longSummary, text: `${heading}\n\n${longText}` }]), [['检查连接', 0, 0]])
  assert.deepEqual(visible([done, segments[2]]), [['第一步', 0, 0]])
  assert.deepEqual(visible([done, segments[2], next]), [['第二步', 0, 2]])
  for (const state of ['partial', undefined])
    assert.deepEqual(visible([done, segments[2], { ...second, summary_state: state }]), [['第一步', 0, 0]])
  assert.deepEqual(activitySegments({ ...thinking, phase: 'waiting', segments: [done, next] }).map(part => part.summaryText), ['第二步'])
  for (const phase of ['tool', 'output'])
    assert.deepEqual(activitySegments({ ...thinking, phase }).map(part => part.summaryText), ['第二步'])
  const answer = { type: 'text', text: '开始答复' }
  assert.deepEqual(visible([done, answer, longSummary]), [[undefined, 1, undefined], [longText, 2, 2]])
  assert.deepEqual(activitySegments({ ...thinking, phase: 'output', segments: [done, answer] }).map(part => part.text), ['开始答复'])
  for (const phase of ['stopped', 'completed', 'failed'])
    assert.deepEqual(activitySegments({ ...thinking, phase }), [])
  for (const status of ['completed', 'cancelled', 'interrupted', 'failed'])
    assert.deepEqual(activitySegments({ ...thinking, status, public_thinking: 'expired' }), [])
  const activeOriginal = activitySegments({ ...thinking, public_thinking: '供应商当前公开原文' })
  assert.deepEqual(activeOriginal.map(part => [part.type, part.publicThinking]), [['thinking', '供应商当前公开原文']])
  const toolOriginal = activitySegments({ ...thinking, segments: [done, segments[2]], tools, public_thinking: '供应商当前公开原文' })
  assert.deepEqual(toolOriginal.map(part => [part.type, part.sourceIndex, part.summaryText, part.publicThinking]), [
    ['tool', 0, '第一步', '供应商当前公开原文'],
  ])
  assert.deepEqual(visible([done, segments[2], answer, next, segments[3]]), [
    [undefined, 0, undefined], [undefined, 2, undefined], ['第二步', 3, 3],
  ])
  assert.deepEqual(activitySegments({ ...thinking, segments: [segments[2], first, segments[3]], tools })
    .map(part => part.tools.map(tool => tool.id)), [['1', '2']])
  assert.equal(turnDuration({ ...completed, finished_at: undefined }), '')
  assert.equal(turnDuration({ ...completed, finished_at: 'invalid' }), '')
  assert.equal(turnDuration({ ...completed, created_at: 'invalid' }), '')
  assert.equal(turnDuration({ ...completed, finished_at: '2026-10-25T09:59:59+08:00' }), '')
  const live = [{ ...segments[0] }]
  finishLiveReasoning(live, 2500)
  finishLiveReasoning(live, 5000)
  assert.equal(live[0].duration_ms, 1500)
  const legacy = [{ type: 'reasoning', text: 'old' }]
  finishLiveReasoning(legacy, 5000)
  assert.equal(legacy[0].duration_ms, undefined)
  const usage = { reported: true, model_duration_ms: 2000, output_tokens: 100, reported_requests: 2, model_requests: 2 }
  assert.equal(tokenRate({ usage }), '50.0')
  assert.equal(tokenRate({ usage: { ...usage, model_duration_ms: undefined } }), '—')
  assert.equal(tokenRate({ usage: { ...usage, reported_requests: 1 } }), '—')
  const names = toolResourceNames([{ tools: [
    { name: 'list_assets', result: { items: [{ id: '1', name: '生产主机' }] } },
    { name: 'list_databases', result: { items: [{ id: '1', name: '业务库' }] } },
    { name: 'get_asset_metrics', result: { host_id: '2', name: '测试机' } },
    { name: 'open_execution_session', result: { session: { id: '3', name: '测试机' } } },
    { name: 'get_database_session_context', result: { session: { id: '4', name: '业务库' }, transaction_state: 'failed', isolation_level: null, read_only: null } },
    { name: 'list_assets', result: { error: { code: 'denied' } } },
  ] }])
  assert.equal(toolSummary({ arguments: { host_id: '1', minutes: 120 } }, names), '生产主机 · 近 120 分钟')
  assert.equal(toolSummary({ arguments: { host_id: '2' } }, names), '测试机')
  assert.equal(toolSummary({ name: 'execute_shell', arguments: { session_id: '3', command: 'pwd' } }, names), '测试机 · pwd')
  assert.equal(toolSummary({ name: 'execute_sql', arguments: { session_id: 'unknown', sql: 'SELECT 1' } }, names), 'SELECT 1')
  assert.equal(toolSummary({ name: 'query_sql', arguments: { database_id: '1', sql: 'SELECT 1' } }, names), '业务库 · SELECT 1')
  assert.equal(toolSummary({ name: 'get_database_session_context', arguments: { session_id: '4' } }, names), '业务库')
  assert.equal(toolSummary({ arguments: { database_id: '1', schema: 'public' } }, names), '业务库 · public')
  assert.equal(toolSummary({ arguments: { host_id: '2111318984589451264' } }, names), '资产')
  assert.equal(toolSummary({ arguments: { database_id: '99' } }, names), '数据库')
  const versionedNames = toolResourceNames([{ tools: [
    { name: 'asset_list', result: { items: [{ id: '1', name: '生产主机' }] } },
    { name: 'database_list', result: { items: [{ id: '1', name: '业务库' }] } },
    { name: 'execution_open_session', result: { session: { id: '4', name: '业务库' } } },
    { name: 'asset_execute_shell', result: { execution_id: '5', running: true, status: 'running', session: { id: '3', name: '测试机' } } },
  ] }])
  assert.equal(canonicalToolName('database_get_session_context'), 'get_database_session_context')
  assert.equal(canonicalToolName('unknown_tool'), 'unknown_tool')
  assert.equal(canonicalToolName('execution_get_output'), 'get_execution_output')
  assert.equal(canonicalToolName('execution_cancel'), 'cancel_execution')
  assert.equal(toolSummary({ name: 'database_query_sql', arguments: { database_id: '1', sql: 'SELECT 1' } }, versionedNames), '业务库 · SELECT 1')
  assert.equal(toolSummary({ name: 'database_execute_sql', arguments: { session_id: '4', sql: 'SELECT 2' } }, versionedNames), '业务库 · SELECT 2')
  assert.equal(toolSummary({ name: 'database_get_session_context', arguments: { session_id: '4' } }, versionedNames), '业务库')
  assert.equal(toolSummary({ name: 'asset_execute_shell', arguments: { host_id: '1', command: 'pwd' } }, versionedNames), '生产主机 · pwd')
  assert.equal(toolSummary({ name: 'asset_execute_shell', arguments: { host_id: '1', command: 'apt-get --download-only install mariadb-server', description: '  下载 MariaDB 安装包  ', reason: '为后续安装准备软件包' } }, versionedNames), '生产主机 · 下载 MariaDB 安装包')
  assert.equal(toolSummary({ name: 'database_execute_sql', arguments: { session_id: '4', sql: 'SELECT 2', description: '检查数据库连接' } }, versionedNames), '业务库 · 检查数据库连接')
  assert.equal(toolSummary({ name: 'asset_execute_shell', arguments: { host_id: '1', command: 'pwd', description: '  ' } }, versionedNames), '生产主机 · pwd')
  assert.equal(toolSummary({ name: 'execution_get_output', arguments: { execution_id: '5' } }, versionedNames), '测试机')
  assert.equal(toolState({ name: 'asset_execute_shell', status: 'completed', result: { execution_id: '5', running: true, status: 'running' } }), '已转入后台')
  assert.equal(toolState({ name: 'execution_get_output', status: 'completed', result: { execution_id: '5', running: true, status: 'running' } }), '仍在运行')
  assert.equal(toolState({ status: 'completed', result: { execution_id: '5', running: true, status: 'running', cancel_requested: true } }), '正在停止…')
  for (const [status, label] of [['completed', '已完成'], ['failed', '失败'], ['cancelled', '已取消'], ['unknown', '结果未知']]) {
    assert.equal(toolState({ status: 'completed', result: { execution_id: '5', running: false, status } }), label)
  }
  assert.equal(toolState({ status: 'completed', result: { denied: true } }), '已拒绝')
  assert.equal(toolState({ status: 'completed', result: { code: 'outcome_unknown' } }), '结果未知')
  assert.equal(toolState({ status: 'completed', result: { result: { exit_code: 0 } } }), '已完成')
  console.log('AI activity grouping, legacy timing, transitions and token rate passed')
} finally {
  await server.close()
}

await import('./ai-execution-progress.mjs')
await import('./ai-native-tools.mjs')
