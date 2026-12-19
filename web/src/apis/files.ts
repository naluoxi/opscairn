import { tr } from '@/i18n'

import request from '@/utils/request'

export interface FileTarget {
  hostId: string
  agentId?: string
  connectionId?: string
}

export interface FileEntry {
  name: string
  size: string
  directory: boolean
  symlink: boolean
  mode: string
  modified: string
}

export interface DirectoryListing {
  path: string
  entries: FileEntry[]
  truncated: boolean
  move_supported?: boolean
}

export const maxFileSize = 1024 ** 3

function params(target: FileTarget, path: string) {
  return {
    path,
    agent_id: target.agentId || undefined,
    connection_id: target.connectionId || undefined,
  }
}

export interface FileAttributes {
  path: string
  version: string
  permissions: number
  directory: boolean
  rename_supported: boolean
}

export interface TextFile {
  path: string
  version: string
  content: string
  size: string
}

export interface FileProperties {
  uid: number
  gid: number
  permissions: number
}

export interface UploadConfirmation {
  id: string
  revision: string
  path: string
  original: FileProperties
  replacement: FileProperties
  expires_at: string
}

export interface UploadResult {
  bytes?: string
  confirmation?: UploadConfirmation
}

export const filesApi = {
  moveAttributes(target: FileTarget, path: string) {
    return request<FileAttributes>({ url: `/api/hosts/${target.hostId}/files/move-attributes`, params: params(target, path) })
  },
  move(target: FileTarget, path: string, destination: string, version: string) {
    return request<{ path: string }>({ url: `/api/hosts/${target.hostId}/files/move`, method: 'POST', params: params(target, path), data: { destination, version } })
  },

  probe(target: FileTarget, signal: AbortSignal) {
    return request<void>({
      url: `/api/hosts/${target.hostId}/files/probe`,
      method: 'POST',
      params: params(target, ''),
      signal,
      timeout: 12000,
    })
  },
  confirmUpload(target: FileTarget, confirmation: UploadConfirmation) {
    return request<UploadResult>({
      url: `/api/hosts/${target.hostId}/files/uploads/${confirmation.id}/confirm`,
      method: 'POST',
      data: { revision: confirmation.revision },
      timeout: 30 * 60 * 1000,
    })
  },
  cancelUpload(target: FileTarget, confirmation: UploadConfirmation) {
    return request<void>({
      url: `/api/hosts/${target.hostId}/files/uploads/${confirmation.id}`,
      method: 'DELETE',
      timeout: 10000,
    })
  },
  attributes(target: FileTarget, path: string) {
    return request<FileAttributes>({
      url: `/api/hosts/${target.hostId}/files/attributes`,
      params: params(target, path),
      timeout: 25000,
    })
  },
  readText(target: FileTarget, path: string) {
    return request<TextFile>({
      url: `/api/hosts/${target.hostId}/files/text`,
      params: params(target, path),
      timeout: 25000,
    })
  },
  saveText(target: FileTarget, file: TextFile, content: string) {
    return request<TextFile>({
      url: `/api/hosts/${target.hostId}/files/text`,
      method: 'PUT',
      params: params(target, file.path),
      data: content,
      headers: {
        'Content-Type': 'text/plain; charset=utf-8',
        'If-Match': file.version,
      },
      timeout: 25000,
    })
  },
  rename(target: FileTarget, file: FileAttributes, name: string) {
    return request<{ path: string }>({
      url: `/api/hosts/${target.hostId}/files/rename`,
      method: 'POST',
      params: params(target, file.path),
      data: { name, version: file.version },
      timeout: 25000,
    })
  },
  chmod(target: FileTarget, file: FileAttributes, permissions: number) {
    return request<FileAttributes>({
      url: `/api/hosts/${target.hostId}/files/chmod`,
      method: 'POST',
      params: params(target, file.path),
      data: { permissions, version: file.version },
      timeout: 25000,
    })
  },
  mkdir(target: FileTarget, path: string, name: string, signal: AbortSignal) {
    return request<{ path: string }>({
      url: `/api/hosts/${target.hostId}/files/mkdir`,
      method: 'POST',
      params: params(target, path),
      data: { name },
      signal,
      timeout: 25000,
    })
  },
  list(
    target: FileTarget,
    path: string,
    signal?: AbortSignal,
  ): Promise<DirectoryListing> {
    return request({
      url: `/api/hosts/${target.hostId}/files`,
      params: params(target, path),
      signal,
      timeout: 25000,
    })
  },
  upload(
    target: FileTarget,
    path: string,
    file: File,
    overwrite: boolean,
    signal: AbortSignal,
    progress: (bytes: number) => void,
    version?: string,
  ) {
    return request<UploadResult>({
      url: `/api/hosts/${target.hostId}/files/upload`,
      method: 'POST',
      params: {
        ...params(target, path),
        overwrite: overwrite ? 'true' : undefined,
      },
      data: file,
      headers: { 'Content-Type': 'application/octet-stream', 'If-Match': version },
      timeout: 30 * 60 * 1000,
      signal,
      onUploadProgress: (event) => progress(event.loaded),
    })
  },
  downloadURL(target: FileTarget, path: string) {
    const base = import.meta.env.VITE_API_BASE_URL ?? ''
    const query = new URLSearchParams({ path })
    if (target.agentId) query.set('agent_id', target.agentId)
    if (target.connectionId) query.set('connection_id', target.connectionId)
    return `${base}/api/hosts/${target.hostId}/files/download?${query}`
  },
}

