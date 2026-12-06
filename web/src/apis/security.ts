import { loginLocaleHeaders, tr } from '@/i18n'

import request from '@/utils/request'
import type { User } from './types'

export interface SecurityStatus {
  totp: boolean
  totp_available: boolean
  passkey_available: boolean
  github_available: boolean
  github_login: string
  rp_id: string
  origins: string[] | null
  passkeys: {
    id: string
    name: string
    rp_id: string
    created_at: string
    last_used_at: string | null
  }[]
}
export interface Proof {
  password?: string
  otp?: string
  ticket?: string
}
export interface StepUpScope {
  operation: string
  target: string
}
export interface LoginSettings {
  passkey: { enabled: boolean; rp_id: string; origins: string[] | null }
  github: { enabled: boolean; client_id: string; callback_url: string }
  github_has_secret: boolean
  version: string
}
type LoginSettingsUpdate = Pick<LoginSettings, 'passkey' | 'github'> & Proof & {
  expected_version: string
  github_client_secret?: string
}
export type LoginResult = User | { second_factor: true; passkey: boolean }

export const securityApi = {
  loginSettings: () => request<LoginSettings>({ url: '/api/auth/security/login-settings' }),
  saveLoginSettings: (data: LoginSettingsUpdate) =>
    request<LoginSettings>({ url: '/api/auth/security/login-settings', method: 'PUT', data }),
  options: () => request<{ passkey: boolean; github: boolean }>({ url: '/api/auth/options' }),
  pending: () => request<{ pending: boolean; passkey: boolean }>({ url: '/api/auth/pending' }),
  cancel: () => request({ url: '/api/auth/cancel', method: 'POST' }),
  status: () => request<SecurityStatus>({ url: '/api/auth/security' }),
  updateProfile: (data: { username: string } & Proof | { nickname: string }) =>
    request<User>({ url: '/api/auth/security/profile', method: 'PUT', data }),
  action: <T = { ok: boolean; relogin: boolean }>(path: string, data: object) =>
    request<T>({ url: `/api/auth/security/${path}`, method: 'POST', data }),
  verifyStepUp: (scope: StepUpScope, proof: Proof) =>
    request<{ ticket: string }>({ url: '/api/auth/security/step-up/verify', method: 'POST', data: { scope, ...proof } }),
  beginRegistration: (name: string, proof: Proof) =>
    securityApi.action<{ publicKey: PublicKeyCredentialCreationOptions }>('passkeys/begin', { name, ...proof }),
  otpLogin: (otp: string) =>
    request<User>({ url: '/api/auth/totp/login', method: 'POST', data: { otp }, headers: loginLocaleHeaders() }),
  githubLogin: () => request<{ url: string }>({ url: '/api/auth/github/login', method: 'POST', headers: loginLocaleHeaders() }),
}

function decode(value: string): ArrayBuffer {
  const normalized = value.replace(/-/g, '+').replace(/_/g, '/')
  return Uint8Array.from(atob(normalized), (char) => char.charCodeAt(0)).buffer
}
function encode(value: ArrayBuffer | null): string | null {
  if (!value) return null
  return btoa(String.fromCharCode(...new Uint8Array(value)))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '')
}
function credentialJSON(credential: PublicKeyCredential): object {
  const response = credential.response
  const result: Record<string, unknown> = { clientDataJSON: encode(response.clientDataJSON) }
  if (response instanceof AuthenticatorAttestationResponse) {
    result.attestationObject = encode(response.attestationObject)
    result.transports = response.getTransports?.() ?? []
  } else if (response instanceof AuthenticatorAssertionResponse) {
    result.authenticatorData = encode(response.authenticatorData)
    result.signature = encode(response.signature)
    result.userHandle = encode(response.userHandle)
  }
  return {
    id: credential.id,
    rawId: encode(credential.rawId),
    type: credential.type,
    response: result,
    clientExtensionResults: credential.getClientExtensionResults(),
    authenticatorAttachment: credential.authenticatorAttachment,
  }
}

export async function registerPasskey(
  options: { publicKey: PublicKeyCredentialCreationOptions },
  signal: AbortSignal,
): Promise<void> {
  if (signal.aborted) throw new DOMException(tr('common.security.cancelled'), 'AbortError')
  const publicKey = options.publicKey
  publicKey.challenge = decode(String(publicKey.challenge))
  publicKey.user.id = decode(String(publicKey.user.id))
  publicKey.excludeCredentials = publicKey.excludeCredentials?.map((item) => ({
    ...item,
    id: decode(String(item.id)),
  }))
  const credential = (await navigator.credentials.create({
    publicKey,
    signal,
  })) as PublicKeyCredential | null
  if (!credential || signal.aborted) throw new DOMException(tr('common.security.cancelled'), 'AbortError')
  await securityApi.action('passkeys/finish', credentialJSON(credential))
}

export function supportsPasskeys(): boolean {
  return window.isSecureContext && typeof window.PublicKeyCredential === 'function'
}

async function signAssertion(publicKey: PublicKeyCredentialRequestOptions, signal: AbortSignal): Promise<object> {
  if (signal.aborted) throw new DOMException(tr('common.security.cancelled'), 'AbortError')
  publicKey.challenge = decode(String(publicKey.challenge))
  publicKey.allowCredentials = publicKey.allowCredentials?.map((item) => ({
    ...item,
    id: decode(String(item.id)),
  }))
  const credential = (await navigator.credentials.get({
    publicKey,
    signal,
  })) as PublicKeyCredential | null
  if (!credential || signal.aborted) throw new DOMException(tr('common.security.cancelled'), 'AbortError')
  return credentialJSON(credential)
}

export async function passkeyLogin(signal: AbortSignal): Promise<User> {
  const options = await request<{ publicKey: PublicKeyCredentialRequestOptions }>({
    url: '/api/auth/passkeys/login/begin',
    method: 'POST',
    signal,
  })
  return request<User>({
    url: '/api/auth/passkeys/login/finish',
    method: 'POST',
    headers: loginLocaleHeaders(),
    data: await signAssertion(options.publicKey, signal),
    signal,
  })
}

export async function passkeyStepUp(scope: StepUpScope, signal: AbortSignal): Promise<{ ticket: string }> {
  const { options, flow } = await request<{ options: { publicKey: PublicKeyCredentialRequestOptions }; flow: string }>({
    url: '/api/auth/security/step-up/passkey/begin',
    method: 'POST',
    data: { scope },
    signal,
  })
  return request<{ ticket: string }>({
    url: '/api/auth/security/step-up/passkey/finish',
    method: 'POST',
    headers: { 'X-OpsCairn-Flow': flow },
    data: await signAssertion(options.publicKey, signal),
    signal,
  })
}

export function passkeyError(error: unknown): string {
  if (error instanceof DOMException && ['AbortError', 'NotAllowedError'].includes(error.name))
    return tr('common.security.verifyYiCancelHuoTimeoutKeZhongShi')
  if (error instanceof DOMException && error.name === 'InvalidStateError')
    return tr('common.security.ciDeviceSavedGaiPasskeyQingQiTaDevice')
  if (error instanceof DOMException && error.name === 'SecurityError')
    return tr('common.security.currentFangWenAddressYuPasskeyBuYiZhi')
  const failure = (error as { response?: { data?: { error?: string; code?: string } } }).response?.data
  if (failure?.code === 'authentication_failed') return tr('common.security.passkeyVerifyFailed')
  return (
    failure?.error ??
    tr('common.security.passkeyVerifyFailed')
  )
}
