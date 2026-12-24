import request from '@/utils/request'

export interface SSHLoginKey {
  id: string
  name: string
  algorithm: string
  fingerprint: string
  created_at: string
  last_used_at?: string
}

export const sshGatewayApi = {
  keys: (signal: AbortSignal) => request<{ items: SSHLoginKey[] }>({ url: '/api/ssh-gateway/keys', signal }),
  addKey: (name: string, publicKey: string, ticket?: string) =>
    request<SSHLoginKey>({ url: '/api/ssh-gateway/keys', method: 'POST', data: { name, public_key: publicKey, ticket } }),
  revokeKey: (id: string, ticket?: string) =>
    request<void>({ url: `/api/ssh-gateway/keys/${encodeURIComponent(id)}/revoke`, method: 'POST', data: { ticket } }),
}
