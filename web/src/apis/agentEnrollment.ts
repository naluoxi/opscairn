import request from '@/utils/request'

interface AgentUpdate {
  version: string
  command_available: boolean
  macos_system_service?: boolean
}

export interface AgentEnrollmentStatus {
  bound: boolean
  pending: boolean
  configured: boolean
  configuration_error?: string
  version: string
  platforms: string[]
  macos_architectures?: string[]
  windows_available?: boolean
  windows_architectures?: string[]
  agent_id: string
  retired_agent_id: string
  agent_version?: string
  agent_os?: string
  agent_arch?: string
  update?: AgentUpdate
  force_update?: AgentUpdate & { action: 'reinstall' | 'downgrade' }
}

export type AgentInstallPlatform = 'linux' | 'windows' | 'darwin'

export interface AgentCommand {
  command: string
  http_download?: boolean
}

export interface InstallationCommand extends AgentCommand {
  expires_at: string
}

export interface AuthorityStatus {
  revision: string
  phase: 'stable' | 'preparing' | 'transition' | 'retiring'
  expiry_warning: boolean
  authorities: Array<{ id: string; role: string; not_after: string; fingerprint: string; serial: string }>
  agents: Array<{ agent_id: string; host_name: string; trusted: boolean; certificate_updated: boolean }>
}

export type AuthorityAction = 'prepare' | 'cutover' | 'retire' | 'finalize'

export const agentEnrollmentApi = {
  status: (host: string) => request<AgentEnrollmentStatus>({ url: `/api/hosts/${host}/agent-enrollment` }),
  issue: (host: string, replace: boolean, replaceAgentId?: string, platform: AgentInstallPlatform = 'linux') => request<InstallationCommand>({
    url: `/api/hosts/${host}/agent-enrollment`,
    method: 'POST',
    data: { replace, platform, page_origin: window.location.origin, ...(replaceAgentId ? { replace_agent_id: replaceAgentId } : {}) },
  }),
  updateCommand: (host: string, agentId: string, fromVersion: string, toVersion: string, force = false) => request<AgentCommand>({
    url: `/api/hosts/${host}/agent-update-command`,
    method: 'POST',
    data: { agent_id: agentId, from_version: fromVersion, to_version: toVersion, page_origin: window.location.origin, ...(force ? { force } : {}) },
  }),
  retire: (host: string, agentId: string) => request<{ host_id: string; agent_id: string; retired_at: string }>({
    url: `/api/hosts/${host}/agent-retirement`,
    method: 'POST',
    data: { agent_id: agentId },
  }),
  authorities: () => request<AuthorityStatus>({ url: '/api/agent/ca' }),
  advance: (action: AuthorityAction, revision: string) => request<void>({ url: `/api/agent/ca/${action}`, method: 'POST', data: { revision } }),
}
