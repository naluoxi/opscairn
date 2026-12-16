import assert from 'node:assert/strict'
import { auditCodeOptions, auditLabelPack, auditLocales } from './audit-code-fixture.mjs'
import { createSSRTestServer } from './ssr-test-server.mjs'

const optionCodes = await auditCodeOptions()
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
  const { auditAction, auditActor, auditBusinessDetails, auditOutcome, auditResourceName, auditResourceType, auditSummary } = await server.ssrLoadModule('/src/auditPresentation.ts')
  const { applyAccountLocale, languageOptions } = await server.ssrLoadModule('/src/i18n/index.ts')
  const { auditLabel } = await server.ssrLoadModule('/src/i18n/auditLabels.ts')
  assert.deepEqual(languageOptions.map(({ value }) => value).sort(), [...auditLocales].sort())
  for (const [locale, pack] of packs) {
    applyAccountLocale(locale)
    for (const [group, labels] of Object.entries(pack)) {
      for (const [code, label] of Object.entries(labels)) {
        assert.equal(auditLabel(group, code), label, `${locale}: ${group}.${code}`)
      }
    }
    assert.equal(auditAction('fixture.future.operation'), pack.messages.unidentifiedAction, locale)
    assert.equal(auditAction('terminal.open'), pack.actions['terminal.open'], locale)
    assert.equal(auditAction('agent.update', { change_kind: 'automatic' }), pack.messages.automaticAgentUpdate, locale)
    assert.equal(auditAction('agent.update', { change_kind: 'manual' }), pack.messages.manualAgentUpdate, locale)
    assert.equal(auditAction('agent.update', { change_kind: 'resolved' }), pack.messages.resolveAgentUpdate, locale)
    assert.equal(auditAction('agent.auto_update', { change_kind: 'enabled' }), pack.messages.enableAgentUpdates, locale)
    assert.equal(auditAction('agent.auto_update', { change_kind: 'disabled' }), pack.messages.disableAgentUpdates, locale)
    assert.equal(auditAction('authz.denied', { change_kind: 'password_reset' }), pack.messages.deniedPasswordReset, locale)
  }
  applyAccountLocale('zh-CN')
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
  assert.equal(missing.find((row) => row.label === '资源名称')?.value, '未记录名称')
  assert.equal(missing.find((row) => row.label === '使用凭据')?.value, '未记录名称')
  assert.equal(JSON.stringify(missing).includes('secret-identifier'), false)
  assert.equal(auditActor({ ...item, actor: 'local-cli', detail: { ...item.detail, actor_type: 'cli' } }), '本机命令行')
  assert.equal(auditActor({ ...item, actor: 'claimed-user', detail: { ...item.detail, actor_type: 'unknown' } }), 'claimed-user（未认证）')
  const database = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'succeeded', resource_type: 'database_connection', resource_name: '账务主库', credential_id: '6002', previous_credential_id: '6001', authentication_type: 'database_password', authentication_username: 'report_user', connection_id: '7001', connection_name: '账务主库' } })
  assert.equal(database.find((row) => row.label === '原凭据')?.value, '数据库密码（未单独命名）')
  assert.equal(database.find((row) => row.label === '新凭据')?.value, '数据库密码（未单独命名）')
  assert.equal(database.find((row) => row.label === '目标账号')?.value, 'report_user')
  assert.equal(database.find((row) => row.label === '资源名称')?.value, '账务主库')
  const agent = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'succeeded', agent_id: 'agent-opaque-id' } })
  assert.equal(agent.find((row) => row.label === 'Agent 所属资产')?.value, '未记录名称')
  assert.equal(JSON.stringify(agent).includes('agent-opaque-id'), false)
  const execution = auditBusinessDetails({ ...item, detail: { version: 1, outcome: 'succeeded', resource_type: 'database_connection', execution_id: 'execution-opaque-id' } })
  assert.equal(execution.find((row) => row.label === '关联执行')?.value, '数据库 SQL 执行（未记录名称）')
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
  assert.equal(auditOutcome('unknown'), '结果未知')
  for (const [outcome, label] of [['commit_acknowledged', '已响应提交'], ['rollback_acknowledged', '已响应回滚']]) {
    const nativeTransaction = auditBusinessDetails({ ...item, detail: {
      version: 1, outcome: 'succeeded', updated_rows: '2', affected_known: false, transaction_outcome: outcome,
    } })
    assert.equal(nativeTransaction.find(row => row.label === '影响行数')?.value, '未知')
    assert.equal(nativeTransaction.find(row => row.label === '事务结果')?.value, label)
  }
  assert.equal(field('操作'), '修改 SSH 连接')
  assert.equal(field('说明'), '权限不足')
  assert.equal(auditResourceName(item.detail), '运维 SSH（生产服务器）')
  assert.equal(auditResourceType('unknown'), '未记录类型')
  assert.equal(auditResourceType('future_resource'), '未识别资源')
  assert.equal(auditAction('user.preferences.update'), '保存用户偏好')
  assert.equal(auditAction('docker.logs.outcome_unknown'), '读取 Docker 容器日志结果未知')
  assert.equal(auditAction('rdp.space.detach'), '停止 RDP 个人空间重定向')
  assert.equal(auditAction('terminal.open'), '打开 Agent 终端（历史）')
  assert.equal(auditAction('files.remove.outcome_unknown'), '删除结果未确认')
  for (const action of ['future.internal.operation', 'constructor', '__proto__']) {
    assert.equal(auditAction(action), '未识别操作')
  }
  assert.equal(auditAction('authz.denied'), '拒绝敏感操作')
  assert.equal(auditAction('authz.denied', { ...item.detail, change_kind: 'credential_management' }), '拒绝管理凭据')
  assert.equal(auditSummary({ ...item.detail, reason_code: 'agent_updating' }), 'Agent 正在升级')
  assert.equal(auditSummary({ ...item.detail, reason_code: undefined, previous_resource_name: '旧名称' }), '旧名称 → 运维 SSH')
  assert.equal(auditSummary({ ...item.detail, reason_code: undefined, change_kind: 'credential_replaced' }), '旧运维密钥 → 新运维密钥')
  assert.equal(auditSummary({ version: 1, outcome: 'unknown', change_kind: 'password_reset' }), '')
  assert.equal(auditSummary({ version: 1, outcome: 'succeeded', change_kind: 'password_reset' }), '已撤销原有登录会话')
  console.log(`Audit coverage passed for ${optionCodes.actions.length} action codes and ${optionCodes.resource_types.length} resource types in ${auditLocales.join(', ')}. Presentation preserves snapshots, outcomes, and technical redaction.`)
} finally {
  await server.close()
}
