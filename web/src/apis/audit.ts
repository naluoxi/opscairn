import request from '@/utils/request'

export interface AuditRelatedResource {
  resource_type: 'asset' | 'user' | 'ssh_connection' | 'rdp_connection' | 'vnc_connection'
  resource_id: string
  resource_name: string
  change_kind: 'granted' | 'revoked' | 'updated'
  permissions?: Array<'visible' | 'agent_terminal' | 'ssh_terminal' | 'vnc_desktop' | 'rdp_desktop' | 'docker_view' | 'docker_logs' | 'docker_control' | 'execute_sql'>
  previous_permissions?: Array<'visible' | 'agent_terminal' | 'ssh_terminal' | 'vnc_desktop' | 'rdp_desktop' | 'docker_view' | 'docker_logs' | 'docker_control' | 'execute_sql'>
}

export interface AuditDetail {
  version: 1
  operation_id?: string
  outcome: 'requested' | 'dispatched' | 'succeeded' | 'failed' | 'denied' | 'unknown'
  resource_type?: string
  resource_name?: string
  resource_context?: string
  previous_resource_name?: string
  credential_name?: string
  previous_credential_name?: string
  connection_name?: string
  host_name?: string
  user_name?: string
  agent_name?: string
  execution_label?: string
  owner_uid?: number
  owner_gid?: number
  previous_owner_uid?: number
  previous_owner_gid?: number
  destination_path?: string
  mode?: string
  previous_mode?: string
  path?: string
  authentication_type?: string
  authentication_username?: string
  execution_id?: string
  transaction_id?: string
  updated_rows?: string
  affected_known?: boolean
  transaction_outcome?: string
  reason_code?: string
  actor_id?: string
  actor_type?: string
  credential_id?: string
  previous_credential_id?: string
  connection_id?: string
  connection_version?: string
  host_id?: string
  agent_id?: string
  token_id?: string
  expires_at?: string
  session_id?: string
  change_kind?: string
  workspace_identity?: string
  workspace_skip_requested?: boolean
  public_fingerprint?: string
  certificate_serial?: string
  certificate_kind?: string
  certificate_not_after?: string
  changed_fields?: string[]
  related_resources?: AuditRelatedResource[]
  context?: string
}

export interface AuditLog {
  id: string
  actor: string
  action: string
  target: string
  detail: AuditDetail
  created_at: string
}

export type AuditStatus = AuditDetail['outcome'] | 'cancelled' | 'closed' | 'partial' | 'expired' | 'committed' | 'rolled_back' | 'pending'

export interface AuditOperation extends AuditLog {
  event_count: number
  started_at: string
  duration_ms?: number
  status?: AuditStatus
}

export interface AuditFilters {
  start?: string
  end?: string
  actor?: string
  source?: string
  action?: string
  resource_type?: string
  resource_name?: string
}

interface AuditPage<T> {
  items: T[]
  page: number
  total: number
}

export interface AuditOptions {
  sources: Array<{ value: string }>
  actions: Array<{ value: string }>
  resource_types: Array<{ value: string }>
}

export const auditApi = {
  options: (signal?: AbortSignal) =>
    request<AuditOptions>({ url: '/api/audit-logs/options', params: { view: 'operations' }, signal }),
  list: (params: AuditFilters & { page: number; limit: number; snapshot?: string }, signal?: AbortSignal) =>
    request<AuditPage<AuditOperation> & { snapshot: string }>({ url: '/api/audit-logs', params, signal }),
  events: (id: string, snapshot: string, page: number, signal?: AbortSignal) =>
    request<AuditPage<AuditLog>>({ url: `/api/audit-logs/${encodeURIComponent(id)}/events`, params: { page, limit: 100, snapshot }, signal }),
}
