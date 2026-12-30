import { canonicalToolName, toolAction } from '@/ai/activity'
import { locale, punctuation, tr } from '@/i18n'
import { auditLabel, auditMessage } from '@/i18n/auditLabels'
import { sshFailureLabel, validSSHSource } from '@/utils/sshServer'

import type { AuditDetail, AuditLog, AuditStatus } from '@/apis/audit'

const outcomes: Record<AuditDetail['outcome'], string> = {
  get requested() { return tr('audit.auditPresentation.yiRequest') },
  get dispatched() { return tr('audit.auditPresentation.yiPaiFa') },
  get succeeded() { return tr('audit.auditPresentation.success') },
  get failed() { return tr('audit.auditPresentation.failed') },
  get denied() { return tr('audit.auditPresentation.yiJuJue') },
  get unknown() { return tr('common.status.unknown') },
}

// Historical backend audit contexts are raw persisted values, independent of UI labels.
const legacyAssetContext = '所属资产'
const legacyUserGrantContext = '用户授权'

// Older writers supplied only an action and optional context. Keep that
// action intact without inventing an outcome from the text or phase.
function missingOutcome(action: string, detail: AuditDetail) {
  if (detail.outcome !== 'unknown' || detail.reason_code || detail.transaction_outcome) return false
  if (action.endsWith('.unknown') || action.endsWith('.outcome_unknown')) return false
  if (action.startsWith('docker.')) return action.endsWith('.completed') || action.endsWith('.requested')
  // These events describe session teardown, with no remote result receipt.
  if (['terminal.open', 'terminal.close', 'ssh.terminal.close', 'gateway.close'].includes(action)) return true
  return !detail.actor_type && !detail.resource_type
}

export function auditOutcome(action: string, detail: AuditDetail, status?: AuditStatus) {
  switch (status) {
    case 'cancelled': return tr('common.security.cancelled')
    case 'closed': return tr('audit.auditLogView.closed')
    case 'partial': return tr('audit.auditLogView.partial')
    case 'expired': return tr('audit.auditLogView.expired')
    case 'committed': return tr('audit.auditPresentation.yiSubmit')
    case 'rolled_back': return tr('audit.auditPresentation.yiHuiGun')
    case 'pending': return tr('audit.auditLogView.pending')
  }
  if (detail.change_kind === 'cancelled') return tr('common.security.cancelled')
  const outcome = status ?? detail.outcome
  if (outcome === 'unknown' && missingOutcome(action, detail)) return ''
  return Object.prototype.hasOwnProperty.call(outcomes, outcome) ? outcomes[outcome] : ''
}

export function auditDuration(ms?: number) {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return ''
  if (ms < 1000) return `${ms} ms`
  if (ms < 60_000) return `${(ms / 1000).toLocaleString(locale.value, { maximumFractionDigits: 3 })} s`
  const pad = (value: number) => String(Math.floor(value) % 60).padStart(2, '0')
  const hours = Math.floor(ms / 3_600_000)
  return `${hours ? hours + ':' : ''}${pad(ms / 60_000)}:${pad(ms / 1000)}`
}

export function auditActor(item: AuditLog) {
  if (item.detail.actor_type === 'cli') return tr('audit.auditPresentation.benJiMingLingXing')
  if (item.detail.actor_type === 'system') return tr('audit.auditPresentation.system')
  if (item.detail.actor_type === 'agent') return item.detail.agent_name ? tr('audit.auditPresentation.shangDeAgent', { agentName: item.detail.agent_name }) : 'Agent'
  if (item.detail.actor_type === 'unknown') return item.actor ? tr('audit.auditPresentation.weiRenZheng', { actor: item.actor }) : tr('audit.auditPresentation.weiRenZhengFangWen')
  return item.actor || '—'
}

// Reuse neutral action names when a phase has a different code from the operation.
const permissionActions = new Map([
  ['asset_removal', 'asset.remove'],
  ['user_removal', 'user.remove'],
  ['password_reset', 'user.password.reset'],
  ['agent_monitoring_cleanup', 'agent.monitoring_cleanup'],
  ['agent_retirement', 'agent.retired'],
])