export type FileCopyDirection = 'space_to_asset' | 'asset_to_space'

export interface FileCopyEvent {
  state: 'copying' | 'completed' | 'failed' | 'unknown'
  loaded: number
  total: number
  error?: string
  code?: string
  skipped?: string[]
}

export interface FileEndpoint {
  label?: string
  kind: 'personal' | 'asset'
  path: string
  target?: FileTarget
}

export async function copyEndpoints(source: FileEndpoint, destination: FileEndpoint, signal: AbortSignal, progress: (event: FileCopyEvent) => void) {
  const wire = (endpoint: FileEndpoint) => ({
    kind: endpoint.kind,
    path: endpoint.path,
    target: endpoint.target ? { host_id: endpoint.target.hostId, agent_id: endpoint.target.agentId, connection_id: endpoint.target.connectionId } : undefined,
  })
  const base = import.meta.env.VITE_API_BASE_URL ?? ''
  const response = await fetch(`${base}/api/files/transfer`, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ source: wire(source), destination: wire(destination) }),
    signal,
  })
  return readCopyResponse(response, progress)
}

async function readCopyResponse(response: Response, progress: (event: FileCopyEvent) => void) {
  if (response.status === 401) window.dispatchEvent(new Event('opscairn:unauthorized'))
  if (!response.ok) {
    const result = await response.json().catch(() => undefined)
    if (result?.code === 'agent_updating') throw new FileCopyError(tr('common.forms.agentUpdating'), false)
    if (result?.code === 'outcome_unknown') {
      throw new FileCopyError(tr('files.files.copyResultWeiConfirmQingRefreshDirectoryHeShi'), true)
    }
    throw new FileCopyError(result?.error || tr('files.files.copyRequestFailedHttp', { status: response.status }), response.status >= 500 || response.status === 408)
  }
  if (!response.body || !response.headers.get('Content-Type')?.startsWith('application/x-ndjson')) {
    throw new FileCopyError(tr('files.files.copyResultWeiConfirmQingRefreshDirectoryHeShi'), true)
  }
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let pending = ''
  try {
    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      pending += value
      let newline = pending.indexOf('\n')
      while (newline !== -1) {
        const event = JSON.parse(pending.slice(0, newline)) as FileCopyEvent
        pending = pending.slice(newline + 1)
        if (event.state === 'completed') {
          progress(event)
          return event
        }
        if (event.state === 'failed' || event.state === 'unknown') {
          progress(event)
          if (event.state === 'unknown' || event.code === 'outcome_unknown') {
            throw new FileCopyError(tr('files.files.copyResultWeiConfirmQingRefreshDirectoryHeShi'), true, event.skipped)
          }
          if (event.code === 'agent_updating') {
            throw new FileCopyError(tr('common.forms.agentUpdating'), false, event.skipped)
          }
          throw new FileCopyError(event.error || tr('files.files.copyResultWeiConfirmQingRefreshDirectoryHeShi'), false, event.skipped)
        }
        progress(event)
        newline = pending.indexOf('\n')
      }
    }
  } finally {
    await reader.cancel().catch(() => {})
  }
  throw new FileCopyError(tr('files.files.copyResultWeiConfirmQingRefreshDirectoryHeShi'), true)
}

export class FileCopyError extends Error {
  constructor(message: string, public unknown: boolean, public skipped: string[] = []) {
    super(message)
  }
}

export function removeEndpoint(endpoint: FileEndpoint, signal?: AbortSignal) {
  return request<void>({
    url: '/api/files/delete', method: 'POST',
    data: { kind: endpoint.kind, path: endpoint.path, target: endpoint.target ? { host_id: endpoint.target.hostId, agent_id: endpoint.target.agentId, connection_id: endpoint.target.connectionId } : undefined },
    signal, timeout: 30 * 60 * 1000,
  })
}
