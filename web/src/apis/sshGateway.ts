import request from '@/utils/request'

export interface SSHLoginKey {
  id: string
  name: string
  algorithm: string
  fingerprint: string
  created_at: string
  last_used_at?: string
}

interface SSHHostIdentity {
  host_key: string
  fingerprint: string
}

export interface SSHServerConfig {
  enabled: boolean
  listen_ip: string
  listen_port: number
  public_host: string
  public_port: number
  public_key_auth: boolean
  keyboard_interactive: boolean
  allow_external_listen: boolean
  idle_minutes: number
  max_connections_per_user: number
  version: string
}

export interface SSHServerSettings extends SSHServerConfig, SSHHostIdentity {
  state: 'disabled' | 'listening' | 'pending' | 'error'
  error_code?: 'bind_failed' | 'key_unavailable' | 'unavailable'
}

export interface SSHProtection {
  version: string
  mode: 'off' | 'observe' | 'enforce'
  proxy_enabled: boolean
  trusted_proxies: string[]
  exemptions: string[]
  window_minutes: number
  max_failures: number
  ban_minutes: number
  max_ban_minutes: number
  repeat_days: number
  max_pending: number
}

export interface SSHBan {
  id: string
  ip: string
  peer_ip?: string
  kind: 'manual' | 'automatic' | 'observed'
  reason: string
  hits: number
  started_at: string
  expires_at?: string
  ended_at?: string
  end_reason?: 'expired' | 'released' | 'policy'
  actor?: string
}

export type SSHBanChange = { ip: string; minutes: number; reason?: string } | { ip: string; release_id: string }

export interface SSHCertificateConfig {
  enabled: boolean
  default_minutes: number
  max_minutes: number
  version: string
}

export interface SSHCertificateSettings extends SSHCertificateConfig {
  fingerprint: string
  public_key: string
}

export interface SSHCertificate {
  id: string
  serial: string
  login: string
  host_name: string
  transport: 'ssh' | 'agent'
  remote_user?: string
  client_name: string
  fingerprint: string
  issued_at: string
  expires_at: string
  status: 'active' | 'revoked' | 'expired'
}

export type GatewayPorts = 'no' | 'clientspecified'

export interface SSHTarget {
  host_id: string
  host_name: string
  host_number: string
  connection_number: string
  transport: 'agent' | 'ssh'
  connection_id?: string
  connection_name?: string
  remote_user?: string
  login: string
  exec_available: boolean
  sftp_available: boolean
  forward_available: boolean
  reverse_available: boolean
  gateway_ports?: GatewayPorts
  availability: 'online' | 'offline' | 'unknown' | 'unavailable'
}

export interface SSHListenerPolicy extends SSHTarget {
  transport: 'ssh'
  connection_id: string
  version: string
}

export interface SSHTargets extends SSHHostIdentity {
  allow_external_listen: boolean
  enabled: boolean
  public_host: string
  public_port: number
  items: SSHTarget[]
}

export interface SSHSession {
  id: string
  username: string
  source_ip: string
  method: 'publickey' | 'keyboard-interactive' | 'certificate'
  fingerprint?: string
  host_number?: string
  connection_number?: string
  host_name?: string
  remote_user?: string
  transport?: string
  connected_at: string
  listeners?: { address: string; port: number }[]
}

export const sshGatewayApi = {
  settings: (signal: AbortSignal) => request<SSHServerSettings>({ url: '/api/ssh-gateway/settings', signal }),
  saveSettings: (config: SSHServerConfig, ticket?: string) =>
    request<SSHServerSettings>({ url: '/api/ssh-gateway/settings', method: 'PUT', data: { ...config, ticket } }),
  rotateHostKey: (version: string, ticket?: string) =>
    request<SSHServerSettings>({ url: '/api/ssh-gateway/rotate-host-key', method: 'POST', data: { version, ticket } }),
  protection: (signal: AbortSignal) => request<SSHProtection>({ url: '/api/ssh-gateway/protection', signal }),
  saveProtection: (config: SSHProtection, ticket?: string) =>
    request<SSHProtection>({ url: '/api/ssh-gateway/protection', method: 'PUT', data: { ...config, ticket } }),
  bans: (signal: AbortSignal, history: boolean, page: number, page_size: number) =>
    request<{ total: number; items: SSHBan[] }>({
      url: '/api/ssh-gateway/protection/bans', params: { history, page, page_size }, signal,
    }),
  changeBan: (change: SSHBanChange, ticket?: string) =>
    request<void>({ url: '/api/ssh-gateway/protection/bans', method: 'POST', data: { ...change, ticket } }),
  certificateSettings: (signal: AbortSignal) =>
    request<SSHCertificateSettings>({ url: '/api/ssh-gateway/certificates/settings', signal }),
  saveCertificateSettings: (config: SSHCertificateConfig, ticket?: string) =>
    request<SSHCertificateSettings>({ url: '/api/ssh-gateway/certificates/settings', method: 'PUT', data: { ...config, ticket } }),
  rotateCA: (version: string, ticket?: string) =>
    request<SSHCertificateSettings>({ url: '/api/ssh-gateway/certificates/rotate', method: 'POST', data: { version, ticket } }),
  certificates: (signal: AbortSignal, cursor?: string) =>
    request<{ items: SSHCertificate[], next_cursor?: string | null }>({
      url: '/api/ssh-gateway/certificates', params: cursor ? { cursor } : undefined, signal,
    }),
  revokeCertificate: (id: string) =>
    request<void>({ url: `/api/ssh-gateway/certificates/${encodeURIComponent(id)}/revoke`, method: 'POST', data: {} }),
  targets: (signal: AbortSignal, host_id?: string) =>
    request<SSHTargets>({ url: '/api/ssh-gateway/targets', params: { host_id }, signal }),
  listenerPolicies: (signal: AbortSignal) =>
    request<{ items: SSHListenerPolicy[] }>({ url: '/api/ssh-gateway/remote-listeners/policies', signal }),
  saveListenerPolicy: (connection_id: string, version: string, gateway_ports: GatewayPorts | '', ticket?: string) =>
    request<void>({
      url: '/api/ssh-gateway/remote-listeners/policies', method: 'PUT', data: { connection_id, version, gateway_ports, ticket },
    }),
  sessions: (signal: AbortSignal, all: boolean) =>
    request<{ items: SSHSession[] }>({ url: '/api/ssh-gateway/sessions', params: all ? { all: true } : {}, signal }),
  disconnect: (id: string) =>
    request<void>({ url: `/api/ssh-gateway/sessions/${encodeURIComponent(id)}/disconnect`, method: 'POST', data: {} }),
  keys: (signal: AbortSignal) => request<{ items: SSHLoginKey[] }>({ url: '/api/ssh-gateway/keys', signal }),
  addKey: (name: string, publicKey: string, ticket?: string) =>
    request<SSHLoginKey>({ url: '/api/ssh-gateway/keys', method: 'POST', data: { name, public_key: publicKey, ticket } }),
  revokeKey: (id: string, ticket?: string) =>
    request<void>({ url: `/api/ssh-gateway/keys/${encodeURIComponent(id)}/revoke`, method: 'POST', data: { ticket } }),
}