const operationActions = new Map([
  ['agent.enrollment_token', 'agent.enrollment_token.issued'],
  ['agent.enrollment_token.issue', 'agent.enrollment_token.issued'],
  ['agent.retirement', 'agent.retired'],
  ['database.transaction.commit', 'database.transaction.committed'],
  ['database.transaction.rollback', 'database.transaction.rolled_back'],
  ['pki.client_certificate', 'pki.client_certificate.issued'],
  ['pki.client_certificate.renewal_failed', 'pki.client_certificate.renewed'],
])

export function auditAction(code: string, detail?: AuditDetail) {
  if (code === 'agent.auto_update') {
    if (detail?.change_kind === 'enabled') return auditMessage('enableAgentUpdates')
    if (detail?.change_kind === 'disabled') return auditMessage('disableAgentUpdates')
  }
  if (code === 'agent.update') {
    if (detail?.change_kind === 'automatic') return auditMessage('automaticAgentUpdate')
    if (detail?.change_kind === 'manual') return auditMessage('manualAgentUpdate')
    if (detail?.change_kind === 'resolved') return auditMessage('resolveAgentUpdate')
  }
  const label = auditLabel('actions', code)
  if (!label) {
    // Grouped actions have no phase suffix. Some families already use a
    // neutral result label in the original event catalogue.
    return auditLabel('operations', code) ?? auditLabel('actions', code + '.result')
      ?? auditLabel('actions', code + '.completed') ?? auditMessage('unidentifiedAction')
  }
  // The filter needs distinct phases. Rows already have a result column.
  if (!detail || missingOutcome(code, detail)) return label
  if (code === 'authz.denied') {
    // A failed permission lookup also uses this code. Only the outcome says whether access was denied.
    if (detail.change_kind === 'database_management' && detail.resource_type === 'user') {
      return auditLabel('actions', 'database.grants.replace') ?? label
    }
    const action = permissionActions.get(detail.change_kind ?? '')
    return (action ? auditLabel('actions', action) : auditLabel('operations', 'authz.' + detail.change_kind)) ?? label
  }
  const operation = code.replace(/(?:\.(?:requested|dispatched|completed|succeeded|failed|failed_or_interrupted|denied|unknown|outcome_unknown|cancelled)|_requested)$/, '')
  const base = auditLabel('operations', operation)
  if (base) return base
  if (operation === 'pki.ca') return auditLabel('operations', 'authz.ca_management') ?? label
  const action = operationActions.get(operation)
  if (action) return auditLabel('actions', action) ?? label
  if (operation !== code) {
    return auditLabel('actions', operation) ?? auditLabel('actions', operation + '.result')
      ?? auditLabel('actions', operation + '.completed') ?? label
  }
  return label
}

export function auditResourceType(code?: string) {
  return auditLabel('resources', code ?? '') ?? ''
}

export function auditResourceName(detail: AuditDetail) {
  const name = detail.resource_name
  if (!name) return ''
  return detail.resource_context
    ? auditMessage('resourceWithContext', { name, context: detail.resource_context })
    : name
}

// Tool events use execution_label for the protocol name. Other events
// (e.g. Agent upgrades) can use the same field for a human-readable reason.
function auditToolName(detail: AuditDetail, action?: string) {
  if (!detail.execution_label) return
  if (action ? !/^(ai|mcp)\.tool(\.(start|finish))?$/.test(action) : detail.resource_type !== 'mcp_grant') return

  const name = canonicalToolName(detail.execution_label)
  // Use explicit operation labels when the shorter chat title needs context.
  switch (name) {
    case 'execute_shell': return tr('settings.mcp.shell')
    case 'read_file': return tr('settings.mcp.filesRead')
    case 'edit_file': return tr('audit.tools.editHostFile')
    case 'get_execution_output': return tr('audit.tools.executionOutput')
    case 'get_execution_status': return tr('audit.tools.executionStatus')
    case 'asset_request_private_input': return tr('audit.tools.requestPrivateInput')
    case 'asset_smart_read': return tr('audit.tools.smartRead')
    case 'asset_smart_history': return tr('audit.tools.smartHistory')
    case 'ssh_issue_certificate': return auditLabel('actions', 'ssh_gateway.certificate.issue')
    case 'ssh_revoke_certificate': return auditLabel('actions', 'ssh_gateway.certificate.revoke')
    case 'ssh_list_certificates': return tr('audit.tools.listSSHCertificates')
  }
  const entry = toolAction(name)
  return entry ? tr(entry[0]) : tr('ai.aiActivity.unknownTool')
}

