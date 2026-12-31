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

export interface WorkspaceVolume {
  conversation_id: string
  title: string
  username: string
  owned: boolean
  archived: boolean
  instance: string
  revision: string
  gib: number
  allocated?: number
  sparse: boolean
  pinned: boolean
  running: boolean
  active: number
  deleting: boolean
  last_used: string
  expires?: string
}
export interface WorkspaceEntry {
  name: string
  directory: boolean
  file: boolean
  size: number
  modified: number
}
export type VolumeAction = 'pin' | 'unpin' | 'release' | 'remove' | 'remove_pinned'
const volumes = url + '/volumes'
const ownerUrl = (id: string) => `/api/ai/conversations/${encodeURIComponent(id)}/workspace`

function fileRequest<T>(v: WorkspaceVolume, action: string, path: string, signal: AbortSignal, after?: string) {
  const download = action === 'download'
  return request<T>({
    url: ownerUrl(v.conversation_id), method: 'POST', signal, timeout: download ? 3600000 : 245000,
    data: { instance: v.instance, path, action, after }, responseType: download ? 'blob' : 'json',
  })
}

export const workspaceVolumes = {
  list: (chat?: string, signal?: AbortSignal) =>
    request<WorkspaceVolume[]>({ url: chat ? ownerUrl(chat) : volumes, signal }),
  apply: (v: WorkspaceVolume, action: VolumeAction, admin: boolean) =>
    request<void>({ url: admin ? volumes + '/' + v.conversation_id : ownerUrl(v.conversation_id),
      method: 'POST', timeout: 245000, data: { action, instance: v.instance, revision: v.revision } }),
  browse: (v: WorkspaceVolume, path: string, after: string, signal: AbortSignal) =>
    fileRequest<{ entries: WorkspaceEntry[], after: string }>(v, 'browse', path, signal, after),
  preview: (v: WorkspaceVolume, path: string, signal: AbortSignal) =>
    fileRequest<{ content: string, truncated: boolean }>(v, 'preview', path, signal),
  download: (v: WorkspaceVolume, path: string, signal: AbortSignal) =>
    fileRequest<Blob>(v, 'download', path, signal),
}
