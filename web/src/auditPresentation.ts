import { locale, punctuation, tr } from '@/i18n'
import { auditLabel, auditMessage } from '@/i18n/auditLabels'

import type { AuditDetail, AuditLog } from '@/apis/audit'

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

export function auditOutcome(action: string, detail: AuditDetail) {
  if (detail.change_kind === 'cancelled') return tr('common.security.cancelled')
  if (missingOutcome(action, detail)) return ''
  return Object.prototype.hasOwnProperty.call(outcomes, detail.outcome) ? outcomes[detail.outcome] : ''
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
  if (!label) return auditMessage('unidentifiedAction')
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

export function auditSummary(detail: AuditDetail) {
  const reason = auditLabel('reasons', detail.reason_code ?? '')
  if (reason && detail.reason_code !== 'operation_failed') return reason
  if (detail.resource_type === 'mcp_grant' && detail.execution_label) return detail.execution_label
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
export function auditBusinessDetails(item: AuditLog) {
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
  add(resourceLabel, detail.resource_name)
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
  add(item.action.startsWith('mcp.') ? tr('audit.auditPresentation.mcpTool') : tr('audit.auditPresentation.guanLianExecute'), detail.execution_label)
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
  add(tr('audit.auditPresentation.result'), auditOutcome(item.action, detail))
  add(tr('audit.auditPresentation.description'), auditSummary(detail))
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
