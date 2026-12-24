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
  idle_minutes: number
  max_connections_per_user: number
  version: string
}

export interface SSHServerSettings extends SSHServerConfig, SSHHostIdentity {
  state: 'disabled' | 'listening' | 'pending' | 'error'
  error_code?: 'bind_failed' | 'key_unavailable' | 'unavailable'
}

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
  forward_available: boolean
  availability: 'online' | 'offline' | 'unknown' | 'unavailable'
}

export interface SSHTargets extends SSHHostIdentity {
  enabled: boolean
  public_host: string
  public_port: number
  items: SSHTarget[]
}

export interface SSHSession {
  id: string
  username: string
  source_ip: string
  method: 'publickey' | 'keyboard-interactive'
  fingerprint?: string
  host_number?: string
  connection_number?: string
  host_name?: string
  remote_user?: string
  transport?: string
  connected_at: string
}

export const sshGatewayApi = {
  settings: (signal: AbortSignal) => request<SSHServerSettings>({ url: '/api/ssh-gateway/settings', signal }),
  saveSettings: (config: SSHServerConfig, ticket?: string) =>
    request<SSHServerSettings>({ url: '/api/ssh-gateway/settings', method: 'PUT', data: { ...config, ticket } }),
  rotateHostKey: (version: string, ticket?: string) =>
    request<SSHServerSettings>({ url: '/api/ssh-gateway/rotate-host-key', method: 'POST', data: { version, ticket } }),
  targets: (signal: AbortSignal, host_id?: string) =>
    request<SSHTargets>({ url: '/api/ssh-gateway/targets', params: { host_id }, signal }),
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
