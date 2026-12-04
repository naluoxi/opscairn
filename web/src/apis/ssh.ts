import type { HostDetails } from './monitoring'
import type { GatewayPath } from './gateways'
import request from '@/utils/request'
import type { ServerIdentityReview } from './rdp'

export interface SSHConnection {
  gateway?: GatewayPath
  id: string
  credential_id?: string
  host_id: string
  name: string
  address: string
  port: number
  username: string
  auth_type: 'ssh_password' | 'ssh_private_key'
  host_key_algorithm: string
  host_key_sha256: string
  created_at: string
}

export interface SSHConnectionInput {
  gateway?: GatewayPath
  name: string
  address: string
  port: number
  credential_id: string
}

export interface SSHHostKeyChange {
  token?: string
  previous_host_key_sha256: string
  host_key_sha256: string
  host_key_algorithm: string
}

export interface SSHStatus {
  source: 'ssh'
  connection_id: string
  sampled_at: string
  cpu_usage?: number
  uptime_seconds?: string
  details: HostDetails
}

export const sshApi = {
  status(hostId: string, connectionId: string, signal: AbortSignal): Promise<SSHStatus> {
    return request({
      url: `/api/hosts/${hostId}/ssh-connections/${connectionId}/status`,
      method: 'POST',
      signal,
    })
  },
  list(hostId: string, signal?: AbortSignal): Promise<{ enabled: boolean; connections: SSHConnection[] }> {
    return request({ url: `/api/hosts/${hostId}/ssh-connections`, method: 'GET', signal })
  },
  create(hostId: string, data: SSHConnectionInput): Promise<SSHConnection> {
    return request({ url: `/api/hosts/${hostId}/ssh-connections`, method: 'POST', data })
  },
  update(hostId: string, connectionId: string, data: SSHConnectionInput): Promise<SSHConnection> {
    return request({ url: `/api/hosts/${hostId}/ssh-connections/${connectionId}`, method: 'PUT', data })
  },
  remove(hostId: string, connectionId: string): Promise<void> {
    return request({ url: `/api/hosts/${hostId}/ssh-connections/${connectionId}`, method: 'DELETE' })
  },
  reviewHostKey(hostId: string, connectionId: string): Promise<ServerIdentityReview> {
    return request({ url: `/api/hosts/${hostId}/ssh-connections/${connectionId}/host-key/review`, method: 'POST' })
  },
  updateHostKey(hostId: string, connectionId: string, observed: SSHHostKeyChange): Promise<void> {
    return request({
      url: `/api/hosts/${hostId}/ssh-connections/${connectionId}/host-key`,
      method: 'POST',
      data: observed,
    })
  },
}
