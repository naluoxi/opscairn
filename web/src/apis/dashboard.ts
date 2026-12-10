import type { ChartPoint } from './monitoring'
import request from '@/utils/request'

export interface DashboardTraffic {
  start: string
  end: string
  points: ChartPoint[]
  ranking: { host_id: string; sent: string; received: string }[]
}

export interface DashboardStorage {
  database?: { used_bytes?: string }
  personal_space: {
    state: 'ready' | 'disabled' | 'unavailable'
    used_bytes?: string
    capacity_bytes?: string
  }
}

export const dashboardApi = {
  traffic: (signal: AbortSignal) => request<DashboardTraffic>({ url: '/api/dashboard/traffic', signal }),
  storage: (signal: AbortSignal) => request<DashboardStorage>({ url: '/api/dashboard/storage', signal }),
}
