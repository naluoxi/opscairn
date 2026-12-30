import assert from 'node:assert/strict'
import { auditCodeOptions, auditLabelPack, auditLocales, auditToolCodes } from './audit-code-fixture.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'

const optionCodes = await auditCodeOptions()
const tools = await auditToolCodes()
assert.deepEqual(optionCodes.sources, [{ value: 'mcp' }, { value: 'ssh_gateway' }])
const packs = new Map(await Promise.all(auditLocales.map(async locale => [locale, await auditLabelPack(locale)])))
const auditSource = packs.get('zh-CN')
const placeholders = text => [...text.matchAll(/\{([A-Za-z_][A-Za-z_0-9]*)\}/g)].map(match => match[1]).sort()
for (const [locale, pack] of packs) {
  assert.deepEqual(Object.keys(pack).sort(), Object.keys(auditSource).sort(), locale)
  for (const [group, reference] of Object.entries(auditSource)) {
    assert.deepEqual(Object.keys(pack[group]).sort(), Object.keys(reference).sort(), `${locale} ${group}`)
    for (const [key, value] of Object.entries(pack[group])) {
      assert.ok(typeof value === 'string' && value.trim(), `empty ${locale} key ${key}`)
      assert.deepEqual(placeholders(value), placeholders(reference[key]), `${locale} placeholders for ${key}`)
    }
  }
  for (const operation of ['inspect', 'list', 'logs', 'restart', 'start', 'status', 'stop']) {
    const labels = ['requested', 'completed', 'failed', 'outcome_unknown']
      .map(phase => pack.actions[`docker.${operation}.${phase}`])
    assert.equal(new Set(labels).size, labels.length, `${locale}: Docker ${operation} phases need distinct labels`)
  }
}
assert.deepEqual(Object.keys(auditSource.actions).sort(), optionCodes.actions.map(({ value }) => value))
assert.deepEqual(Object.keys(auditSource.resources).sort(), optionCodes.resource_types.map(({ value }) => value).sort())