// Only the gateway's fixed prefix describes a connection. A later command or
// file name may contain arbitrary text, including more source= or tcp_peer=.
function gatewayContext(action?: string, context?: string) {
  if (!context || !action?.startsWith('ssh_gateway.')) return
  if (action.startsWith('ssh_gateway.ban.')) {
    const ban = /^source=(\S+) kind=(automatic|observed|manual) hits=(\d{1,19})(?: tcp_peer=(\S+))?(?: end=(expired|released|policy))?(?: reason=(\w+))?$/.exec(context)
    if (!ban) return
    const [, source, kind, hits, peer, ended, failure] = ban
    if (!validSSHSource(source) || (peer && !validSSHSource(peer))) return
    return { source, peer, observed: kind === 'observed', hits: ended && hits, failure }
  }
  const origin = /^source=(\S+) tcp_peer=(\S+)(?: |$)/.exec(context)
  if (!origin || !validSSHSource(origin[1]) || !validSSHSource(origin[2])) return
  const failure = action === 'ssh_gateway.login' && /^failure=(\w+)$/.exec(context.slice(origin[0].length))?.[1]
  return { source: origin[1], peer: origin[2], failure }
}

export function auditSummary(detail: AuditDetail, action?: string) {
  const gateway = gatewayContext(action, detail.context)
  if (gateway?.hits) return tr(gateway.observed ? 'settings.sshProtection.wouldBlock' : 'settings.sshProtection.hits', { count: gateway.hits })
  const failure = gateway?.failure && sshFailureLabel(gateway.failure)
  if (failure) return tr(failure)
  if (action === 'files.transfer' || action === 'files.transfer.result') {
    const counts = /^completed=(\d+) total=(\d+) skipped=(\d+)$/.exec(detail.context ?? '')
    if (counts) return tr('audit.auditLogView.transferProgress', { completed: counts[1], total: counts[2], skipped: counts[3] })
  }
  const reason = auditLabel('reasons', detail.reason_code ?? '')
  if (action?.startsWith('pki.ca.')) {
    if (detail.change_kind === 'offline_workspace_skipped') return tr('audit.auditPresentation.workspaceSkipped')
    if (detail.workspace_skip_requested) {
      const requested = tr('audit.auditPresentation.workspaceSkipRequested')
      return reason ? punctuation.value.withParentheses(requested, reason) : requested
    }
  }
  if (reason && detail.reason_code !== 'operation_failed') return reason
  const tool = auditToolName(detail, action)
  if (tool) return tool
  if (detail.change_kind === 'credential_replaced') {
    return detail.previous_credential_name && detail.credential_name
      ? auditMessage('nameChanged', { previous: detail.previous_credential_name, current: detail.credential_name })
      : auditMessage('credentialReferenceChanged')
  }
  if (detail.previous_resource_name && detail.resource_name && detail.previous_resource_name !== detail.resource_name) {
    return auditMessage('nameChanged', { previous: detail.previous_resource_name, current: detail.resource_name })
  }
  if (detail.outcome === 'succeeded' && ['password_reset', 'password_changed'].includes(detail.change_kind ?? '')) {
    return auditMessage('sessionsRevoked')
  }
  return ''
}

