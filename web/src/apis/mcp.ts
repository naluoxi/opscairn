import request from '@/utils/request'
import type { ProxyInput, ProxyView } from '@/utils/outboundProxy'

export interface CIMDProxySettings {
  version: string
  proxy?: ProxyView
}

export interface MCPSettings {
  enabled: boolean
  origin: string
  version: string
  ready: boolean
}

export type MCPScope =
  | 'monitor' | 'shell' | 'files.read' | 'files.write'
  | 'database.read' | 'database.write' | 'memory' | 'web' | 'alerts' | 'ssh.certificates'

interface Client {
  client_id: string
  client_name: string
  registration: 'dcr' | 'cimd'
  scopes: MCPScope[]
  expires_at: string
}

export interface ConsentRequest extends Client {
  user_id: string
  redirect_uri: string
  max_grant_expiry: string
}

export interface GrantAccess {
  scopes: MCPScope[]
  all_resources: boolean
  host_ids: string[]
  database_ids: string[]
}

type ConsentDecision = { allow: false } | ({ allow: true; expires_at: string } & GrantAccess)

export interface AuthorizedApp extends Client, GrantAccess {
  id: string
  created_at: string
  last_used_at: string | null
}

export interface AuthorizedApps {
  items: AuthorizedApp[]
  origin: string
  ready: boolean
}

export const mcpApi = {
  cimdProxy: () => request<CIMDProxySettings>({ url: '/api/settings/mcp/cimd-proxy' }),
  saveCIMDProxy: (data: { version: string; proxy: ProxyInput }) =>
    request<CIMDProxySettings>({ url: '/api/settings/mcp/cimd-proxy', method: 'PUT', data }),
  settings: () => request<MCPSettings>({ url: '/api/settings/mcp' }),
  save: (data: Omit<MCPSettings, 'ready'>) =>
    request<MCPSettings>({ url: '/api/settings/mcp', method: 'PUT', data }),
  consent: (request_id: string, signal: AbortSignal) =>
    request<ConsentRequest>({ url: '/api/oauth/consent', params: { request_id }, signal }),
  decide: (request_id: string, decision: ConsentDecision) =>
    request<{ redirect_uri: string }>({ url: '/api/oauth/consent', method: 'POST', data: { request_id, ...decision } }),
  grants: (signal: AbortSignal) => request<AuthorizedApps>({ url: '/api/oauth/grants', signal }),
  revoke: (id: string) => request<void>({ url: `/api/oauth/grants/${encodeURIComponent(id)}`, method: 'DELETE' }),
}
