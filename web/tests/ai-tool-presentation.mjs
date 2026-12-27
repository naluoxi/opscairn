import assert from 'node:assert/strict'
import { assertNoElements } from './html-assertions.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'

const server = await createSSRTestServer()
try {
  const { toolPresentation } = await server.ssrLoadModule('/src/ai/toolPresentation.ts')
  const { turnApprovals } = await server.ssrLoadModule('/src/ai/approval.ts')
  const { default: Activity } = await server.ssrLoadModule('/src/components/AIActivity.vue')
  const key = toolPresentation({ name: 'credential_generate_ssh_key', arguments: { name: 'qa', username: 'ops' },
    result: { public_key: 'ssh-ed25519 test', fingerprint: 'SHA256:test', credential_id: '42', private_key: 'sentinel' } }, {})
  assert.equal(key.code.text, 'ssh-ed25519 test')
  assert.ok(key.fields.some(field => field.value === '42'))
  assert.doesNotMatch(JSON.stringify(key), /sentinel/)
  const credentials = toolPresentation({ name: 'credential_list', arguments: {},
    result: { credentials: [{ credential_id: '42', name: 'node', username: 'ops', kind: 'ssh_private_key', private_key: 'sentinel' }] } }, {})
  assert.deepEqual(credentials.tables[0].rows, [['42', 'node', 'ops', 'SSH 私钥']])
  const drivers = toolPresentation({ name: 'database_list_drivers', arguments: {},
    result: { drivers: [{ id: 'builtin', engine: 'postgres', status: 'installed', executable: true }] } }, {})
  assert.deepEqual(drivers.tables[0].rows, [['postgres', 'builtin', '内置驱动']])
  const copyTool = { name: 'personal_copy_file', arguments: {} }
  const emptyCopy = toolPresentation({ ...copyTool, result: { bytes: 0 } }, {})
  assert.ok(emptyCopy.fields.some(field => field.label === '已复制' && field.value === '0 字节'))
  const sameName = toolPresentation({ ...copyTool, status: 'failed', result: {
    code: 'destination_exists', result: { message: '同名文件或目录已存在', bytes: 0 },
  } }, {})
  assert.ok(sameName.messages.includes('同名文件或目录已存在'))
  assert.ok(!sameName.fields.some(field => field.label === '已复制'))
  const docker = toolPresentation({ name: 'asset_docker_read', arguments: {}, result: {
    code: 'ok', stale: false, sampled_at: '2026-11-14T10:00:00Z', known_count: 25,
    containers: [{ name: 'query-fixture', state: 'running', health: 'unknown' }], truncated: true,
  } }, {})
  assert.deepEqual(docker.tables[0].rows, [['query-fixture', '运行中']])
  assert.equal(docker.tables[0].columns.length, 2)
  const mixed = toolPresentation({ name: 'asset_docker_read', arguments: {}, result: {
    containers: [{ name: 'a', state: 'running', health: 'unknown' }, { name: 'b', health: 'healthy' }],
  } }, {})
  assert.deepEqual(mixed.tables[0].rows, [['a', '运行中', '—'], ['b', '—', '正常']])
  const copyPending = toolPresentation({ ...copyTool, result: { code: 'outcome_unknown', error: 'internal diagnostic', bytes: 0 } }, {})
  assert.equal(copyPending.state, '未知')
  assert.deepEqual(copyPending.messages, ['请先检查目标文件。'])
  assert.deepEqual(copyPending.fields, [])
  assert.ok(docker.messages.includes('还有更多结果。'))
  const missing = toolPresentation({ name: 'get_database_session_context', arguments: {}, result: { transaction_state: 'unknown' } }, {})
  assert.deepEqual(missing.fields, [])
  const offlineDocker = toolPresentation({ name: 'asset_docker_read', arguments: {}, result: { code: 'agent_offline', stale: true, known_count: null, containers: [] } }, {})
  assert.ok(offlineDocker.messages.includes('Agent 离线'))
  assert.equal(offlineDocker.fields.some(field => field.label === '已查询容器数'), false)
  const smart = toolPresentation({ name: 'asset_smart_read', arguments: {}, result: { source: 'cached_only', agent_online: false, items: [{ sampled_at: '2026-11-14T09:00:00Z', stale: true }] } }, {})
  assert.deepEqual(smart.tables[0].rows, [['2026-11-14T09:00:00Z', '已过期']])
  const shell = {
    id: 'shell-tool', name: 'asset_execute_shell', status: 'running',
    arguments: { session_id: 'opaque-session', command: 'printf progress', reason: '检查实际执行输出', description: '执行进度检查' },
  }
  const names = { 'session:opaque-session': '验收主机' }
  const progress = {
    execution_id: 'opaque-execution', tool_id: shell.id, session_id: 'opaque-session',
    status: 'running', description: '执行进度检查', reason: shell.arguments.reason,
    result: { running: true, status: 'running', result: { stdout: 'progress', exit_code: 0, outcome_known: false } },
  }
  assert.equal(toolPresentation(shell, names, progress).code.text, shell.arguments.command)
  assert.ok(!toolPresentation(shell, names, progress).fields.some(field => field.label === '目标'), 'The detail must not repeat the target already shown in its heading')
  assert.ok(!toolPresentation(shell, names, progress).fields.some(field => field.label === '退出码'), 'A running default exit code is not a confirmed result')
  const failed = {
    ...shell, status: 'failed',
    result: { status: 'failed', result: { stdout: '输出<script>alert(1)</script>', stderr: '失败原因', exit_code: 2, outcome_known: true } },
  }
  assert.ok(toolPresentation(failed, names).fields.some(field => field.label === '退出码' && field.value === '2'))
  const unknown = { ...shell, result: { code: 'outcome_unknown', result: { exit_code: 0, outcome_known: false } } }
  const uncertain = toolPresentation(unknown, names)
  assert.equal(uncertain.fields.some(field => field.label === '退出码'), false)
  assert.deepEqual(uncertain.messages, [])
  assert.equal(uncertain.state, '未知')
  const noAck = toolPresentation({ ...shell, status: 'completed', result: { result: { outcome_known: false } } }, names)
  assert.equal(noAck.state, '未知')
  assert.deepEqual(noAck.messages, [])
  for (const status of ['failed', 'cancelled', 'running']) {
    const state = toolPresentation({ ...shell, result: { status, result: { outcome_known: false } } }, names)
    assert.equal(state.state, undefined, 'An explicit terminal failure, cancellation or running state takes precedence')
  }
  const denied = { ...shell, id: 'denied-tool', status: 'failed', result: { denied: true, code: 'protected_path' } }
  const refused = { ...shell, id: 'refused-tool', status: 'failed', result: { error: { code: 'execution_refused', reason_code: 'shell_target_unverified', message: '执行目标尚未核实' } } }
  const humanDenied = { ...refused, id: 'human-denied-tool', result: { error: { code: 'execution_refused', reason_code: 'user_denied', message: '已拒绝' } } }
  assert.equal(toolPresentation(denied, names).state, '执行受阻')
  assert.equal(toolPresentation(refused, names).state, '执行受阻')
  assert.equal(toolPresentation(humanDenied, names).state, '已拒绝')
  const privateRefusal = {
    ...refused,
    arguments: { ...shell.arguments, private_output: true },
    result: { error: { code: 'execution_refused', reason_code: 'private_credential_check_failed', message: '公开参数未通过凭据检查' } },
  }
  assert.equal(toolPresentation(privateRefusal, names).state, '凭据检查未通过')
  const oldPrivateRefusal = { ...privateRefusal, result: { error: {
    code: 'execution_refused', reason_code: 'secret_channel_required', message: '此操作包含凭据，需要受控秘密通道',
  } } }
  assert.deepEqual(toolPresentation(oldPrivateRefusal, names).messages, ['请移除公开参数中的凭据。命令未执行。'])
  assert.equal(toolPresentation(oldPrivateRefusal, names).state, '凭据检查未通过')
  assert.deepEqual(toolPresentation({
    name: 'asset_read_file', arguments: {}, status: 'failed', result: { code: 'file_size_limit' },
  }, names).messages, ['文件超过单次读取大小上限。'])
  assert.equal(toolPresentation(failed, names).state, undefined, 'A real nonzero exit retains the execution failure state')
  assert.equal(toolPresentation(denied, names, { ...progress, status: 'failed', result: denied.result }).state, '执行受阻', 'A failed progress wrapper must not hide a policy refusal')
  assert.equal(toolPresentation(denied, names, { ...progress, status: 'unknown', result: denied.result }).state, '未知', 'An unknown outcome must not be presented as an unused denial')

  const businessJSON = '{"enabled":true,"nested":{"value":null}}'
  const sql = {
    id: 'sql-tool', name: 'database_query_sql', status: 'completed',
    arguments: { database_id: 'opaque-database', sql: 'SELECT nullable, empty, payload FROM sample', reason: '核对查询结果', description: '检查表数据' },
    result: {
      read_only: true, isolated: true,
      result: { columns: ['nullable', 'empty', 'payload'], rows: [[null, '', businessJSON]], command_tag: 'SELECT 1', affected: '1', truncated: true },
    },
  }
  const original = JSON.stringify(sql)
  const presented = toolPresentation(sql, { 'database:opaque-database': '验收数据库' })
  assert.deepEqual(presented.tables[0].rows, [[null, '', businessJSON]])
  assert.ok(presented.messages.includes('结果已截断。'))
  assert.ok(presented.fields.some(field => field.label === '访问方式' && field.value === '只读'))
  assert.equal(JSON.stringify(sql), original, 'Presentation must not mutate source data')
  const emptySQL = { ...sql, id: 'empty-sql-tool', result: { result: { columns: ['id'], rows: [], command_tag: 'SELECT 0' } } }
  assert.deepEqual(toolPresentation(emptySQL, {}).tables[0], { title: undefined, columns: ['id'], rows: [] })
  const sqlError = {
    ...sql, id: 'failed-sql-tool', status: 'failed',
    result: { result: { columns: [], rows: [], error_message: 'relation does not exist', error_hint: '检查表名', error_code: '42P01' } },
  }
  assert.deepEqual(toolPresentation(sqlError, {}).messages, ['relation does not exist', '检查表名'])
  const update = { ...sql, name: 'database_execute_sql', result: { result: { command_tag: 'UPDATE 9007199254740993', affected: '9007199254740993' } } }
  assert.ok(toolPresentation(update, {}).fields.some(field => field.label === '影响行数' && field.value === '9007199254740993'))
  const many = { ...sql, result: { result: { result_sets: [{ columns: ['first'], rows: [['1']] }, { columns: ['second'], rows: [['2']] }] } } }
  assert.deepEqual(toolPresentation(many, {}).tables.map(table => table.title), ['结果 1', '结果 2'])

  const assets = { id: 'assets', name: 'asset_list', status: 'completed', arguments: {}, result: { items: [{ id: 'not-for-display', name: '主机甲', agent_online: false }], next_offset: 25 } }
  assert.deepEqual(toolPresentation(assets, {}).tables[0].rows, [['主机甲', '离线']])
  assert.deepEqual(toolPresentation(assets, {}).messages, ['还有更多结果。'])
  assert.equal(toolPresentation({ ...assets, status: 'running', result: undefined }, {}).tables.length, 0, 'A pending list is not an empty list')
  const metrics = { ...assets, name: 'asset_get_metrics', result: { metrics: { cpu_percent: 0, memory_percent: 20, disk_percent: null, process_count: 7, load: { load1: 0.2 } } } }
  const fields = toolPresentation(metrics, {}).fields
  assert.ok(fields.some(field => field.label === 'CPU（%）' && field.value === '0'))
  assert.ok(!fields.some(field => field.label === '磁盘（%）'), 'Missing metrics must not become zero')
  const connectionFields = values => toolPresentation({ ...metrics, result: { metrics: values } }, {}).fields
  assert.deepEqual(connectionFields({ connection_count: 12 }), [{ label: '连接数', value: '12' }])
  assert.deepEqual(connectionFields({ tcp_connection_count: 0, udp_connection_count: 3 }), [
    { label: 'TCP 连接数', value: '0' },
    { label: 'UDP 连接数', value: '3' },
  ])
  assert.deepEqual(connectionFields({ udp_connection_count: 0 }), [{ label: 'UDP 连接数', value: '0' }])
  const rawRates = Object.freeze({ network_send_bps: 1, network_receive_bps: 1024 ** 2 })
  const rateFields = toolPresentation({ ...metrics, result: { metrics: rawRates } }, {}).fields
  assert.deepEqual(rateFields.map(field => field.value), ['<0.01 MiB/s', '1.00 MiB/s'])
  assert.ok(rateFields.every(field => !field.label.includes('B/s')))
  const partialRates = toolPresentation({ ...metrics, result: { metrics: { network_receive_bps: 0 } } }, {}).fields
  assert.deepEqual(partialRates.map(field => field.value), ['0.00 B/s'])
  const history = { ...assets, name: 'asset_get_metric_history', result: { values: { cpu: { mean: 10, minimum: 0, maximum: 20, samples: 3 } } } }
  assert.deepEqual(toolPresentation(history, {}).tables[0].rows, [['CPU（%）', '10', '0', '20', '3']])
  const values = {
    connections: { mean: 8, minimum: 8, maximum: 8, samples: 1 },
    tcp_connections: { mean: 3, minimum: 0, maximum: 6, samples: 2 },
    udp_connections: { mean: 0, minimum: 0, maximum: 0, samples: 1 },
  }
  assert.deepEqual(toolPresentation({ ...history, result: { values } }, {}).tables[0].rows, [
    ['连接数', '8', '8', '8', '1'],
    ['TCP 连接数', '3', '0', '6', '2'],
    ['UDP 连接数', '0', '0', '0', '1'],
  ])
  const context = { ...assets, name: 'database_get_session_context', result: { transaction_state: 'failed', isolation_level: 'read committed', read_only: false } }
  assert.deepEqual(toolPresentation(context, {}).fields, [
    { label: '事务状态', value: '事务失败，需回滚' },
    { label: '隔离级别', value: '读已提交' },
    { label: '访问方式', value: '读写' },
  ])
  const unfamiliar = { ...assets, name: 'new_future_tool', result: { opaque_internal: { secret_shape: 'must-not-render' }, error: '请求失败' } }
  assert.deepEqual(toolPresentation(unfamiliar, {}).tables, [])
  assert.deepEqual(toolPresentation(unfamiliar, {}).messages, ['请求失败'])

  const approval = {
    id: 'automatic-operation', tool_id: failed.id, action: 'execute_shell', target: '验收主机',
    request: { command: shell.arguments.command, reason: shell.arguments.reason },
    mode: 'review', decision: 'allowed', status: 'failed', mandatory: false,
    review: { purpose: 'automatic', status: 'approved', decision: 'approve', risk: 'low', explanation: '命令范围与检查任务一致。', model_id: 'opaque-model', model_version: '9', reviewed_at: '2026-10-25T10:00:00Z' },
  }
  const grouped = turnApprovals({ status: 'running', tools: [failed] }, [approval])
  assert.equal(grouped.active.length, 0)
  assert.equal(grouped.tools.length, 1)
  const render = (tools, opened = true) => renderToString(createSSRApp({
    ...Activity,
    setup(props, context) {
      const state = Activity.setup(props, context)
      state.opened.value = opened
      return state
    },
  }, {
    segment: { type: 'tool', tools }, active: false, resourceNames: names,
    executionProgress: {}, toolApprovals: grouped.tools,
  }))
  const unknownWithoutID = { ...shell, id: 'unknown-tool', status: 'completed', result: { status: 'unknown' } }
  assert.match(await render([unknownWithoutID], false), /未知/, 'Collapsed tools still show unconfirmed outcomes')
  assert.doesNotMatch(await render([{ ...shell, status: 'failed' }]), /没有返回内容/)
  const resultPage = { id: 'Wtest.1', title: 'PostgreSQL EXPLAIN', url: 'https://example.com/explain', excerpt: 'raw excerpt' }
  const fetchedPage = { id: 'Wtest.2', title: 'Guide', url: 'https://example.com/guide', excerpt: 'raw excerpt' }
  const search = {
    id: 'web-search', name: 'web_search', status: 'completed', arguments: { query: 'PostgreSQL EXPLAIN' },
    result: { results: [resultPage], credits: 1 },
  }
  const fetch = {
    id: 'web-fetch', name: 'web_fetch', status: 'completed', arguments: { url: 'https://example.com/guide' },
    result: { source: fetchedPage, content: 'raw page contents', credits: 0 },
  }
  assert.deepEqual(toolPresentation(search, names).fields, [
    { label: '搜索词', value: 'PostgreSQL EXPLAIN' },
  ])
  assert.deepEqual(toolPresentation(search, names).webPages, { sources: [resultPage] })
  assert.deepEqual(toolPresentation(fetch, names).fields, [])
  assert.deepEqual(toolPresentation(fetch, names).webPages, { title: 'Guide', sources: [fetchedPage] })
  for (const [tool, title] of [[search, '已搜索网页'], [fetch, '已读取网页']]) {
    const activityHTML = await render([tool])
    assert.equal(activityHTML.split(title).length - 1, 1, 'A single web activity must not repeat the heading')
    assert.match(activityHTML, /tool-payload-direct/)
    assert.match(activityHTML, /data-web-citation="Wtest\.[12]"/)
    assert.doesNotMatch(activityHTML, /<summary|raw excerpt|raw page contents|用量|结果数|credits|<dt[^>]*>网页<\/dt>/)
  }
  const emptySearch = { ...search, result: { results: [], credits: 1 } }
  const oldFetch = { ...fetch, result: { source: { title: 'Guide' }, credits: 0 } }
  const failedFetch = { ...fetch, id: 'failed-fetch', status: 'failed', result: { error: { message: '网页读取失败' }, source: fetchedPage } }
  const emptyHTML = await render([emptySearch, oldFetch, failedFetch])
  assert.match(emptyHTML, /页面标题.*Guide.*网页读取失败/s)
  assert.doesNotMatch(emptyHTML, /data-web-citation|用量|结果数|credits/)
  assert.match(await render([assets]), /<summary[^>]*class="tool-heading"/)
  assert.match(await render([search, fetch]), /<summary[^>]*class="tool-heading"/, 'Grouped tools keep their individual rows')
  const html = await render([failed, sql, emptySQL, sqlError, unfamiliar, unknownWithoutID, denied, refused, humanDenied])
  assert.match(html, /未识别的工具/)
  assert.doesNotMatch(html, /new_future_tool/)
  const background = await render([{ ...assets, name: 'execution_list' }])
  assert.match(background, /查看后台任务/)
  assert.doesNotMatch(background, /execution_list/)
  assert.match(html, /tool-review/)
  assert.doesNotMatch(html, /execution-card|opaque-model|opaque-session|opaque-database|secret_shape/)
  assert.ok(html.indexOf('tool-detail') < html.indexOf('tool-review'), 'Automatic opinion belongs inside its tool details')
  assert.match(html, /命令范围与检查任务一致/)
  assert.match(html, /失败原因/)
  assert.match(html, /输出&lt;script&gt;alert\(1\)&lt;\/script&gt;/)
  assertNoElements(html, 'script')
  assert.doesNotMatch(html, /&quot;exit_code&quot;|&quot;session_id&quot;|调用参数|返回内容/)
  assert.match(html, /NULL/)
  assert.match(html, /空字符串/)
  assert.match(html, /0 行/)
  assert.match(html, /relation does not exist/)
  assert.equal(html.split('未知').length - 1, 1, 'Expanded groups show the outcome once on the affected tool')
  assert.match(html, /结果已截断/)
  assert.match(html, /已拒绝/)
  assert.doesNotMatch(html, /<dt[^>]*>目标<\/dt>/)
  assert.match(html, /tool-summary[^>]*>验收主机/, 'The target remains in the tool heading')
  assert.ok(html.includes('{&quot;enabled&quot;:true,&quot;nested&quot;:{&quot;value&quot;:null}}'), 'SQL business JSON remains visible as cell data')
  assert.equal(html.split('输出&lt;script&gt;').length - 1, 1, 'Shell output is not repeated as a result envelope')
  assert.equal(html.split('命令范围与检查任务一致。').length - 1, 1, 'The exact matching tool receives one opinion')
  const alert = toolPresentation({ name: 'alert_get_context', arguments: { event_id: '911' }, result: {
    event: { host_name: '验收资产', occurred_at: '2026-11-15T02:05:51.108468Z' },
    window: { start: '2026-11-15T02:00:45.108468Z', end: '2026-11-15T02:05:51.108469Z' },
    history_status: 'no_samples', history: { values: {} },
  } }, {})
  assert.ok(alert.fields.some(field => field.label === '窗口终点（UTC，不含）' && field.value.endsWith('.108469Z')))
  assert.ok(alert.messages.includes('该时间窗没有可用样本'))
  assert.equal(alert.tables[0].rows.length, 0, 'Missing samples must not be displayed as zero')
  console.log('AI tool presentation passed: readable parameters/results, preserved SQL values, tool-bound opinions and accurate errors.')
} finally {
  await server.close()
}
