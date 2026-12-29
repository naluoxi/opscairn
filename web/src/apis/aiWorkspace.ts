import request from '@/utils/request'

export interface WorkspaceConfig {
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
  registered: boolean
  online: boolean
  compatible: boolean
  version: string
  protocol: number
  last_seen_at?: string
  resources: {
    ready: boolean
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
}

export interface WorkspaceRegistration {
  token: string
  expires_at: string
  grpc_port: number
  panel_tag?: string
}

const url = '/api/settings/ai-workspace'
export const aiWorkspaceApi = {
  status: () => request<WorkspaceStatus>({ url }),
  register: () => request<WorkspaceRegistration>({ url: url + '/registration', method: 'POST' }),
  save: (data: WorkspaceConfig) => request<WorkspaceStatus>({ url, method: 'PUT', data }),
}
