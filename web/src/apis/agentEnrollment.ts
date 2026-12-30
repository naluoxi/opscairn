import request from '@/utils/request'

interface AgentUpdate {
  version: string
  command_available: boolean
  macos_system_service?: boolean
  sha256?: string
}

export interface AgentUpdateTask {
  id: string
  status: 'queued' | 'waiting_idle' | 'downloading' | 'applying' | 'trial' | 'committing' | 'reconciling' | 'succeeded' | 'rolled_back' | 'failed' | 'cancelled'
  source: 'automatic' | 'manual'
  from_version: string
  to_version: string
  reason?: string
  received: number
  size: number
}

export function agentUpdateActive(task?: AgentUpdateTask): boolean {
  return !!task && !['succeeded', 'failed', 'cancelled', 'rolled_back'].includes(task.status)
}

export function agentUpdateLocked(task?: AgentUpdateTask): boolean {
  if (task?.status === 'queued' && task.reason === 'preparing_package') return false
  if (task?.source === 'automatic' && (task.status === 'queued' || task.status === 'waiting_idle')) return false
  return agentUpdateActive(task)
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
  retired_monitoring?: boolean
  agent_version?: string
  agent_os?: string
  agent_arch?: string
  auto_update_enabled?: boolean
  remote_update_state?: 'available' | 'disabled' | 'incompatible' | 'unsupported' | 'offline'
  update_task?: AgentUpdateTask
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
  authorities: Array<{ id: string; role: string; role_code?: 'active' | 'next' | 'previous'; not_after: string; fingerprint: string; serial: string }>
  agents: Array<{ agent_id: string; host_name: string; trusted: boolean; certificate_updated: boolean }>
  workspace?: {
    identity: string
    online: boolean
    can_skip: boolean
    trusted: boolean
    certificate_updated: boolean
    not_after?: string
  }
}

export type AuthorityAction = 'prepare' | 'cutover' | 'retire' | 'finalize'

export const agentEnrollmentApi = {
  status: (host: string) => request<AgentEnrollmentStatus>({ url: `/api/hosts/${host}/agent-enrollment` }),
  issue: (host: string, replace: boolean, replaceAgentId?: string, platform: AgentInstallPlatform = 'linux', disableRemoteUpdate = false) => request<InstallationCommand>({
    url: `/api/hosts/${host}/agent-enrollment`,
    method: 'POST',
    data: {
      replace, platform, page_origin: window.location.origin,
      ...(replaceAgentId ? { replace_agent_id: replaceAgentId } : {}),
      ...(disableRemoteUpdate ? { disable_remote_update: true } : {}),
    },
  }),
  updateCommand: (host: string, agentId: string, fromVersion: string, toVersion: string, force = false, disableRemoteUpdate = false) => request<AgentCommand>({
    url: `/api/hosts/${host}/agent-update-command`,
    method: 'POST',
    data: {
      agent_id: agentId, from_version: fromVersion, to_version: toVersion, page_origin: window.location.origin,
      ...(force ? { force } : {}),
      ...(disableRemoteUpdate ? { disable_remote_update: true } : {}),
    },
  }),
  autoUpdate: (host: string, enabled: boolean) => request<{ auto_update_enabled: boolean }>({
    url: `/api/hosts/${host}/agent-auto-update`,
    method: 'PUT',
    data: { enabled },
  }),
  updateNow: (host: string, agentId: string, fromVersion: string, toVersion: string, sha256: string) => request<AgentUpdateTask>({
    url: `/api/hosts/${host}/agent-updates`,
    method: 'POST',
    data: { agent_id: agentId, from_version: fromVersion, to_version: toVersion, sha256, confirm_interrupt: true },
  }),
  resolveUpdate: (host: string, agentId: string, taskId: string) => request<AgentUpdateTask>({
    url: `/api/hosts/${host}/agent-updates/${taskId}/resolve`,
    method: 'POST',
    data: { agent_id: agentId, confirm_unresolved: true },
  }),
  retire: (host: string, agentId: string, clearMonitoring = false) => request<{ host_id: string; agent_id: string; retired_at: string }>({
    url: `/api/hosts/${host}/agent-retirement`,
    method: 'POST',
    data: { agent_id: agentId, clear_monitoring: clearMonitoring || undefined },
  }),
  clearMonitoring: (host: string, agentId: string) => request({
    url: `/api/hosts/${host}/agent-monitoring-cleanup`,
    method: 'POST',
    data: { agent_id: agentId },
  }),
  authorities: () => request<AuthorityStatus>({ url: '/api/agent/ca' }),
  advance: (action: AuthorityAction, revision: string, skipOfflineWorkspace?: string) => request<void>({
    url: `/api/agent/ca/${action}`,
    method: 'POST',
    data: { revision, ...(skipOfflineWorkspace ? { skip_offline_workspace: skipOfflineWorkspace } : {}) },
  }),
}
