import request from '@/utils/request'

export interface Credential {
  id: string
  name: string
  username: string
  kind: 'ssh_password' | 'ssh_private_key'
  references: number
  created_at: string
}

export interface CredentialInput {
  name: string
  username: string
  kind: Credential['kind']
  password: string
  private_key: string
  passphrase: string
}

export const credentialApi = {
  list(): Promise<{ enabled: boolean; credentials: Credential[] }> {
    return request({ url: '/api/credentials' })
  },
  create(data: CredentialInput): Promise<Credential> {
    return request({ url: '/api/credentials', method: 'POST', data })
  },
  rename(id: string, name: string): Promise<void> {
    return request({ url: `/api/credentials/${id}`, method: 'PATCH', data: { name } })
  },
  remove(id: string): Promise<void> {
    return request({ url: `/api/credentials/${id}`, method: 'DELETE' })
  },
}
