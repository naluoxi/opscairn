import request from '@/utils/request'

export interface GatewayPath {
  ssh_connection_id: string
  agent_host_id: string
}

export interface GatewayChoice extends GatewayPath {
  name: string
  available: boolean
}

export function usesGateway(path?: GatewayPath) {
  return !!path && [path.ssh_connection_id, path.agent_host_id].some(id => !!id && id !== '0')
}

export const directPath = (): GatewayPath => ({
  ssh_connection_id: '0',
  agent_host_id: '0',
})

export const gatewayApi = {
  list: () => request<GatewayChoice[]>({ url: '/api/gateways' }),
}
