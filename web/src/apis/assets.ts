import request from '@/utils/request'
import type { User } from './types'
import { desktopConfigURL } from './desktops'
import type { GatewayPath } from './gateways'

export interface AssetGroup {
  id: string
  name: string
  parent_id: string | null
}

export interface GroupNode extends AssetGroup {
  children: GroupNode[]
}

export function groupTree(groups: AssetGroup[]): GroupNode[] {
  const nodes = new Map(groups.map((group) => [group.id, { ...group, children: [] } as GroupNode]))
  const roots: GroupNode[] = []
  for (const node of nodes.values()) {
    const parent = node.parent_id ? nodes.get(node.parent_id) : undefined
    if (parent) parent.children.push(node)
    else roots.push(node)
  }
  return roots
}

export interface AssetInput {
  icon_key?: string
  name: string
  address: string
  description: string
  group_id: string | null
  allow_personal_space_mount?: boolean
  smart_enabled?: boolean
}

export interface AssetGatewayDependency {
  kind: 'ssh' | 'database' | 'vnc' | 'rdp'
  name: string
  connection?: string
}

export interface VNCConnection extends GatewayPath {
  name: string
  address: string
  port: number
}

export const assetApi = {
  groups(): Promise<AssetGroup[]> {
    return request({ url: '/api/asset-groups' })
  },
  saveGroup(
    id: string | undefined,
    data: { name: string; parent_id: string | null },
  ): Promise<{ id: string }> {
    return request({
      url: `/api/asset-groups${id ? `/${id}` : ''}`,
      method: id ? 'PUT' : 'POST',
      data,
    })
  },
  deleteGroup(id: string): Promise<void> {
    return request({ url: `/api/asset-groups/${id}`, method: 'DELETE' })
  },
  save(id: string | undefined, data: AssetInput): Promise<{ host_id: string }> {
    return request({ url: `/api/hosts${id ? `/${id}` : ''}`, method: id ? 'PUT' : 'POST', data })
  },
  removeHost(id: string): Promise<void> {
    return request({ url: `/api/hosts/${id}`, method: 'DELETE' })
  },
  moveHost(id: string, groupID: string | null): Promise<void> {
    return request({ url: `/api/hosts/${id}/group`, method: 'PATCH', data: { group_id: groupID } })
  },
  vnc(host: string, connection: string): Promise<VNCConnection & { has_password: boolean }> {
    return request({ url: desktopConfigURL(host, 'vnc', connection) })
  },
  saveVnc(host: string, connection: string | undefined, data: VNCConnection & { password?: string }): Promise<void> {
    return request({ url: desktopConfigURL(host, 'vnc', connection), method: connection ? 'PUT' : 'POST', data })
  },
  removeVnc(host: string, connection: string): Promise<void> {
    return request({ url: desktopConfigURL(host, 'vnc', connection), method: 'DELETE' })
  },
  setGrant(
    host: string,
    user: string,
    data: {
      visible: boolean
      agent_terminal: boolean
      ssh_connection_ids: string[]
      vnc_connection_ids: string[]
      rdp_connection_ids: string[]
      docker_view: boolean
      docker_logs: boolean
      docker_control: boolean
    },
  ): Promise<void> {
    return request({ url: `/api/hosts/${host}/grants/${user}`, method: 'PUT', data })
  },
}

export interface AssetGrantRow extends User {
  visible: boolean
  agent_terminal: boolean
  ssh_connection_ids: string[]
  vnc_connection_ids: string[]
  rdp_connection_ids: string[]
  docker_view: boolean
  docker_logs: boolean
  docker_control: boolean
}
