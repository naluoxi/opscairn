import type { ProxyView, ProxyInput } from '@/utils/outboundProxy'
import request from '@/utils/request'

export interface Setting<T = string | null> {
  key: string
  value: T
  version: string
  updated_by?: string | null
  updated_at?: string | null
}

export interface SQLShortcuts {
  windows_linux: string
  mac: string
}

export interface SQLEditorConfig {
  format_shortcut: SQLShortcuts
  version: string
}

export interface WatermarkConfig {
  enabled: boolean
  text: string
  gap_x: number
  gap_y: number
  angle: number
}

export interface JDBCDownload {
  repository: string
  proxy?: ProxyView
  version: string
}

export interface IconService {
  proxy?: ProxyView
  version: string
}

export const settingsApi = {
  iconService: () => request<IconService>({ url: '/api/settings/icon-service' }),
  saveIconService: (data: { version: string; proxy: ProxyInput }) =>
    request<IconService>({ url: '/api/settings/icon-service', method: 'PUT', data }),
  jdbcDownload: () => request<JDBCDownload>({ url: '/api/settings/jdbc-download' }),
  saveJDBCDownload: (data: { repository: string; version: string; proxy: ProxyInput }) =>
    request<JDBCDownload>({ url: '/api/settings/jdbc-download', method: 'PUT', data }),
  list: () => request<Setting[]>({ url: '/api/settings' }),
  sqlEditor: () => request<SQLEditorConfig>({ url: '/api/settings/sql-editor' }),
  watermark: (signal?: AbortSignal) => request<Setting<WatermarkConfig>>({
    url: '/api/settings/watermark', signal,
  }),
  update: <T = string | null>(key: string, data: Pick<Setting<T>, 'value' | 'version'>, signal?: AbortSignal) =>
    request<Setting<T>>({
      url: `/api/settings/${encodeURIComponent(key)}`,
      method: 'PUT',
      data, signal,
    }),
}
