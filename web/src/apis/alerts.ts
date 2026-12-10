import request from '@/utils/request'

export type AlertKind = 'agent_data_timeout' | 'cpu' | 'memory' | 'root_disk' | 'smart_health' | 'smart_temperature' | 'smart_media_errors' | 'smart_reallocated' | 'smart_pending_sectors' | 'smart_uncorrectable' | 'smart_crc' | 'smart_life' | 'smart_spare' | 'smart_self_test'
export type AlertState = 'all' | 'active' | 'closed'

export interface AlertRule {
  kind: AlertKind
  version: string
  enabled: boolean
  threshold: number
  recovery_threshold: number
  hold_seconds: number
  updated_at?: string
  updated_by?: string | null
}

export interface HostAlertRule extends AlertRule {
  default_rule?: AlertRule
  inherited: boolean
  override_version: string
}

export interface AlertMaintenance {
  version: string
  active: boolean
  started_at: string | null
  ends_at: string | null
  ended_at: string | null
  started_by: string | null
  operator_name: string
  reason: string
}

export interface HostAlertSettings {
  host_id: string
  host_name: string
  rules: HostAlertRule[]
  maintenance: AlertMaintenance
}

export interface AlertEvent {
  device_id?: string
  exact_value?: string
  unit?: string
  id: string
  incident_id: string
  host_id: string
  host_name: string
  kind: AlertKind
  phase: 'firing' | 'recovered' | 'closed'
  incident_state: 'active' | 'recovered' | 'closed'
  notification_suppressed?: boolean
  maintenance_version?: string
  reason: 'maintenance_ended' | 'threshold_exceeded' | 'data_timeout' | 'recovered' | 'policy_changed' | 'source_changed' | 'source_removed'
  value: number | null
  threshold: number
  recovery_threshold: number
  hold_seconds: number
  sampled_at: string | null
  occurred_at: string
  rule_version: string
}

export interface AlertEventPage {
  items: AlertEvent[]
  next_before_id: string | null
}

export interface AlertWebhookConfig {
  enabled: boolean
  url: string
  has_secret: boolean
  version: string
  updated_at?: string | null
}

export interface AlertWebhookInput {
  enabled: boolean
  url: string
  version: string
  secret?: string
}

export interface AlertWebhookTest {
  status: 'delivered' | 'failed'
  code: string
  http_status?: number
}

export interface AlertDelivery {
  event_id: string
  config_version: string
  status: 'pending' | 'sending' | 'delivered' | 'failed' | 'cancelled'
  attempts: number
  code: string
  http_status?: number
  next_attempt_at?: string | null
  updated_at: string
  delivered_at?: string | null
}

export const alertsApi = {
  host: (id: string, signal?: AbortSignal) => request<HostAlertSettings>({ url: `/api/alerts/hosts/${id}`, signal }),
  saveHostRule: (id: string, rule: HostAlertRule) => request<HostAlertSettings>({
    url: `/api/alerts/hosts/${id}/rules/${rule.kind}`, method: 'PUT',
    data: { version: rule.override_version, inherited: rule.inherited, enabled: rule.enabled, threshold: rule.threshold,
      recovery_threshold: rule.recovery_threshold, hold_seconds: rule.hold_seconds },
  }),
  maintenance: (id: string, data: { version: string; ends_at: string; reason: string }) => request<HostAlertSettings>({
    url: `/api/alerts/hosts/${id}/maintenance`, method: 'PUT', data,
  }),
  endMaintenance: (id: string, version: string) => request<HostAlertSettings>({
    url: `/api/alerts/hosts/${id}/maintenance/end`, method: 'POST', data: { version },
  }),
  rules: (signal?: AbortSignal) => request<AlertRule[]>({ url: '/api/alerts/rules', signal }),
  saveRule: (rule: AlertRule) => request<AlertRule>({
    url: `/api/alerts/rules/${rule.kind}`,
    method: 'PUT',
    data: {
      version: rule.version,
      enabled: rule.enabled,
      threshold: rule.threshold,
      recovery_threshold: rule.recovery_threshold,
      hold_seconds: rule.hold_seconds,
    },
  }),
  events: (params: { kind?: string; device_id?: string; state: AlertState; host_id?: string; before_id?: string; limit?: number }, signal?: AbortSignal) =>
    request<AlertEventPage>({ url: '/api/alerts/events', params, signal }),
  activeHostIDs: (signal?: AbortSignal) => request<string[]>({ url: '/api/alerts/active-hosts', signal }),
  webhook: (signal?: AbortSignal) => request<AlertWebhookConfig>({ url: '/api/alerts/webhook', signal }),
  saveWebhook: (data: AlertWebhookInput) => request<AlertWebhookConfig>({
    url: '/api/alerts/webhook', method: 'PUT', data,
  }),
  testWebhook: (version: string) => request<AlertWebhookTest>({
    url: '/api/alerts/webhook/test', method: 'POST', data: { version },
  }),
  deliveries: (cursor?: string, signal?: AbortSignal) => request<{ items: AlertDelivery[]; next_cursor?: string }>({
    url: '/api/alerts/deliveries', params: { limit: 50, cursor }, signal,
  }),
}

export async function readAlertEvent(id: string, signal?: AbortSignal) {
  if (!/^[1-9]\d{0,18}$/.test(id)) return undefined
  const next = BigInt(id) + 1n
  const page = await alertsApi.events({ state: 'all', limit: 1, before_id: next.toString() }, signal)
  return page.items.find(event => event.id === id)
}
