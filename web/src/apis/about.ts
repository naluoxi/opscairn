import request from '@/utils/request'

export interface PanelAbout {
  current: string
  current_tag?: string
  status: 'ready' | 'unknown' | 'stale'
  stable?: string
  prerelease?: string
  stable_update?: boolean
  prerelease_update?: boolean
  notify_tags?: string[]
}

export function getPanelAbout(signal: AbortSignal) {
  return request<PanelAbout>({ url: '/api/about', method: 'GET', signal })
}
