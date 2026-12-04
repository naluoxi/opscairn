import request from '@/utils/request'

export type DesktopProtocol = 'rdp' | 'vnc'

export interface DesktopConnection {
  id: string
  protocol: DesktopProtocol
  name: string
  address: string
  port: number
  username?: string
}

export function desktopConfigURL(host: string, protocol: DesktopProtocol, connection?: string) {
  const base = `/api/hosts/${encodeURIComponent(host)}/${protocol}`
  return connection ? `${base}/${encodeURIComponent(connection)}` : base
}

export const desktopApi = {
  list: (host: string) => request<DesktopConnection[]>({ url: `/api/hosts/${encodeURIComponent(host)}/desktops` }),
}
