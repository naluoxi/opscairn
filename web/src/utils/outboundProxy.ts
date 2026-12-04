export type ProxyType = 'none' | 'http' | 'socks5'

export interface ProxyView {
  type: ProxyType
  address: string
  username: string
  has_password: boolean
}

export interface ProxyInput {
  type: ProxyType
  address?: string
  username?: string
  password?: string
}

export interface ProxyDraft {
  type: ProxyType
  address: string
  username: string
  password: string
  clearPassword: boolean
}

export function proxyDraft(saved?: ProxyView): ProxyDraft {
  return {
    type: saved?.type ?? 'none', address: saved?.address ?? '',
    username: saved?.username ?? '', password: '', clearPassword: false,
  }
}

export function keepsPassword(draft: ProxyDraft, saved?: ProxyView) {
  return saved?.has_password && saved.type === draft.type &&
    saved.address === draft.address.trim() && saved.username === draft.username
}

export function proxyInput(draft: ProxyDraft, saved?: ProxyView): ProxyInput {
  if (draft.type === 'none') return { type: 'none' }
  const clearPrevious = draft.clearPassword || (saved?.has_password && !keepsPassword(draft, saved))
  let password: string | undefined = draft.password || undefined
  if (!password && clearPrevious) password = ''
  return {
    type: draft.type, address: draft.address.trim(), username: draft.username,
    password,
  }
}
