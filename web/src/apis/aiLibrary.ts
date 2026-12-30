import request from '@/utils/request'

export interface LibraryLimits {
  max_bytes: number
  quota_bytes: number
  retention_days: number
}

export interface LibraryFile {
  id: string
  name: string
  size_bytes: number
  media_type: string
  source: 'upload' | 'delivery'
  created_at: string
  expires_at?: string
  conversation_id?: string
  conversation_title?: string
  turn_id?: string
  deleted?: boolean
}

interface LibraryPage {
  items: LibraryFile[]
  total: number
  used_bytes: number
  limits: LibraryLimits
}

const url = '/api/ai/library'
export const aiLibraryApi = {
  list: (params: { page: number; limit: number; q?: string; source?: LibraryFile['source'] }, signal: AbortSignal) =>
    request<LibraryPage>({ url, params, signal }),
  upload: (file: File, signal: AbortSignal, progress: (loaded: number) => void) =>
    request<LibraryFile>({
      url, method: 'POST', params: { name: file.name }, data: file,
      headers: { 'Content-Type': 'application/octet-stream' }, signal, timeout: 0,
      onUploadProgress: event => progress(event.loaded),
    }),
  download: (id: string) => `${url}/${encodeURIComponent(id)}`,
  remove: (ids: string[], signal: AbortSignal) => request<{ ok: boolean }>({
    url: url + '/delete', method: 'POST', data: { ids }, signal,
  }),
  settings: () => request<LibraryLimits>({ url: url + '/settings' }),
  save: (data: LibraryLimits) => request<LibraryLimits>({ url: url + '/settings', method: 'PUT', data }),
}
