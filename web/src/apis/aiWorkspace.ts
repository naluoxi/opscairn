import request from '@/utils/request'

export interface WorkspaceConfig {
  sparse?: boolean
  network?: WorkspaceNetwork
  cpu: number
  memory_mib: number
  disk_gib: number
  task_timeout_seconds: number
  max_concurrent: number
  total_disk_gib: number
  idle_minutes: number
  retention_days: number
}

export interface WorkspaceStatus {
  identity?: string
  registered: boolean
  online: boolean
  compatible: boolean
  version: string
  protocol: number
  last_seen_at?: string
  resources: {
    backend?: 'docker' | 'kubernetes'
    ready: boolean
    config_pending?: boolean
    cpu_percent: number
    memory_used_mib: number
    memory_total_mib: number
    disk_used_mib: number
    disk_total_mib: number
    running: number
    volumes: number
    reserved_gib: number
    active_tasks: number
  }
  config: WorkspaceConfig
  config_revision: string
  applied_revision?: string
  applied_config?: WorkspaceConfig
}

export interface WorkspaceRegistration {
  token: string
  expires_at: string
  grpc_port: number
  grpc_endpoint?: string
  panel_tag?: string
}

const url = '/api/settings/ai-workspace'
export const aiWorkspaceApi = {
  status: () => request<WorkspaceStatus>({ url }),
  register: () => request<WorkspaceRegistration>({ url: url + '/registration', method: 'POST' }),
  revoke: (identity: string) => request<void>({ url: url + '/revoke', method: 'POST', data: { identity } }),
  save: (config: WorkspaceConfig, revision: string) => request<WorkspaceStatus>({
    url, method: 'PUT', data: { ...config, config_revision: revision },
  }),
}

export interface WorkspaceNetwork {
  mode: 'open' | 'restricted' | 'offline'
  rules: { ip: string, protocol: 'tcp' | 'udp', ports: string, note?: string }[]
  variables: { name: string, value: string }[]
}
