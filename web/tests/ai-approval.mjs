import assert from 'node:assert/strict'
import { parse } from '@vue/compiler-dom'
import { assertNoElements } from './html-assertions.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { afterOpeningProcess } from './ai-open-process.mjs'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'

const server = await createSSRTestServer()
try {
  const { default: Approval } = await server.ssrLoadModule('/src/components/AIExecutionApproval.vue')
  const { default: TurnContent } = await server.ssrLoadModule('/src/components/AITurnContent.vue')
  const { turnApprovals } = await server.ssrLoadModule('/src/ai/approval.ts')
  const { toolPresentation } = await server.ssrLoadModule('/src/ai/toolPresentation.ts')
  const base = {
    id: 'operation-1', tool_id: 'tool-1', action: 'execute_shell', target: '验收主机',
    request: { command: 'systemctl restart sample.service', reason: '是否允许我重启服务，以便加载新配置？' },
    digest: 'digest-1', mode: 'review', mandatory: false,
    decision: 'pending', status: 'prepared', expires_at: '2026-10-25T15:00:00Z',
  }
  const review = {
    purpose: 'automatic', status: 'ask', risk: 'unknown', decision: 'ask',
    explanation: '目标与维护任务一致。', recommendation: '请确认是否接受中断。',
    uncertainties: '尚未确认该服务的业务依赖。', model_id: 'review-model-1',
    model_version: '3', reviewed_at: '2026-10-25T14:00:00Z',
  }
  const render = operation => renderToString(createSSRApp(Approval, { operation, busy: false }))
  const upload = await render({
    ...base, action: 'workspace_import', target: 'AI Workspace',
    request: { transport: 'workspace', space_path: '/reports/orders.csv', path: 'source.csv' },
  })
  assert.match(upload, /导入文件到 Workspace.*源文件.*个人空间.*orders.csv.*目标文件.*AI Workspace.*source.csv/s)
  const download = await render({
    ...base, action: 'workspace_export', target: 'AI Workspace', request: { transport: 'workspace', path: 'result.csv' },
  })
  assert.match(download, /源文件.*AI Workspace.*result.csv.*目标文件.*会话附件/s)
  const assetImport = await render({
    ...base, action: 'asset_import_file', mode: 'full', mandatory: true,
    request: { library_id: '42', library_origin_host: '89', host_id: '90', agent_id: '105',
      library_name: 'backup.sql', path: '/tmp/restore.sql', reason: '导入测试数据' },
  })
  assert.match(assetImport, /将文件导入资产.*验收主机.*导入测试数据.*来源资产.*89.*源文件.*backup.sql.*42.*目标文件.*Agent#105.*restore.sql/s)
  const assetExport = await render({
    ...base, action: 'asset_export_file', request: { connection_id: '15', path: '/srv/reports/users.csv' },
  })
  assert.match(assetExport, /从资产导出文件.*源文件.*SSH#15.*users.csv.*目标文件.*会话附件/s)
  const workspaceWrite = await render({
    ...base, action: 'workspace_write_file', target: 'AI Workspace',
    request: { transport: 'workspace', path: 'output.txt', content: '<script>unsafe()</script>' },
  })
  assert.match(workspaceWrite, /output.txt.*&lt;script&gt;unsafe/s)
  assertNoElements(workspaceWrite, 'script')
  const workspaceEdit = await render({
    ...base, action: 'workspace_edit_file', target: 'AI Workspace',
    request: { transport: 'workspace', path: 'report.csv', old_string: 'fiction,32', new_string: 'fiction,35' },
  })
  assert.match(workspaceEdit, /编辑 Workspace 文件.*report.csv.*diff-editor/s)
  const registration = {
    name: 'QA', host_id: '6', address: '2001:db8::1', port: 22, username: 'qa',
    needs_credentials: true, auth_type: 'password', gateway: { agent_host_id: '8' },
    password: 'sentinel-should-not-render', private_key: 'sentinel-should-not-render',
  }
  const preview = await render({ ...base, action: 'asset_add_ssh_connection', request: { registration } })
  for (const text of ['添加 SSH 连接', '[2001:db8::1]:22', 'Agent #8', 'qa', '凭据管理', 'type="password"', 'autocomplete="new-password"'])
    assert.ok(preview.includes(text), text)
  assert.doesNotMatch(preview, /sentinel|仅提交给/)
  assert.match(preview, /登录密码.*<svg.*type="password"/s)
  const sshKey = await render({ ...base, action: 'asset_add_ssh_connection',
    request: { registration: { auth_type: 'private_key', credential_id: '54' } } })
  assert.match(sshKey, /SSH 私钥.*#54/s)
  assert.doesNotMatch(sshKey, /type="password"/)
  const full = await render({ ...base, mode: 'full', mandatory: true, action: 'database_install_driver',
    request: { registration: { driver_id: 'postgresql-42.7.14' } } })
  assert.match(full, /安装数据库驱动.*拒绝.*允许一次/s)
  assert.doesNotMatch(full, /type="password"/)
  const summary = toolPresentation({ name: 'asset_add_ssh_connection', arguments: registration,
    result: { status: 'created', connection_id: '9', test_status: 'failed' } }, {})
  assert.doesNotMatch(JSON.stringify(summary), /sentinel/)
  assert.ok(summary.messages.some(text => text.includes('连接已保存，测试失败')))
  const shellCall = { name: 'asset_execute_shell', arguments: base.request }
  for (const status of ['completed', 'failed']) {
    const result = { status, execution_id: 'test-execution', result: { outcome_known: true, exit_code: status === 'failed' ? 1 : 0 } }
    const archived = JSON.parse(JSON.stringify({ ...shellCall, status, result }))
    assert.equal(toolPresentation(archived, {}).reason, undefined)
    assert.equal(toolPresentation(archived, {}).code.text, base.request.command)
    assert.equal(toolPresentation(archived, {}).fields.find(field => field.label === '退出码').value, String(result.result.exit_code))
    assert.equal(toolPresentation(shellCall, {}, { status, result }).reason, undefined)
    assert.equal(toolPresentation({ ...archived, name: 'database_execute_sql' }, {}).reason, base.request.reason)
  }
  assert.equal(toolPresentation({ ...shellCall, name: 'execute_shell', result: { result: { outcome_known: true, exit_code: 1 } } }, {}).reason, undefined)
  for (const result of [undefined, { denied: true }, { status: 'cancelled' }, { status: 'unknown' }, { status: 'running', running: true }, { status: 'failed', code: 'execution_not_started' }]) {
    assert.equal(toolPresentation({ ...shellCall, status: 'failed', result }, {}).reason, base.request.reason)
  }
  const manual = await render({ ...base, target_account: 'admin', review })
  for (const text of [base.request.reason, base.target, '账号 admin', base.request.command, review.explanation, review.recommendation, review.uncertainties, '允许一次', '拒绝']) {
    assert.ok(manual.includes(text), `Manual card must retain ${text}`)
  }
  const [section] = parse(manual, { comments: false }).children
  assert.equal(section.tag, 'section')
  const [body, footer] = section.children
  assert.equal(body.tag, 'div')
  assert.equal(body.props.find(prop => prop.name === 'class')?.value?.content, 'request-body')
  const [heading] = body.children
  assert.equal(heading.tag, 'h3')
  assert.equal(heading.children[0].content, base.request.reason)
  assert.equal(footer.tag, 'footer')
  assert.ok(footer.children.some(child =>
    child.tag === 'button' && child.children.some(text => text.content === '允许一次')
  ))
  assert.ok(manual.indexOf(base.target) < manual.indexOf(base.request.command))
  assert.doesNotMatch(manual, /[?？]{2}|始终允许|允许类似命令/)
  const declarative = await render({ ...base, request: { ...base.request, reason: '重启服务可加载新配置。' } })
  assert.match(declarative, /<h3[^>]*>重启服务可加载新配置。<\/h3>/)
  const missing = await render({ ...base, request: { ...base.request, reason: ' ', description: '重启指定服务' } })
  assert.match(missing, /<h3[^>]*>可以让我运行这条命令吗？<\/h3>/)
  assert.ok(missing.includes('重启指定服务') && missing.includes(base.request.command))
  const path = '/etc/redis/redis.conf'
  const file = {
    ...base, action: 'edit_file', target_account: 'root', connection_name: '维护 SSH', risk: 'high',
    request: { reason: '是否允许我更新 Redis 配置？', description: '更新 Redis 配置', cwd: '/', path },
    file_diff: { path, before: 'timeout 0', after: 'timeout 60' },
  }
  const edit = await render(file)
  assert.match(edit, /<h3[^>]*>是否允许我更新 Redis 配置？<\/h3>/)
  assert.equal(edit.split(path).length - 1, 1)
  assert.equal(edit.split('class="file-diff"').length - 1, 1)
  assert.doesNotMatch(edit, /工作目录|request-description|<span[^>]*>文件<\/span>/)
  assert.match(edit, /<details class="target-details"[^>]*><summary[^>]*>.*?验收主机.*?<\/summary>.*?连接 维护 SSH.*?账号 root.*?<\/details>.*?高风险/s)
  assert.doesNotMatch(edit, /<details[^>]*\sopen(?:\s|>)/)
  const relative = await render({ ...file, action: 'read_file', file_diff: undefined,
    request: { reason: file.request.reason, cwd: '/srv', path: 'redis.conf' } })
  assert.match(relative, /工作目录.*?\/srv.*?redis\.conf/s)
  const shell = await render({ ...base, request: { ...base.request, command: './check', cwd: '/srv/redis' } })
  assert.match(shell, /工作目录.*?\/srv\/redis.*?\.\/check/s)
  const oldFile = await render({ ...file, request: { ...file.request, reason: '', description: path } })
  assert.match(oldFile, /<h3[^>]*>可以让我执行这项文件操作吗？<\/h3>/)
  assert.equal(oldFile.split(path).length - 1, 1)
  assert.ok(manual.includes('查看审查意见'))
  const incomplete = await render({
    ...base,
    review: { ...review, decision: 'approve', error_code: 'review_history_incomplete' },
  })
  assert.match(incomplete, /role="status"[^>]*>历史记录不完整，请核对本次目标和操作/)
  assert.ok(incomplete.includes(review.recommendation))
  assert.ok(incomplete.includes('允许一次'))
  assert.ok(manual.includes('风险：未知'))
  const escalated = await render({ ...base, risk: 'unknown', review: { ...review, risk: 'high' } })
  assert.ok(escalated.includes('高风险'))
  assert.ok(escalated.includes('风险：较高'))
  assert.doesNotMatch(manual, /<details[^>]*\sopen(?:\s|>)/)
  assert.ok(manual.indexOf(base.request.command) < manual.indexOf('允许一次'))
  for (const text of ['review-model-1', '模型版本：', '审查时间：']) assert.ok(!manual.includes(text))

  const advice = { ...base, mandatory: true, review: { ...review, purpose: 'advice', status: 'approved', decision: 'approve', risk: 'low' } }
  const highRisk = await render(advice)
  assert.ok(highRisk.includes(base.request.reason))
  assert.ok(highRisk.includes(review.explanation))
  assert.ok(highRisk.includes('拒绝'))
  assert.ok(!highRisk.includes('仅供参考，是否执行由你决定。'))
  assert.ok(highRisk.includes('允许一次'))
  assert.doesNotMatch(highRisk, /自动.*(?:通过|批准)|审核通过/)
  const analyzing = await render({ ...advice, review: { ...advice.review, status: 'reviewing' } })
  assert.ok(analyzing.includes('正在分析风险'))
  assert.ok(analyzing.includes('允许一次'), 'Advisory review must not block the final human decision')
  const reviewing = await render({ ...base, review: { ...review, status: 'reviewing' } })
  assert.ok(!reviewing.includes('execution-card'))
  assert.ok(!reviewing.includes('允许一次'), 'An automatic review must finish before manual fallback')

  for (const status of ['failed', 'unconfigured']) {
    const unavailable = await render({ ...base, review: { ...review, status } })
    assert.ok(unavailable.includes(status === 'failed' ? '未获得有效审查意见' : '未配置审查模型'))
    assert.ok(unavailable.includes('允许一次'))
    assert.ok(!unavailable.includes('风险：'))
    assert.ok(!unavailable.includes(review.explanation), 'A failed response must not appear as a valid opinion')
  }
  const timeout = await render({ ...base, review: { ...review, status: 'failed', error_code: 'review_timeout' } })
  assert.match(timeout, /审查超时。/)
  assert.doesNotMatch(timeout, /需由你确认/)
  assert.match(timeout, /允许一次/)
  const legacy = await render({ ...base, review_status: 'unconfigured' })
  assert.ok(legacy.includes('未配置审查模型。'))
  assert.ok(legacy.includes('允许一次'))
  const legacyReviewing = await render({ ...base, review_status: 'reviewing' })
  assert.ok(!legacyReviewing.includes('execution-card'))
  const failedLong = await render({ ...base, review: { ...review, status: 'failed', explanation: '无效审查内容'.repeat(80) } })
  assert.ok(!failedLong.includes('无效审查内容'))
  const longReview = { ...base, review: { ...review, explanation: '完整审查意见'.repeat(80) } }
  const collapsed = await render(longReview)
  assert.ok(collapsed.includes(longReview.review.explanation))
  assert.match(collapsed, /<details[^>]*class="request-review-details"/)
  assert.doesNotMatch(collapsed, /<details[^>]*\sopen(?:\s|>)/)

  const allowed = { ...advice, decision: 'allowed', status: 'completed' }
  const accepted = await render(allowed)
  assert.ok(accepted.includes('本人决定：已批准'))
  assert.ok(accepted.includes(review.recommendation))
  assert.ok(!accepted.includes('允许一次'))
  const rejected = await render({ ...advice, decision: 'denied', code: 'user_denied' })
  assert.ok(rejected.includes('本人决定：已拒绝'))
  assert.ok(rejected.includes(review.recommendation))
  const denied = await render({ ...base, decision: 'denied', code: 'permission_denied' })
  assert.ok(!denied.includes('本人决定：'), 'A policy denial is not a human decision')
  const escaped = await render({ ...base, review: { ...review, explanation: '<script>alert(1)</script>' } })
  assertNoElements(escaped, 'script')
  assert.ok(escaped.includes('&lt;script&gt;'))

  const turn = {
    id: 'turn-1', status: 'completed',
    tools: ['tool-1', 'tool-2'].map(id => ({
      id, call_id: id, name: 'execute_shell', status: 'completed',
      arguments: base.request, created_at: '2026-10-25T14:00:00Z',
    })),
  }
  const ordinary = { ...base, id: 'operation-2', tool_id: 'tool-2', decision: 'allowed', status: 'completed' }
  const foreign = { ...allowed, id: 'operation-other', tool_id: 'other-tool' }
  const records = JSON.parse(JSON.stringify([foreign, ordinary, allowed]))
  const archived = turnApprovals(turn, records)
  assert.deepEqual(archived.active, [])
  assert.deepEqual(archived.history, [])
  assert.deepEqual(archived.tools.map(item => item.id), ['operation-1', 'operation-2'])
  assert.deepEqual(archived.tools[0].review, advice.review)
  for (const status of ['running', 'failed', 'cancelled', 'interrupted']) {
    const visible = turnApprovals({ ...turn, status }, records)
    assert.equal(visible.history.length, 0)
    assert.equal(visible.active.length, 0)
    assert.equal(visible.tools[0].id, allowed.id)
  }
  const waiting = { ...base, review: { ...review, status: 'reviewing' } }
  const automaticWait = turnApprovals(turn, [waiting])
  assert.deepEqual(automaticWait.active, [])
  assert.equal(automaticWait.tools[0].id, waiting.id)
  const pending = turnApprovals(turn, [{ ...base, review }])
  assert.equal(pending.active.length, 1)
  assert.equal(pending.history.length, 0)
  for (const turnStatus of ['running', 'completed', 'failed', 'cancelled', 'interrupted']) {
    for (const operation of [
      { ...advice, decision: 'denied', code: 'user_denied' },
      { ...base, decision: 'denied', code: 'permission_denied' },
    ]) {
      const blocked = turnApprovals({ ...turn, status: turnStatus }, [operation])
      assert.equal(blocked.active.length, 0, 'A decided denial must not remain an independent card')
      assert.equal(blocked.history.length, 0)
      assert.equal(blocked.tools[0].id, operation.id)
      assert.deepEqual(blocked.tools[0].review, operation.review, 'The original opinion is retained with its tool')
    }
    const unresolved = turnApprovals({ ...turn, status: turnStatus }, [{ ...advice }])
    assert.equal(unresolved.active.length, 1, 'An undecided high-risk request must remain visible')
    assert.equal(unresolved.tools.length, 0)
  }
  assert.equal(turnApprovals(turn, [{ ...advice, decision: 'denied', status: 'unknown' }]).active.length, 1)
  for (const turnStatus of ['running', 'completed', 'failed', 'cancelled', 'interrupted']) {
    for (const status of ['completed', 'failed', 'cancelled']) {
      const grouped = turnApprovals({ ...turn, status: turnStatus }, [{ ...allowed, status }])
      assert.equal(grouped.active.length, 0, 'A decided terminal high-risk operation belongs in its tool')
      assert.equal(grouped.history.length, 0)
      assert.equal(grouped.tools[0].id, allowed.id)
    }
    for (const decision of ['expired', 'cancelled']) {
      const grouped = turnApprovals({ ...turn, status: turnStatus }, [{ ...advice, decision }])
      assert.equal(grouped.active.length, 0)
      assert.equal(grouped.history.length, 0)
      assert.equal(grouped.tools[0].decision, decision)
    }
  }
  const failedAdvice = {
    ...allowed, status: 'failed',
    request: { ...allowed.request, command: 'iptables -S' },
    review: { ...allowed.review, status: 'failed', error_code: 'review_request_failed' },
  }
  const failedAdviceGroup = turnApprovals({ ...turn, status: 'running' }, [failedAdvice])
  assert.equal(failedAdviceGroup.active.length, 0, 'A manually approved command failure must not leave an independent card')
  assert.equal(failedAdviceGroup.history.length, 0)
  assert.equal(failedAdviceGroup.tools[0].request.command, 'iptables -S')
  assert.deepEqual(failedAdviceGroup.tools[0].review, failedAdvice.review)
  for (const status of ['prepared', 'running']) {
    for (const turnStatus of ['running', 'completed']) {
      const grouped = turnApprovals({ ...turn, status: turnStatus }, [{ ...allowed, status }])
      assert.deepEqual(grouped.active, [], 'A manually approved operation must leave the conversation surface immediately')
      assert.deepEqual(grouped.history, [])
      assert.equal(grouped.tools[0].id, allowed.id)
    }
  }
  assert.equal(turnApprovals(turn, [{ ...allowed, status: 'unknown' }]).active.length, 1)
  const automatic = { ...base, decision: 'allowed', review: { ...review, status: 'approved', decision: 'approve', risk: 'low' } }
  for (const status of ['prepared', 'running', 'completed', 'failed']) {
    for (const turnStatus of ['running', 'completed']) {
      const grouped = turnApprovals({ ...turn, status: turnStatus }, [{ ...automatic, status }])
      assert.equal(grouped.active.length, 0, 'An automatically allowed tool must not remain an independent card')
      assert.equal(grouped.history.length, 0)
      assert.equal(grouped.tools[0].id, automatic.id)
    }
  }
  assert.equal(turnApprovals(turn, [{ ...automatic, status: 'unknown' }]).active.length, 1)
  assert.equal(turnApprovals(turn, [{ ...automatic, mandatory: true }]).tools.length, 1)
  assert.equal(turnApprovals(turn, [{ ...automatic, risk: 'high' }]).tools.length, 1)
  const embedded = await renderToString(createSSRApp(Approval, { operation: automatic, busy: false, embedded: true }))
  assert.ok(embedded.includes('tool-review'))
  assert.match(embedded, /<details[^>]*class="tool-review"[^>]*>\s*<summary[^>]*>审批记录<\/summary>/)
  assert.doesNotMatch(embedded, /<details[^>]*\sopen(?:\s|>)/)
  assert.ok(embedded.includes(review.explanation))
  assert.ok(!embedded.includes('execution-card'))
  assert.ok(!embedded.includes(base.target))
  assert.ok(!embedded.includes(base.request.command))
  assert.ok(!embedded.includes('允许一次'))
  const embeddedDenial = await renderToString(createSSRApp(Approval, {
    operation: { ...advice, decision: 'denied', code: 'user_denied' }, busy: false, embedded: true,
  }))
  assert.ok(embeddedDenial.includes('本人决定：已拒绝'))
  assert.ok(embeddedDenial.includes(review.recommendation))
  assert.ok(!embeddedDenial.includes('execution-card'))
  assert.ok(!embeddedDenial.includes('允许一次'))
  const embeddedFailure = await renderToString(createSSRApp(Approval, {
    operation: failedAdviceGroup.tools[0], busy: false, embedded: true,
  }))
  assert.ok(embeddedFailure.includes('本人决定：已批准'))
  assert.ok(embeddedFailure.includes('审查意见不可用'))
  assert.ok(!embeddedFailure.includes('execution-card'))
  const renderHistory = component => renderToString(createSSRApp({
    render: () => h(component, { turn, resourceNames: {}, executionProgress: {} }, {
      process: () => h(Approval, { operation: archived.tools[0], busy: false, embedded: true }),
    }),
  }))
  const history = await renderHistory(TurnContent)
  assert.ok(history.includes('turn-process'))
  assert.ok(!history.includes('本人决定：已批准'))
  assert.match(await renderHistory(afterOpeningProcess(TurnContent)), /本人决定：已批准/)
  assert.doesNotMatch(history, /<details[^>]*\sopen(?:\s|>)/)
  console.log('AI approval checks passed: manual visibility, tool-bound automatic opinions and denials, readable expansion and preserved source data.')
} finally {
  await server.close()
}
