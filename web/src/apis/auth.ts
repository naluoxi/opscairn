import request from '@/utils/request'
import { loginLocaleHeaders } from '@/i18n'
import type { User } from './types'
import type { LoginResult, Proof } from './security'

// 认证接口。会话走 HttpOnly Cookie（opscairn_session），
// 同源请求由浏览器自动携带，前端不接触令牌本体。
export const authApi = {
  login(username: string, password: string): Promise<LoginResult> {
    return request<LoginResult>({ url: '/api/auth/login', method: 'POST', data: { username, password }, headers: loginLocaleHeaders() })
  },

  logout(): Promise<void> {
    return request<void>({ url: '/api/auth/logout', method: 'POST' })
  },

  me(signal?: AbortSignal): Promise<User> {
    return request<User>({ url: '/api/auth/me', method: 'GET', signal })
  },

  changePassword(currentPassword: string, newPassword: string, proof: Proof): Promise<{ ok: true }> {
    return request<{ ok: true }>({
      url: '/api/auth/password',
      method: 'POST',
      data: { current_password: currentPassword, new_password: newPassword, ...proof },
    })
  },
}
