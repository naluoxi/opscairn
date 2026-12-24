import request from '@/utils/request'
import type { User } from './types'
import type { DatabaseAccess, DatabaseEngine, DatabaseGrantEdit } from './databases'

export interface Grant {
  host_id: string
  agent_terminal: boolean
  ssh_terminal?: boolean
  vnc_desktop?: boolean
  rdp_desktop?: boolean
  ssh_connection_ids: string[]
  vnc_connection_ids: string[]
  rdp_connection_ids: string[]
  docker_view: boolean
  docker_logs: boolean
  docker_control: boolean
}

export interface UserDatabaseGrant {
  id: string
  name: string
  engine: DatabaseEngine
  access: DatabaseAccess
}

export type UserUpdate = Pick<User, 'role' | 'enabled' | 'ssh_access_enabled'>

export const userApi = {
  list(): Promise<User[]> {
    return request<User[]>({ url: '/api/users', method: 'GET' })
  },
  create(username: string, role: string, password: string): Promise<User> {
    return request<User>({ url: '/api/users', method: 'POST', data: { username, role, password } })
  },
  update(id: string, data: UserUpdate): Promise<void> {
    return request<void>({ url: `/api/users/${id}`, method: 'PATCH', data })
  },
  remove(id: string): Promise<void> {
    return request<void>({ url: `/api/users/${id}`, method: 'DELETE' })
  },
  resetPassword(id: string, password: string, ticket?: string): Promise<void> {
    return request<void>({ url: `/api/users/${id}/password`, method: 'POST', data: { password, ticket } })
  },
  grants(id: string): Promise<Grant[]> {
    return request<Grant[]>({ url: `/api/users/${id}/grants`, method: 'GET' })
  },
  replaceGrants(id: string, grants: Grant[], expected: Grant[]): Promise<void> {
    return request<void>({ url: `/api/users/${id}/grants`, method: 'PUT', data: { grants, expected } })
  },
  databaseGrants(id: string): Promise<UserDatabaseGrant[]> {
    return request<UserDatabaseGrant[]>({ url: `/api/users/${id}/database-grants` })
  },
  patchDatabaseGrants(id: string, edits: DatabaseGrantEdit[]): Promise<void> {
    return request<void>({ url: `/api/users/${id}/database-grants`, method: 'PATCH', data: { edits } })
  },
}
