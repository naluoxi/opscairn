import request from '@/utils/request'

export interface InputSpec {
  host_id: string
  purpose: string
  kind: 'account' | 'token'
}

export interface PrivateInput extends InputSpec {
  id: string
  host: string
  ready: boolean
  expires_at: string
}

function endpoint(conversation: string) {
  return `/api/ai/conversations/${conversation}/execution/private-inputs`
}

export const privateInputs = {
  list: (conversation: string) => request<PrivateInput[]>({ url: endpoint(conversation) }),
  submit: (conversation: string, spec: InputSpec, fields: { token: string } | { username: string; password: string }, id?: string) =>
    request<PrivateInput>({ url: endpoint(conversation), method: 'POST', data: { ...spec, id, fields } }),
  revoke: (conversation: string, id: string) =>
    request<void>({ url: `${endpoint(conversation)}/${id}`, method: 'DELETE' }),
}