const server = await createSSRTestServer()
try {
  const { auditAction, auditActor, auditBusinessDetails, auditDuration, auditOutcome, auditResourceName, auditResourceType, auditSummary } = await server.ssrLoadModule('/src/auditPresentation.ts')
  const { applyAccountLocale, languageOptions, tr } = await server.ssrLoadModule('/src/i18n/index.ts')
  const { auditLabel } = await server.ssrLoadModule('/src/i18n/auditLabels.ts')
  assert.deepEqual(languageOptions.map(({ value }) => value).sort(), [...auditLocales].sort())
  for (const [locale, pack] of packs) {
    applyAccountLocale(locale)
    const toolLabel = (name, action = 'ai.tool') => auditSummary({ execution_label: name }, action)
    const unknown = tr('ai.aiActivity.unknownTool')
    for (const name of tools.names) {
      const label = toolLabel(name)
      assert.ok(label && label !== unknown && label !== name, `${locale} missing tool ${name}`)
      for (const action of ['ai.tool', 'mcp.tool']) {
        const detail = { version: 1, execution_label: name, outcome: 'succeeded' }
        assert.equal(toolLabel(name, action), label)
        assert.equal(toolLabel(name, action + '.start'), label)
        assert.equal(toolLabel(name, action + '.finish'), label)
        const fields = auditBusinessDetails({ action, detail })
        assert.equal(fields.filter(row => row.value === label).length, 1, `${locale} ${action} ${name}`)
        assert.equal(detail.execution_label, name, 'technical identifier must stay intact')
      }
    }
    for (const [legacy, name] of tools.aliases) {
      assert.equal(toolLabel(legacy), toolLabel(name), `${locale} alias ${legacy}`)
    }
    for (const name of ['future_tool', '__proto__', 'constructor']) assert.equal(toolLabel(name), unknown)
    assert.equal(toolLabel(undefined), '')
    assert.equal(toolLabel('asset_execute_shell', 'agent.update'), '')
    assert.equal(auditAction('ai.workspace.revoke', { outcome: 'succeeded' }), pack.actions['ai.workspace.revoke'])
    for (const action of ['pki.ca.cutover', 'pki.ca.retire', 'pki.ca.finalize']) {
      const detail = { outcome: 'succeeded', change_kind: 'offline_workspace_skipped', workspace_identity: 'workspace:test' }
      const label = tr('audit.auditPresentation.workspaceSkipped')
      assert.equal(auditSummary(detail, action), label)
      const fields = auditBusinessDetails({ action, detail })
      assert.equal(fields.filter(row => row.value === label).length, 1)
      assert.ok(!fields.some(row => row.value.includes(detail.workspace_identity)))
      assert.equal(auditSummary({ outcome: 'succeeded' }, action), '')
    }
    const rejectedSkip = auditSummary({ workspace_skip_requested: true, reason_code: 'conflict' }, 'pki.ca.failed')
    assert.ok(rejectedSkip.includes(tr('audit.auditPresentation.workspaceSkipRequested')))
    assert.ok(rejectedSkip.includes(pack.reasons.conflict))
    for (const [group, labels] of Object.entries(pack)) {
      for (const [code, label] of Object.entries(labels)) {
        assert.equal(auditLabel(group, code), label, `${locale}: ${group}.${code}`)
      }
    }
    for (const grouped of [
      'ai.chat', 'ai.title', 'ai.tool', 'mcp.tool', 'database.sql', 'database.transaction', 'database.result.edit',
      'database.result.close', 'database.result.fetch', 'database.driver.install', 'execution', 'execution.session',
      'execution.file_undo', 'execution.private_input', 'terminal', 'ssh.terminal', 'ssh.session', 'ssh.forward',
      'ssh.status', 'rdp', 'vnc', 'gateway', 'ssh_gateway.session', 'ssh_gateway.exec', 'ssh_gateway.sftp',
      'ssh_gateway.listen', 'ssh_gateway.forward', 'ssh_gateway.reverse', 'agent.update', 'smart.raw.read',
      'alert.webhook.test', 'files.transfer', 'ai.docker.read', 'mcp.docker.read',
      ...Object.keys(pack.actions).filter(key => /^(files|docker|personal_space)\..+\.(completed|result)$/.test(key))
        .map(key => key.slice(0, key.lastIndexOf('.'))),
    ]) {
      assert.notEqual(auditAction(grouped), pack.messages.unidentifiedAction, `${locale} ${grouped}`)
    }
    for (const [phase, outcome] of [['requested', 'requested'], ['completed', 'succeeded'], ['failed', 'failed'], ['outcome_unknown', 'unknown']]) {
      const action = 'docker.restart.' + phase
      assert.equal(auditAction(action), pack.actions[action], locale)
      assert.equal(auditAction(action, { outcome }), pack.operations['docker.restart'], locale)
      assert.ok(auditOutcome(action, { outcome }), locale)
    }
    for (const [phase, outcome] of [['requested', 'requested'], ['completed', 'succeeded'], ['failed', 'failed']]) {
      const action = 'mcp.docker.read.' + phase
      assert.equal(auditAction(action), pack.actions[action], locale)
      assert.equal(auditAction(action, { outcome }), pack.operations['mcp.docker.read'], locale)
    }
    for (const outcome of ['requested', 'failed']) {
      const action = 'ssh.forward.' + outcome
      assert.equal(auditAction(action), pack.actions[action], locale)
      assert.equal(auditAction(action, { outcome }), pack.operations['ssh.forward'], locale)
    }
    assert.notEqual(pack.actions['mcp.tool.start'], pack.actions['mcp.tool.finish'], locale)
    assert.equal(auditAction('fixture.future.operation'), pack.messages.unidentifiedAction, locale)
    assert.equal(auditAction('terminal.open'), pack.actions['terminal.open'], locale)
    assert.equal(auditAction('agent.update', { change_kind: 'automatic' }), pack.messages.automaticAgentUpdate, locale)
    assert.equal(auditAction('agent.update', { change_kind: 'manual' }), pack.messages.manualAgentUpdate, locale)
    assert.equal(auditAction('agent.update', { change_kind: 'resolved' }), pack.messages.resolveAgentUpdate, locale)
    assert.equal(auditAction('agent.auto_update', { change_kind: 'enabled' }), pack.messages.enableAgentUpdates, locale)
    assert.equal(auditAction('agent.auto_update', { change_kind: 'disabled' }), pack.messages.disableAgentUpdates, locale)
    assert.equal(auditAction('authz.denied', { change_kind: 'password_reset' }), pack.actions['user.password.reset'], locale)
    for (const change_kind of ['credential_management', 'database_management', 'database_driver', 'web_enrollment', 'rdp_target', 'vnc_target', 'ca_management', 'ssh_protection']) {
      const detail = { change_kind, outcome: 'unknown', reason_code: 'storage_error' }
      assert.equal(auditAction('authz.denied', detail), pack.operations['authz.' + change_kind], locale)
      assert.equal(auditAction('authz.denied', { change_kind, outcome: 'denied' }), pack.operations['authz.' + change_kind], locale)
    }
    const gateway = { resource_type: 'gateway', outcome: 'succeeded', context: 'source=2001:db8::5 tcp_peer=10.0.0.1 method=publickey source=10.0.0.2 tcp_peer=10.0.0.3 failure=password' }
    const fields = auditBusinessDetails({ action: 'ssh_gateway.exec.open', detail: gateway })
    assert.equal(fields.find(row => row.label === tr('settings.sshProtection.clientIP')).value, '2001:db8::5')
    assert.equal(fields.find(row => row.label === tr('settings.sshProtection.tcpPeer')).value, '10.0.0.1')
    assert.equal(auditSummary(gateway, 'ssh_gateway.login'), '')
    const ban = { ...gateway, resource_name: '2001:db8::5', context: 'source=2001:db8::5 kind=observed hits=15 tcp_peer=10.0.0.1 end=expired reason=password' }
    assert.equal(auditSummary(ban, 'ssh_gateway.ban.expired'), tr('settings.sshProtection.wouldBlock', { count: 15 }))
    assert.equal(auditSummary(ban, 'database.sql'), '')
    assert.equal(auditBusinessDetails({ action: 'ssh_gateway.ban.expired', detail: ban }).filter(row => row.value === ban.resource_name).length, 1)
    assert.equal(auditSummary({ context: 'source=192.0.2.1 tcp_peer=10.0.0.1 failure=otp' }, 'ssh_gateway.login'), tr('settings.sshProtection.badOtp'))
    assert.equal(auditSummary({ context: 'source=192.0.2.1 tcp_peer=10.0.0.1 failure=key_rejected' }, 'ssh_gateway.login'), tr('settings.sshProtection.keysRejected'))
    assert.equal(auditSummary({ context: 'source=192.0.2.1 tcp_peer=10.0.0.1 failure=publickey' }, 'ssh_gateway.login'), tr('settings.sshProtection.badKey'))
    assert.equal(auditSummary({ context: 'source=192.0.2.1 kind=observed hits=0 tcp_peer=10.0.0.1 reason=key_rejected' }, 'ssh_gateway.ban.observed'), tr('settings.sshProtection.keysRejected'))
    assert.equal(auditSummary({ context: 'source=192.0.2.1 kind=manual hits=2 end=released' }, 'ssh_gateway.ban.release'), tr('settings.sshProtection.hits', { count: 2 }))
    assert.equal(auditSummary({ context: 'source=192.0.2.1 kind=manual hits=2 end=released hits=99' }, 'ssh_gateway.ban.release'), '')
    assert.equal(auditAction('authz.denied', { change_kind: 'database_management', resource_type: 'user' }), pack.actions['database.grants.replace'], locale)
    assert.notEqual(pack.actions['database.sql.cleanup'], pack.actions['database.transaction.cleanup'], locale)
    for (const [request, neutral] of [
      ['personal_space.mount.requested', 'personal_space.mount.result'],
      ['alert.webhook.test.requested', 'alert.webhook.test.result'],
      ['ssh.status.requested', 'ssh.status.completed'],
      ['database.transaction.commit_requested', 'database.transaction.committed'],
    ]) {
      assert.equal(auditAction(request), pack.actions[request], locale)
      assert.equal(auditAction(request, { outcome: 'requested' }), pack.actions[neutral], locale)
    }
  }
  applyAccountLocale('zh-CN')
  assert.equal(auditDuration(), '')
  assert.equal(auditDuration(0), '0 ms')
  assert.equal(auditDuration(126), '126 ms')
  assert.equal(auditDuration(8300), '8.3 s')
  assert.equal(auditDuration(65000), '01:05')
  assert.equal(auditDuration(3661000), '1:01:01')
  assert.equal(auditOutcome('terminal', { outcome: 'unknown' }, 'closed'), '已关闭')
  assert.equal(auditOutcome('execution', { outcome: 'requested' }, 'pending'), '待审批')
  assert.equal(auditOutcome('files.transfer', { outcome: 'failed' }, 'partial'), '部分成功')
  assert.equal(auditSummary({ context: 'completed=2 total=3 skipped=1' }, 'files.transfer'), '已完成 2/3 项，跳过 1 项')
  assert.equal(auditSummary({ context: 'completed=2 total=3 skipped=1' }, 'ai.chat'), '')
  const item = {
    id: '1001', actor: 'alice', action: 'ssh.connection.update', target: '2001',
    created_at: '2026-10-26T12:00:00Z',
    detail: {
      version: 1, outcome: 'succeeded', resource_type: 'ssh_connection', resource_name: '运维 SSH',
      resource_context: '生产服务器', host_name: '生产服务器', host_id: '3001',
      connection_id: '2001', connection_name: '运维 SSH',
      credential_id: '4002', credential_name: '新运维密钥', previous_credential_id: '4001', previous_credential_name: '旧运维密钥',
      actor_id: '5001', reason_code: 'access_denied', context: 'unparsed technical context',
    },
  }
  const mcp = {
    ...item, action: 'mcp.tool.finish',
    detail: { version: 1, outcome: 'succeeded', resource_type: 'mcp_grant', resource_name: 'CLI client',
      execution_label: 'asset_get_metrics', context: 'client_id=example grant_id=42 work_id=fixture' },
  }
  assert.equal(auditSummary(mcp.detail), '读取最新指标')
  const mcpDetails = auditBusinessDetails(mcp)
  assert.equal(mcpDetails.find(row => row.label === 'MCP 客户端')?.value, 'CLI client')
  assert.equal(mcpDetails.find(row => row.label === 'MCP 工具')?.value, '读取最新指标')
  for (const [execution_label, title] of [
    ['asset_execute_shell', '执行 Shell 命令'], ['asset_edit_file', '编辑主机文件'],
    ['database_execute_sql', '执行 SQL'], ['execution_get_output', '获取执行结果'],
  ]) assert.equal(auditSummary({ execution_label }, 'ai.tool'), title)
  const denied = { ...mcp.detail, outcome: 'denied', reason_code: 'access_denied' }
  assert.equal(auditSummary(denied, 'mcp.tool'), auditSource.reasons.access_denied)
  assert.ok(auditBusinessDetails({ ...mcp, detail: denied }).some(row => row.value === '读取最新指标'))
  const upgrade = { ...item, action: 'agent.update', detail: { execution_label: 'scheduled by operator' } }
  assert.ok(auditBusinessDetails(upgrade).some(row => row.value === 'scheduled by operator'))
  assert.equal(JSON.stringify(mcpDetails).includes('grant_id'), false)
  assert.equal(auditSummary({ ...mcp.detail, resource_type: 'asset' }), '')
  const details = auditBusinessDetails(item)
  const field = (label) => details.find((row) => row.label === label)?.value
  assert.equal(field('资源类型'), 'SSH 连接')
  assert.equal(field('资源名称'), '运维 SSH')
  assert.equal(field('所属资产'), '生产服务器')
  assert.equal(field('原凭据'), '旧运维密钥')
  assert.equal(field('新凭据'), '新运维密钥')
  assert.equal(field('结果'), '成功')
  assert.equal(field('关联连接'), undefined, 'Primary resource is not duplicated as an associated ID')
  assert.equal(field('所属位置'), undefined, 'An already named asset is not duplicated as location')
  const readable = JSON.stringify(details)
  for (const technical of [item.action, item.target, item.id, '3001', '4001', '4002', '5001', 'access_denied', 'unparsed technical context']) {
    assert.equal(readable.includes(technical), false, technical)
  }
  const missing = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'unknown', credential_id: 'secret-identifier' } })
  assert.equal(missing.find((row) => row.label === '资源名称')?.value, undefined)
  assert.equal(missing.find((row) => row.label === '使用凭据')?.value, undefined)
  assert.equal(JSON.stringify(missing).includes('secret-identifier'), false)
  assert.equal(auditActor({ ...item, actor: 'local-cli', detail: { ...item.detail, actor_type: 'cli' } }), '本机命令行')
  assert.equal(auditActor({ ...item, actor: 'claimed-user', detail: { ...item.detail, actor_type: 'unknown' } }), 'claimed-user（未认证）')
  const database = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'succeeded', resource_type: 'database_connection', resource_name: '账务主库', credential_id: '6002', previous_credential_id: '6001', authentication_type: 'database_password', authentication_username: 'report_user', connection_id: '7001', connection_name: '账务主库' } })
  assert.equal(database.find((row) => row.label === '原凭据')?.value, '数据库密码')
  assert.equal(database.find((row) => row.label === '新凭据')?.value, '数据库密码')
  assert.equal(database.find((row) => row.label === '目标账号')?.value, 'report_user')
  assert.equal(database.find((row) => row.label === '资源名称')?.value, '账务主库')
  const agent = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'succeeded', agent_id: 'agent-opaque-id' } })
  assert.equal(agent.find((row) => row.label === 'Agent 所属资产')?.value, undefined)
  assert.equal(JSON.stringify(agent).includes('agent-opaque-id'), false)
  const execution = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'succeeded', resource_type: 'database_connection', execution_id: 'execution-opaque-id' } })
  assert.equal(execution.find((row) => row.label === '关联执行')?.value, undefined)
  assert.equal(JSON.stringify(execution).includes('execution-opaque-id'), false)
  const grants = auditBusinessDetails({ ...item, detail: {
    version: 1, outcome: 'succeeded', resource_context: 'maintenance', authentication_username: 'maintenance',
    related_resources: [
      { resource_type: 'asset', resource_id: 'asset-private-id', resource_name: '生产服务器', change_kind: 'granted', permissions: ['visible', 'agent_terminal'], previous_permissions: [] },
      { resource_type: 'asset', resource_id: 'second-private-id', resource_name: '备用服务器', change_kind: 'revoked', permissions: [], previous_permissions: ['visible', 'ssh_terminal'] },
    ],
  } })
  assert.equal(grants.find((row) => row.label === '所属位置'), undefined)
  assert.equal(grants.find((row) => row.value.startsWith('生产服务器'))?.value, '生产服务器\n授予：查看资产、Agent 终端')
  assert.equal(grants.find((row) => row.value.startsWith('备用服务器'))?.value, '备用服务器\n撤销：查看资产、SSH 终端')
  assert.equal(JSON.stringify(grants).includes('private-id'), false)
  const databaseGrants = auditBusinessDetails({ ...item, detail: {
    version: 1, outcome: 'succeeded', resource_type: 'database_connection', resource_name: '账务主库',
    related_resources: [{ resource_type: 'user', resource_id: 'user-private-id', resource_name: 'reporter', change_kind: 'updated', permissions: ['visible', 'execute_sql'], previous_permissions: ['visible'] }],
  } })
  assert.equal(databaseGrants.find((row) => row.label === '关联用户')?.value, 'reporter\n权限由“查看数据库”调整为“查看数据库、执行 SQL”')
  const fileProperties = auditBusinessDetails({ ...item, detail: {
    version: 1, outcome: 'succeeded', resource_type: 'asset', resource_name: '文件验收机',
    previous_owner_uid: 0, previous_owner_gid: 0, owner_uid: 1000, owner_gid: 1000,
    previous_mode: '4755', mode: '4755', change_kind: 'file_properties_confirmed',
  } })
  assert.equal(fileProperties.find(row => row.label === '原所有者 UID')?.value, '0')
  assert.equal(fileProperties.find(row => row.label === '实际所有者 UID')?.value, '1000')
  assert.equal(fileProperties.find(row => row.label === '属性处理')?.value, '用户确认按临时文件实测属性替换')
  const legacy = { version: 1, outcome: 'unknown' }
  for (const action of ['ai.model.save', 'execution.completed', 'execution.failed', 'docker.restart.completed', 'terminal.open']) {
    assert.equal(auditOutcome(action, legacy), '')
    assert.equal(auditAction(action, legacy), auditAction(action))
    assert.equal(auditBusinessDetails({ ...item, action, detail: legacy }).some(row => row.label === '结果'), false)
  }
  assert.equal(auditOutcome('execution.cancelled', { ...legacy, change_kind: 'cancelled' }), '已取消')
  assert.equal(auditSummary({ outcome: 'failed', reason_code: 'operation_failed' }), '')
  const saveFailure = { outcome: 'failed', reason_code: 'save_unconfirmed' }
  assert.equal(auditOutcome('files.save_text.failed_or_interrupted', saveFailure), '失败')
  assert.equal(auditSummary(saveFailure, 'files.save_text.failed_or_interrupted'), '')
  assert.equal(auditOutcome('execution.unknown', legacy), '未知')
  assert.equal(auditOutcome('auth.login.failed', { ...legacy, reason_code: 'storage_error' }), '未知')
  assert.equal(auditOutcome('docker.restart.outcome_unknown', legacy), '未知')
  assert.equal(auditAction('execution.completed', { outcome: 'succeeded' }), '执行操作')
  assert.equal(auditAction('execution.failed', { outcome: 'failed' }), '执行操作')
  assert.equal(auditAction('terminal.open.requested', { outcome: 'requested' }), '打开 Agent 终端')
  assert.equal(auditBusinessDetails({ ...item, detail: { ...item.detail, updated_rows: '0', affected_known: true } }).find(row => row.label === '影响行数')?.value, '0')
  for (const [outcome, label] of [['commit_acknowledged', '已响应提交'], ['rollback_acknowledged', '已响应回滚']]) {
    const nativeTransaction = auditBusinessDetails({ ...item, detail: {
      version: 1, outcome: 'succeeded', updated_rows: '2', affected_known: false, transaction_outcome: outcome,
    } })
    assert.equal(nativeTransaction.find(row => row.label === '影响行数')?.value, undefined)
    assert.equal(nativeTransaction.find(row => row.label === '事务结果')?.value, label)
  }
  assert.equal(field('操作'), '修改 SSH 连接')
  assert.equal(field('说明'), '权限不足')
  assert.equal(auditResourceName(item.detail), '运维 SSH（生产服务器）')
  assert.equal(auditResourceType('unknown'), '未记录类型')
  assert.equal(auditResourceType('future_resource'), '')
  assert.equal(auditAction('user.preferences.update'), '保存用户偏好')
  assert.equal(auditAction('docker.logs.outcome_unknown'), '读取 Docker 容器日志（未知）')
  assert.equal(auditAction('rdp.space.detach'), '停止 RDP 个人空间重定向')
  assert.equal(auditAction('terminal.open'), '打开 Agent 终端（历史）')
  assert.equal(auditAction('files.remove.outcome_unknown'), '删除文件或目录（未知）')
  for (const action of ['future.internal.operation', 'constructor', '__proto__']) {
    assert.equal(auditAction(action), '其他操作')
  }
  assert.equal(auditAction('authz.denied'), '敏感操作权限检查')
  const permissionError = { outcome: 'unknown', change_kind: 'credential_management', reason_code: 'storage_error' }
  assert.equal(auditAction('authz.denied', permissionError), '管理凭据')
  assert.equal(auditOutcome('authz.denied', permissionError), '未知')
  assert.equal(auditSummary({ outcome: 'unknown', reason_code: 'cleanup_pending' }), '')
  assert.equal(auditAction('auth.factor.failed', { outcome: 'failed' }), '二次验证')
  assert.equal(auditAction('authz.denied', { ...item.detail, change_kind: 'credential_management' }), '管理凭据')
  assert.equal(auditSummary({ ...item.detail, reason_code: 'agent_updating' }), 'Agent 正在升级')
  assert.equal(auditSummary({ ...item.detail, reason_code: undefined, previous_resource_name: '旧名称' }), '旧名称 → 运维 SSH')
  assert.equal(auditSummary({ ...item.detail, reason_code: undefined, change_kind: 'credential_replaced' }), '旧运维密钥 → 新运维密钥')
  assert.equal(auditSummary({ version: 1, outcome: 'unknown', change_kind: 'password_reset' }), '')
  assert.equal(auditSummary({ version: 1, outcome: 'succeeded', change_kind: 'password_reset' }), '已撤销原有登录会话')
  console.log(`Audit coverage passed for ${optionCodes.actions.length} action codes and ${optionCodes.resource_types.length} resource types in ${auditLocales.join(', ')}. Presentation preserves snapshots, outcomes, and technical redaction.`)
} finally {
  await server.close()
}