// Business details use names captured when the event was written. Stable IDs
// remain in technical details; never resolve a current name for a past event.
export function auditBusinessDetails(item: AuditLog & { status?: AuditStatus }) {
  const detail = item.detail
  const rows: Array<{ label: string; value: string; key?: string }> = [
    { label: tr('audit.auditPresentation.actions'), value: auditAction(item.action, detail) },
  ]
  const add = (label: string, value?: string) => {
    if (value) rows.push({ label, value })
  }
  if (detail.resource_type !== 'unknown') add(tr('audit.auditPresentation.ziYuanType'), auditResourceType(detail.resource_type))
  const resourceLabel = detail.resource_type === 'agent' ? tr('audit.auditPresentation.agentSuoShuAsset')
    : detail.resource_type === 'mcp_grant' ? tr('audit.auditPresentation.mcpClient') : tr('audit.auditPresentation.ziYuanName')
  const gateway = gatewayContext(item.action, detail.context)
  if (!gateway || detail.resource_name !== gateway.source) add(resourceLabel, detail.resource_name)
  if (gateway) {
    add(tr('settings.sshProtection.clientIP'), gateway.source)
    add(tr('settings.sshProtection.tcpPeer'), gateway.peer)
  }
  if (detail.resource_context !== detail.host_name && detail.resource_context !== detail.connection_name
    && detail.resource_context !== detail.authentication_username && detail.resource_context !== legacyAssetContext) {
    const contextLabel = item.action === 'monitor.host_rule.update' ? tr('audit.auditPresentation.alertType') : detail.resource_context === legacyUserGrantContext ? tr('audit.auditPresentation.actionFanWei') : detail.resource_type === 'database_connection' ? tr('audit.auditPresentation.connectionShangXiaWen')
      : detail.resource_type === 'asset' ? tr('audit.auditPresentation.assetAddress') : detail.resource_type === 'user' ? tr('audit.auditPresentation.actionFanWei') : tr('audit.auditPresentation.guanLianInformation')
    add(contextLabel, detail.resource_context)
  }
  if (item.action.startsWith('monitor.maintenance.')) add(tr('audit.auditPresentation.weiHuYuanYin'), detail.context)
  add(tr('audit.auditPresentation.yuanZiYuanName'), detail.previous_resource_name)
  const unnamedCredential = detail.authentication_type === 'database_password' ? tr('audit.auditPresentation.databaseMiMa') : ''
  if (detail.previous_credential_id || detail.previous_credential_name) {
    add(tr('audit.auditPresentation.yuanPingJu'), detail.previous_credential_name || unnamedCredential)
  }
  if ((detail.credential_id || detail.credential_name) && detail.resource_type !== 'credential') {
    add(detail.previous_credential_id ? tr('audit.auditPresentation.xinPingJu') : tr('audit.auditPresentation.shiYongPingJu'), detail.credential_name || unnamedCredential)
  }
  if (detail.connection_id && !['ssh_connection', 'database_connection'].includes(detail.resource_type ?? '')) {
    const connectionType = detail.authentication_type?.startsWith('ssh_') ? tr('audit.auditPresentation.guanLianSshConnection')
      : detail.authentication_type === 'database_password' ? tr('audit.auditPresentation.guanLianDatabaseConnection') : tr('audit.auditPresentation.guanLianConnection')
    add(connectionType, detail.connection_name)
  }
  if ((detail.agent_id || detail.agent_name) && detail.resource_type !== 'agent') {
    add(tr('audit.auditPresentation.agentSuoShuAsset'), detail.agent_name || detail.host_name
      || (detail.resource_type === 'asset' ? detail.resource_name : ''))
  } else if (detail.host_id && !['asset', 'agent'].includes(detail.resource_type ?? '')) {
    add(tr('audit.auditPresentation.suoShuAsset'), detail.host_name)
  }
  if (detail.user_name && detail.resource_type !== 'user') add(tr('audit.auditPresentation.guanLianUser'), detail.user_name)
  const tool = auditToolName(detail, item.action)
  if (tool) add(item.action.startsWith('mcp.') ? tr('audit.auditPresentation.mcpTool') : tr('audit.auditPresentation.aiTool'), tool)
  else add(tr('audit.auditPresentation.guanLianExecute'), detail.execution_label)
  detail.related_resources?.forEach((resource, index) => {
    const permissionLabels: Record<string, string> = {
      visible: resource.resource_type === 'asset' ? tr('audit.auditPresentation.viewAsset')
        : detail.resource_type === 'database_connection' ? tr('audit.auditPresentation.chaKanDatabase') : tr('audit.auditPresentation.chaKanZiYuan'),
      agent_terminal: tr('audit.auditPresentation.agentTerminal'),
      ssh_terminal: tr('audit.auditPresentation.sshTerminal'),
      vnc_desktop: tr('audit.auditPresentation.vncZhuoMian'),
      rdp_desktop: tr('audit.auditPresentation.rdpZhuoMian'),
      docker_view: tr('audit.auditPresentation.dockerChaKan'),
      docker_logs: tr('audit.auditPresentation.dockerRiZhi'),
      docker_control: tr('audit.auditPresentation.dockerKongZhi'),
      execute_sql: tr('audit.auditPresentation.executeSql'),
    }
    const describe = (permissions: string[] | undefined) => permissions
      ? permissions.map((permission) => permissionLabels[permission]).filter(Boolean).join(punctuation.value.list) || tr('audit.auditPresentation.wuPermission')
      : tr('audit.auditPresentation.weiJiLuPermission')
    const change = resource.change_kind === 'granted' ? tr('audit.auditPresentation.shouYu', { describe: describe(resource.permissions) })
      : resource.change_kind === 'revoked' ? tr('audit.auditPresentation.cheXiao', { describe: describe(resource.previous_permissions) })
        : tr('audit.auditPresentation.permissionYouDiaoZhengWei', { describe: describe(resource.previous_permissions), describe2: describe(resource.permissions) })
    rows.push({
      key: `related-${index}`,
      label: resource.resource_type === 'asset' ? tr('audit.auditPresentation.guanLianAsset')
        : resource.resource_type === 'ssh_connection' ? tr('audit.auditPresentation.guanLianSshConnection')
        : resource.resource_type === 'rdp_connection' ? tr('audit.auditPresentation.rdpZhuoMian')
          : resource.resource_type === 'vnc_connection' ? tr('audit.auditPresentation.vncZhuoMian') : tr('audit.auditPresentation.guanLianUser'),
      value: [resource.resource_name, change].filter(Boolean).join('\n'),
    })
  })
  add(tr('audit.auditPresentation.result'), auditOutcome(item.action, detail, item.status))
  const summary = auditSummary(detail, item.action)
  if (summary !== tool) add(tr('audit.auditPresentation.description'), summary)
  add(tr('audit.auditPresentation.fileLuJing'), detail.path)
  add(tr('audit.auditPresentation.xinLuJing'), detail.destination_path)
  add(tr('audit.auditPresentation.yuanSuoYouZheUid'), detail.previous_owner_uid?.toString())
  add(tr('audit.auditPresentation.yuanUserZuGid'), detail.previous_owner_gid?.toString())
  add(item.action === 'files.upload_properties.requested' ? tr('audit.auditPresentation.niYongSuoYouZheUid') : tr('audit.auditPresentation.shiJiSuoYouZheUid'), detail.owner_uid?.toString())
  add(item.action === 'files.upload_properties.requested' ? tr('audit.auditPresentation.niYongUserZuGid') : tr('audit.auditPresentation.shiJiUserZuGid'), detail.owner_gid?.toString())
  if (detail.change_kind === 'file_properties_confirmed') add(tr('audit.auditPresentation.shuXingChuLi'), tr('audit.auditPresentation.userConfirmAnLinShiFileXingTiHuan'))
  add(tr('audit.auditPresentation.yuanPermission'), detail.previous_mode)
  add(tr('audit.auditPresentation.xinPermission'), detail.mode)
  const authTypes: Record<string, string> = {
    ssh_password: tr('audit.auditPresentation.sshMiMa'),
    ssh_private_key: tr('audit.auditPresentation.sshSiYao'),
    database_password: tr('audit.auditPresentation.databaseMiMa'),
    agent_identity: tr('audit.auditPresentation.agentShenFen'),
  }
  add(tr('audit.auditPresentation.renZhengFangShi'), authTypes[detail.authentication_type ?? ''])
  add(tr('audit.auditPresentation.muBiaoZhangHao'), detail.authentication_username)
  if (detail.affected_known !== false) add(tr('audit.auditPresentation.yingXiangXingShu'), detail.updated_rows)
  const transactionOutcomes: Record<string, string> = {
    committed: tr('audit.auditPresentation.yiSubmit'),
    rolled_back: tr('audit.auditPresentation.yiHuiGun'),
    commit_acknowledged: tr('audit.auditPresentation.yiXiangYingSubmit'),
    rollback_acknowledged: tr('audit.auditPresentation.yiXiangYingHuiGun'),
    unknown: tr('common.status.unknown'),
  }
  add(tr('audit.auditPresentation.shiWuResult'), transactionOutcomes[detail.transaction_outcome ?? ''])
  const certKinds: Record<string, string> = { client: tr('audit.auditPresentation.keHuDuanZhengShu'), server: tr('audit.auditPresentation.kongZhiDuanZhengShu'), ca: tr('audit.auditPresentation.caZhengShu') }
  add(tr('audit.auditPresentation.zhengShuYongTu'), certKinds[detail.certificate_kind ?? ''])
  if (detail.expires_at) add(tr('audit.auditPresentation.daoQiTime'), new Date(detail.expires_at).toLocaleString(locale.value, { hour12: false }))
  if (detail.certificate_not_after) add(tr('audit.auditPresentation.zhengShuDaoQi'), new Date(detail.certificate_not_after).toLocaleString(locale.value, { hour12: false }))
  return rows
}
