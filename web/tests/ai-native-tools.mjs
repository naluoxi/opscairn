import assert from 'node:assert/strict'
import { assertNoElements } from './html-assertions.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'

const server = await createSSRTestServer()
try {
  const { canonicalToolName, toolSummary } = await server.ssrLoadModule('/src/ai/activity.ts')
  const { toolPresentation } = await server.ssrLoadModule('/src/ai/toolPresentation.ts')
  const { credentialArtifact, credentialDownloadURL, turnCredentialArtifacts } = await server.ssrLoadModule('/src/ai/credentialArtifact.ts')
  const { turnFileChanges, fileChangeAssetLabel } = await server.ssrLoadModule('/src/ai/fileChanges.ts')
  const { default: Approval } = await server.ssrLoadModule('/src/components/AIExecutionApproval.vue')
  const { default: Activity } = await server.ssrLoadModule('/src/components/AIActivity.vue')
  const { default: TurnContent } = await server.ssrLoadModule('/src/components/AITurnContent.vue')
  for (const action of ['read_file', 'edit_file']) {
    assert.equal(canonicalToolName(`asset_${action}`), action)
  }
  const names = { 'session:original-session': '验收主机' }
  const read = {
    id: 'read-file', name: 'asset_read_file', status: 'completed',
    arguments: { session_id: 'original-session', path: '/etc/mysql/test.cnf' },
    result: { snapshot_id: 'internal-baseline', path: '/etc/mysql/test.cnf', exists: true, content: '[mysqld]\nbind-address=127.0.0.1\n' },
  }
  assert.equal(toolSummary(read, names), '验收主机 · /etc/mysql/test.cnf')
  assert.equal(toolPresentation(read, names).code.text, read.result.content)
  assert.deepEqual(toolPresentation({ ...read, result: { ...read.result, exists: false, content: '' } }, names).fields, [
    { label: '文件', value: '/etc/mysql/test.cnf' }, { label: '文件状态', value: '不存在' },
  ])
  assert.deepEqual(toolPresentation({ ...read, result: { ...read.result, content: '' } }, names).messages, ['文件为空。'])
  const edit = {
    id: 'edit-file', name: 'asset_edit_file', status: 'completed',
    arguments: { ...read.arguments, snapshot_id: 'internal-baseline', content: '[mysqld]\nbind-address=192.0.2.1\n' },
    result: { path: '/etc/mysql/test.cnf', bytes: 36, changed: true },
  }
  assert.equal(toolPresentation(edit, names).code, undefined, 'The proposed file must not be repeated beside its complete approval diff')
  assert.ok(toolPresentation(edit, names).fields.some(field => field.label === '修改结果' && field.value === '已更新'))
  const replaceAll = toolPresentation({
    ...edit,
    arguments: { ...edit.arguments, old_string: 'old', new_string: 'new', replace_all: true },
    result: { ...edit.result, replacements: 3 },
  }, names)
  assert.ok(replaceAll.fields.some(field => field.label === '替换次数' && field.value === '3 处'))
  assert.equal(replaceAll.code, undefined)
  const privateShell = {
    id: 'private-shell', name: 'asset_execute_shell', status: 'completed',
    arguments: { session_id: 'original-session', command: 'printf \"%s\\n\" \"$OPSCAIRN_GENERATED_SECRET\" >&3', private_output: true, description: '生成并交付凭据' },
    result: {
      execution_id: 'internal-execution', status: 'completed',
      result: { exit_code: 0, outcome_known: true },
      credential_artifact: { id: 'artifact-1', label: '凭据' },
    },
  }
  assert.deepEqual(credentialArtifact(privateShell), { id: 'artifact-1', label: '凭据' })
  assert.equal(credentialArtifact({ ...privateShell, name: 'asset_read_file' }), undefined)
  assert.equal(credentialArtifact({ ...privateShell, result: { ...privateShell.result, credential_artifact: { label: '无效凭据' } } }), undefined)
  assert.deepEqual(credentialArtifact({ ...privateShell, result: { ...privateShell.result, credential_artifact: { id: 'artifact-1' } } }), { id: 'artifact-1', label: '凭据' })
  const output = { ...privateShell, id: 'private-output', name: 'execution_get_output', arguments: { execution_id: 'internal-execution' } }
  assert.deepEqual(credentialArtifact(output), { id: 'artifact-1', label: '凭据' })
  assert.equal(credentialDownloadURL('conversation/other', '../artifact?query'), '/api/ai/conversations/conversation%2Fother/execution/credentials/..%2Fartifact%3Fquery/download')
  assert.deepEqual(turnCredentialArtifacts({ tools: [privateShell, output] }), [{ id: 'artifact-1', label: '凭据' }])
  const waiting = { ...privateShell, status: 'completed', result: { execution_id: 'internal-execution', status: 'running', running: true } }
  const progress = { execution_id: 'internal-execution', tool_id: privateShell.id, status: 'completed', result: privateShell.result }
  assert.deepEqual(credentialArtifact(waiting, progress), { id: 'artifact-1', label: '凭据' })
  assert.deepEqual(turnCredentialArtifacts({ tools: [waiting] }, { 'internal-execution': progress }), [{ id: 'artifact-1', label: '凭据' }])
  const uncertain = toolPresentation({ ...privateShell, result: { status: 'unknown', result: { outcome_known: false } } }, names)
  assert.equal(uncertain.state, '未知')
  assert.deepEqual(uncertain.messages, [])

  const fileDiff = { path: read.arguments.path, before: `${read.result.content}<script>before</script>\n${'before-line\n'.repeat(100)}before-end`, after: `${edit.arguments.content}${'after-line\n'.repeat(100)}after-end`, replace_all: true, replacements: 3 }
  const operation = {
    id: 'edit-operation', tool_id: edit.id, action: 'edit_file', target: '验收主机', request: edit.arguments,
    file_diff: fileDiff, mode: 'review', mandatory: false, decision: 'pending', status: 'prepared',
  }
  const approval = await renderToString(createSSRApp(Approval, { operation, busy: false }))
  for (const value of ['修改前', '修改后', '双栏', '全部替换 · 3 处', '允许一次']) assert.ok(approval.includes(value))
  assert.doesNotMatch(approval, /上一处|下一处/, 'Navigation appears after Monaco identifies multiple changes')
  assert.match(approval, /class="diff-editor"/)
  assert.match(approval, /aria-pressed="false"/)
  assertNoElements(approval, 'script')
  assert.doesNotMatch(approval, /internal-baseline|internal-instance|snapshot_id|&quot;path&quot;|before-end|after-end/)
  const toolGroup = { type: 'tool', tools: [read, edit, privateShell] }
  const renderActivity = (opened, toolApprovals, segment = toolGroup, active = false, pendingToolIds = [], phase) => renderToString(createSSRApp({
    ...Activity,
    setup(props, context) {
      const state = Activity.setup(props, context)
      state.opened.value = opened
      state.thinkingOpened.value = opened
      return state
    },
  }, {
    segment, active, pendingToolIds, phase,
    resourceNames: names, executionProgress: {}, toolApprovals, conversationId: 'conversation-1',
  }))
  const { turnWorkspaceFiles } = await server.ssrLoadModule('/src/ai/workspaceTools.ts')
  const workspaceShell = {
    id: 'workspace', name: 'workspace_execute_shell', arguments: { command: 'pwd' }, status: 'completed',
    result: { execution_id: '1', session: { transport: 'workspace', state: 'closed' }, status: 'completed', result: { stdout: '/workspace', stderr: 'warning', exit_code: 0, outcome_known: true } },
  }
  const shell = await renderActivity(true, [], { type: 'tool', tools: [workspaceShell] })
  assert.match(shell, /Workspace.*pwd.*退出码.*0.*class="execution-output".*\/workspace.*stderr.*warning/s)
  assert.doesNotMatch(shell, /验收主机|会话状态|已关闭/)
  assert.equal(toolPresentation({ ...workspaceShell, result: { code: 'workspace_resource_limit' } }, {}).messages[0], '节点 CPU 或内存不足。')
  assert.equal(toolPresentation({ ...workspaceShell, result: { code: 'workspace_outcome_unknown' } }, {}).state, '未知')
  const search = toolPresentation({ name: 'workspace_search', arguments: { query: 'test' },
    result: { matches: [{ path: 'a.txt', line: 2, text: 'test' }] } }, {})
  assert.deepEqual(search.tables[0].rows, [['a.txt', '2', 'test']])
  const exported = {
    id: 'file', name: 'workspace_export', arguments: { path: 'a.csv' }, status: 'completed',
    result: { attachment: { name: 'a.csv', id: '19', url: 'https://example.invalid' } },
  }
  assert.equal(toolPresentation({ ...exported, result: { error: { reason_code: 'no_space' } } }, {}).messages[0], '个人空间或存储卷容量不足。')
  const invalid = [
    { ...exported, name: 'workspace_read_file' }, { ...exported, status: 'failed' },
    { ...exported, result: { attachment: { name: 'a.csv', id: '../other' } } },
    { ...exported, result: { attachment: { name: '../other.csv', id: '19' } } },
    { ...exported, arguments: { path: 'a.csv', space_path: '/a.csv' } },
    { ...exported, result: {}, arguments: exported.result },
  ]
  assert.deepEqual(turnWorkspaceFiles({ tools: invalid }), [])
  for (const [name, expected] of [
    ['报告📋.csv', '报告📋.csv'], ['👩‍💻.csv', 'workspace-19.csv'], ['a\u202ebad.txt', 'workspace-19.txt'],
    ['\u200d', 'workspace-19'], ['a.\u2028csv', 'workspace-19'],
  ]) {
    const history = { ...exported, result: { attachment: { name, id: '19' } } }
    assert.deepEqual(turnWorkspaceFiles({ tools: [history] }), [{ id: '19', name: expected }])
  }
  const delivery = { ...exported, name: 'asset_export_file', result: { ...exported.result, bytes: 2048 } }
  assert.deepEqual(turnWorkspaceFiles({ tools: [delivery] }), [{ id: '19', name: 'a.csv', size: 2048 }])
  assert.deepEqual(turnWorkspaceFiles({ tools: [{ ...delivery, result: { attachment: { id: '19', deleted: true } } }] }),
    [{ id: '19', name: '', deleted: true }])
  const link = await renderToString(createSSRApp(TurnContent, {
    turn: { tools: [exported], status: 'completed' }, conversationId: '23', executionProgress: {}, resourceNames: {},
  }))
  assert.match(link, /href="\/api\/ai\/conversations\/23\/workspace-files\/19" download="a.csv"/)
  assert.doesNotMatch(link, /example.invalid/)
  const activity = await renderActivity(true, [{ ...operation, decision: 'allowed', status: 'completed' }])
  for (const value of ['已读取文件', '已修改文件', '已运行命令', '生成并交付凭据', 'diff-editor']) assert.ok(activity.includes(value))
  assert.match(activity, /href="\/api\/ai\/conversations\/conversation-1\/execution\/credentials\/artifact-1\/download" download/)
  assert.doesNotMatch(activity, /internal-baseline|internal-instance|internal-execution|&quot;created&quot;|&quot;content&quot;|<details[^>]*\sopen(?:\s|>)/)
  assert.doesNotMatch(activity, /正在自动审查/)
  const reviewing = { ...operation, tool_id: privateShell.id, action: 'execute_shell', review_status: 'reviewing' }
  for (const opened of [false, true]) {
    const pending = await renderActivity(opened, [reviewing])
    assert.match(pending, /aria-label="执行命令 · 验收主机 · 生成并交付凭据，正在自动审查"/)
    assert.equal((pending.match(/aria-label="正在自动审查"/g) || []).length, opened ? 1 : 0)
    assert.doesNotMatch(pending, /class="execution-card|class="tool-review|允许一次/)
  }
  const publicSummary = { type: 'reasoning', summaryText: '核对磁盘用量\n先检查挂载点，再核对数据目录。' }
  const legacy = { type: 'reasoning', text: '未标注来源的旧推理' }
  const group = { ...publicSummary, tools: [] }
  const collapsed = await renderActivity(false, [], group, true, [], 'reasoning')
  assert.match(collapsed, /aria-expanded="false"/)
  assert.match(collapsed, /class="[^"]*ai-activity-shimmer[^"]*"[^>]*>核对磁盘用量</)
  assert.doesNotMatch(collapsed, /未标注来源|先检查挂载点|class="tool-detail"/)
  const expanded = await renderActivity(true, [], group, true, [], 'reasoning')
  assert.match(expanded, /先检查挂载点，再核对数据目录。/)
  assert.equal(expanded.split('核对磁盘用量').length - 1, 1)
  assert.doesNotMatch(expanded, /未标注来源/)
  const onlyTitle = { type: 'reasoning', summaryText: 'Analyzing task scheduling constraints', tools: [] }
  const standalone = await renderActivity(true, [], onlyTitle, true, [], 'reasoning')
  assert.equal(standalone.split('Analyzing task scheduling constraints').length - 1, 1)
  assert.doesNotMatch(standalone, /\*\*|<button|aria-expanded/)
  const fullTitle = '检查任务编排'.repeat(15)
  const longTitle = await renderActivity(true, [], { ...onlyTitle, summaryText: fullTitle }, true, [], 'reasoning')
  assert.match(longTitle, /aria-expanded="true"/)
  assert.ok(longTitle.includes(fullTitle))
  assert.doesNotMatch(longTitle, /# /)
  assert.doesNotMatch(await renderActivity(true, [], { ...legacy, tools: [] }, true, [], 'reasoning'), /未标注来源/)
  const raw = { type: 'thinking', publicThinking: '源文本 <script>safe</script>', tools: [] }
  const collapsedRaw = await renderActivity(false, [], raw, true, [], 'reasoning')
  assert.match(collapsedRaw, /aria-expanded="false"/)
  assert.match(collapsedRaw, /正在思考/)
  assert.match(collapsedRaw, /thinking-chevron/)
  assert.doesNotMatch(collapsedRaw, /源文本/)
  const openedRaw = await renderActivity(true, [], raw, true, [], 'reasoning')
  assert.match(openedRaw, /正在思考/)
  assert.match(openedRaw, /源文本 &lt;script&gt;safe&lt;\/script&gt;/)
  assert.doesNotMatch(await renderActivity(true, [], raw, false, [], 'completed'), /源文本|<section/)
  assert.doesNotMatch(await renderActivity(true, [], { ...legacy, tools: [read] }), /未标注来源/)
  assert.match(await renderActivity(false, [], { type: 'tool', tools: [read, { ...read, id: 'read-again' }] }), /读取文件 2 次/)
  const runningShell = { ...privateShell, status: 'running', result: undefined }
  const mixed = { type: 'tool', tools: [read, runningShell] }
  const live = await renderActivity(false, [], mixed, true)
  assert.match(live, /ai-activity-shimmer[^>]*>执行命令 · 验收主机 · 生成并交付凭据</)
  assert.doesNotMatch(live, /读取文件/)
  const paused = await renderActivity(true, [], mixed, true, [runningShell.id])
  assert.match(paused, /等待批准 · 执行命令 · 验收主机 · 生成并交付凭据/)
  assert.match(paused, /tool-status[^>]*>等待批准</)
  assert.doesNotMatch(paused, /处理中|ai-activity-shimmer|已运行命令/)
  const choosing = { ...onlyTitle, summaryText: 'Deciding on session use', tools: [read, {
    ...runningShell, arguments: { command: 'sleep 8 && uname -s' },
    result: { execution_id: 'running-test', status: 'running', running: true },
  }] }
  const foreground = await renderActivity(true, [], choosing, true, [], 'tool')
  assert.match(foreground, /activity-title[^>]*>正在运行命令 · sleep 8 &amp;&amp; uname -s</)
  assert.doesNotMatch(foreground, /Deciding on session use/)
  const returned = await renderActivity(false, [], { ...choosing, tools: [read, privateShell] }, true, [], 'tool')
  assert.match(returned, /activity-title[^>]*>Deciding on session use</)
  assert.doesNotMatch(returned, /已运行命令/)
  const finished = await renderActivity(false, [], { ...choosing, tools: [read, privateShell] }, false, [], 'completed')
  assert.match(finished, /已读取文件、已运行命令/)
  assert.doesNotMatch(finished, /ai-activity-shimmer|Deciding on session use/)
  const { applyAccountLocale } = await server.ssrLoadModule('/src/i18n/index.ts')
  applyAccountLocale('en-US')
  const english = await renderActivity(true, [], { type: 'tool', tools: [workspaceShell] })
  assert.match(english, /Ran command in workspace/)
  assert.doesNotMatch(english, /workspace completed|Session status/)
  const successes = [read, { ...read, id: 'second-read' }, privateShell]
  const failedRead = { ...read, id: 'failed-read', status: 'failed', result: undefined }
  assert.match(await renderActivity(false, [], { type: 'tool', tools: successes }), />Read file completed 2 times, Ran command</)
  assert.match(await renderActivity(false, [], { type: 'tool', tools: [failedRead, privateShell] }), />Read file \(Failed\), Ran command</)
  applyAccountLocale('zh-CN')
  const turn = { status: 'completed', tools: [privateShell, output] }
  const rendered = await renderToString(createSSRApp(TurnContent, { turn, resourceNames: names, executionProgress: {}, conversationId: 'conversation-1' }))
  assert.equal((rendered.match(/execution\/credentials\/artifact-1\/download/g) || []).length, 1)
  assert.match(rendered, /<\/details>[\s\S]*class="credential-artifacts"/, 'The retrieval entry remains outside the collapsed activity')
  assert.doesNotMatch(rendered, /<details[^>]*\sopen(?:\s|>)/)
  const unbound = await renderToString(createSSRApp(TurnContent, { turn, resourceNames: names, executionProgress: {} }))
  assert.doesNotMatch(unbound, /execution\/credentials\//)
  const change = {
    ...fileDiff, operation_id: 'operation-1', asset_id: 'host-1', asset_name: '测试主机',
    before: 'old\n', after: 'final\n', net_known: true, added: 1, removed: 1,
  }
  const changesTurn = { status: 'completed', file_changes: [change], tools: [edit, { ...edit, id: 'edit-2' }] }
  assert.deepEqual(turnFileChanges(changesTurn), [change], 'Keep the sealed net projection, rather than summing repeated tool changes')
  assert.deepEqual(turnFileChanges({ ...changesTurn, status: 'running' }), [], 'Changes appear only after the turn ends')
  assert.deepEqual(turnFileChanges({ ...changesTurn, file_changes: [{ ...change, after: change.before, added: 0, removed: 0 }] }), [], 'Net zero changes stay hidden')
  assert.deepEqual(turnFileChanges({ status: 'completed', tools: [edit] }), [], 'Tool status or proposed content alone cannot prove a sealed file effect')
  const renderChanges = turn => renderToString(createSSRApp(TurnContent, { turn, resourceNames: {}, executionProgress: {} }))
  const changed = await renderChanges(changesTurn)
  for (const value of ['文件修改 · 1', '测试主机', change.path, '+1', '-1']) assert.ok(changed.includes(value))
  assert.match(changed, /<\/details>[\s\S]*class="file-changes"/, 'Confirmed effects remain outside the collapsed activity')
  assert.doesNotMatch(changed, /<details[^>]*\sopen(?:\s|>)|class="diff-editor"/, 'The sealed diff loads only when its file item is expanded')
  assert.doesNotMatch(await renderChanges({ ...changesTurn, status: 'running' }), /文件修改/)
  assert.doesNotMatch(await renderChanges({ ...changesTurn, file_changes: [] }), /文件修改/)
  const interruptedChange = { ...change, net_known: false }
  const interrupted = await renderChanges({ ...changesTurn, file_changes: [interruptedChange] })
  assert.ok(interrupted.includes('修改记录不连续'))
  assert.doesNotMatch(interrupted, /class="added"|class="removed"|净行数变化/, 'Broken chains must not expose unverifiable net counts')
  const otherAsset = { ...change, operation_id: 'operation-2', asset_id: 'host-2' }
  assert.equal(fileChangeAssetLabel(change, [change]), change.asset_name)
  assert.equal(fileChangeAssetLabel(change, [change, otherAsset]), '测试主机 · host-1')
  assert.equal(fileChangeAssetLabel(otherAsset, [change, otherAsset]), '测试主机 · host-2')
  const isolated = await renderChanges({ ...changesTurn, file_changes: [change, otherAsset] })
  assert.ok(isolated.includes('文件修改 · 2'))
  assert.ok(isolated.includes('测试主机 · host-1'))
  assert.ok(isolated.includes('测试主机 · host-2'))
  const escaped = await renderChanges({ ...changesTurn, file_changes: [{ ...change, path: '/tmp/<img src=x onerror=alert(1)>' }] })
  assert.ok(escaped.includes('&lt;img src=x onerror=alert(1)&gt;'))
  assertNoElements(escaped, 'img', 'script')
  console.log('AI file and private Shell presentation passed: sealed diff controls, END-only net file projections, asset isolation and owner-bound credential downloads.')
} finally {
  await server.close()
}
