import type { ChartPoint } from './monitoring'
import request from '@/utils/request'

export interface PublicNode {
  key: string
  name: string
  icon: string
  online: boolean
  reported_at?: string
  uptime_seconds?: string
  cpu?: number
  memory?: number
  disk?: number
  bytes_recv?: string
  bytes_sent?: string
  recv_rate?: number
  send_rate?: number
}

export interface PublicNodeDetail extends PublicNode {
  system?: string
  memory_capacity?: { used: string; total: string }
  disk_capacity?: { used: string; total: string }
  load?: [number, number, number]
}

export interface MonitorTotals {
  online: number
  bytes_sent?: string
  bytes_recv?: string
  send_rate?: number
  recv_rate?: number
}

export type MonitorDevice = 'desktop' | 'mobile'
export type MonitorWallpapers = Partial<Record<MonitorDevice, string>>

export interface PublicBoard {
  totals: MonitorTotals
  nodes: PublicNode[]
  wallpapers: MonitorWallpapers
}

export interface MonitorSelection {
  host_id: string
  name: string
}

export interface MonitorSettings {
  version: string
  enabled: boolean
  wallpapers: MonitorWallpapers
  selected: MonitorSelection[]
  candidates: { id: string; name: string; icon: string }[]
}

export interface MonitorHistory {
  points: ChartPoint[]
  start: string
  end: string
}

const publicPath = '/api/public/monitor'
const settingsPath = '/api/settings/public-monitor'

export const publicMonitorApi = {
  overview: (signal: AbortSignal) => request<PublicBoard>({ url: publicPath, signal }),
  detail: (key: string, signal: AbortSignal) =>
    request<{ node: PublicNodeDetail; wallpapers: MonitorWallpapers }>({
      url: `${publicPath}/nodes/${encodeURIComponent(key)}`,
      signal,
    }),
  history: (key: string, hours: number, signal: AbortSignal) =>
    request<MonitorHistory>({
      url: `${publicPath}/nodes/${encodeURIComponent(key)}/history`,
      params: { hours },
      signal,
    }),
  settings: () => request<MonitorSettings>({ url: settingsPath }),
  save: (data: FormData) => request<MonitorSettings>({ url: settingsPath, method: 'PUT', data }),
  wallpaper: (id: string, admin = false) =>
    `${admin ? settingsPath : publicPath}/wallpaper/${encodeURIComponent(id)}`,
}
