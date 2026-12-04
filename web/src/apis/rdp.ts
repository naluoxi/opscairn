import request from '@/utils/request'
import { desktopConfigURL } from './desktops'
import type { GatewayPath } from './gateways'

export interface RDPTarget extends GatewayPath {
  name: string
  address: string
  port: number
  username: string
  domain: string
  certificate_sha256: string
  has_password: boolean
}

export interface ServerIdentityReview {
  address: string
  port: number
  previous: string
  observed: string
  algorithm?: string
  token: string
}

export const rdpApi = {
  reviewCertificate: (host: string, connection: string) => request<ServerIdentityReview>({ url: `${desktopConfigURL(host, 'rdp', connection)}/certificate-review`, method: 'POST' }),
  confirmCertificate: (host: string, connection: string, token: string) => request<void>({ url: `${desktopConfigURL(host, 'rdp', connection)}/certificate`, method: 'POST', data: { token } }),
  config: (host: string, connection: string) => request<RDPTarget>({ url: desktopConfigURL(host, 'rdp', connection) }),
  save: (host: string, connection: string | undefined, input: Omit<RDPTarget, 'has_password'> & { password?: string }) =>
    request<void>({ url: desktopConfigURL(host, 'rdp', connection), method: connection ? 'PUT' : 'POST', data: input }),
  remove: (host: string, connection: string) => request<void>({ url: desktopConfigURL(host, 'rdp', connection), method: 'DELETE' }),
  access: (host: string, connection: string) => request<{ available: boolean; personal_space_available: boolean }>({ url: `/api/hosts/${host}/rdp-access/${connection}` }),
}
