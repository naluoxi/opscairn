import request from '@/utils/request'

export interface PersonalSpaceStatus {
  enabled: boolean
  state: string
  configured_capacity_bytes: string
  default_capacity_bytes: string
  capacity_override_bytes: string | null
  capacity_source: 'default' | 'override'
  total_bytes: string
  available_bytes: string
  used_bytes: string
  can_manage_capacity: boolean
  quota_enforced?: boolean
  usage_updated_at?: string
}

export interface PersonalSpaceEntry {
  version?: string
  name: string
  directory: boolean
  size: string
  modified: string
}

export const personalSpaceApi = {
  status(userId?: string, signal?: AbortSignal) {
    return request<PersonalSpaceStatus>({
      url: userId ? `/api/users/${userId}/personal-space` : '/api/personal-space',
      signal,
    })
  },
  list(path: string, signal?: AbortSignal) {
    return request<{ path: string; entries: PersonalSpaceEntry[] }>({
      url: '/api/personal-space/files',
      params: { path },
      signal,
    })
  },
  upload(path: string, file: File, overwrite: boolean, signal: AbortSignal, progress: (loaded: number) => void) {
    return request<void>({
      url: '/api/personal-space/upload',
      method: 'POST',
      params: { path, overwrite: String(overwrite) },
      data: file,
      headers: { 'Content-Type': 'application/octet-stream' },
      timeout: 0,
      signal,
      onUploadProgress: (event) => progress(event.loaded),
    })
  },
  downloadURL(path: string) {
    const base = import.meta.env.VITE_API_BASE_URL ?? ''
    return `${base}/api/personal-space/download?${new URLSearchParams({ path })}`
  },
  mkdir(path: string) {
    return request<void>({ url: '/api/personal-space/mkdir', method: 'POST', data: { path } })
  },
  setCapacity(capacityBytes: string, userId?: string) {
    return request<void>({
      url: userId ? `/api/users/${userId}/personal-space/capacity` : '/api/personal-space/capacity',
      method: 'PUT',
      data: { capacity_bytes: capacityBytes },
    })
  },
  resetCapacity(userId?: string) {
    return request<void>({
      url: userId ? `/api/users/${userId}/personal-space/capacity` : '/api/personal-space/capacity',
      method: 'DELETE',
    })
  },
}
