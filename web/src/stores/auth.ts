import { applyAccountLocale, restoreLoginLocale, tr, type Locale } from '@/i18n'

import { ref } from 'vue'
import { authApi } from '@/apis/auth'
import { preferencesApi } from '@/apis/preferences'
import type { User } from '@/apis/types'

// 登录态：模块级单例，App 与 LoginView 共享。
const user = ref<User | null>(null)
const ready = ref(false)
let initialization: Promise<void> | undefined
let listening = false
let loginNotice: { message: string; confirmed: boolean } | undefined

export function useAuth() {
  // 会话失效（401）时 request 层广播事件，这里回收状态回登录页。
  function onUnauthorized() {
    if (user.value) loginNotice = { message: tr('account.auth.signInYiShiXiaoQingAgainSignIn'), confirmed: false }
    user.value = null
    restoreLoginLocale()
  }
  if (!listening) {
    window.addEventListener('opscairn:unauthorized', onUnauthorized)
    listening = true
  }

  async function adoptUser(value: User) {
    const selected = applyAccountLocale(value.locale_unset || value.id === '0' ? undefined : value.locale)
    user.value = { ...value, locale: selected }
    if (!value.locale_unset || value.id === '0') return
    const current = user.value
    try {
      const saved = await preferencesApi.setLocale(selected, value.id, true)
      if (user.value === current) {
        applyAccountLocale(saved.locale)
        user.value = { ...value, locale: saved.locale, locale_unset: false }
      }
    } catch {
      // Keep the browser language for this page and retry on the next session restore.
    }
  }

  async function setLanguage(locale: Locale) {
    const id = user.value?.id
    if (!id || id === '0') return
    const saved = await preferencesApi.setLocale(locale, id)
    if (user.value?.id === id) await adoptUser({ ...user.value, locale: saved.locale, locale_unset: false })
  }

  function init(): Promise<void> {
    if (!initialization) {
      restoreLoginLocale()
      initialization = (async () => {
        try {
          await adoptUser(await authApi.me())
        } catch {
          user.value = null
        } finally {
          ready.value = true
        }
      })()
    }
    return initialization
  }

  async function login(username: string, password: string) {
    const result = await authApi.login(username, password)
    if ('second_factor' in result) return result
    await adoptUser(result)
    return result
  }

  async function logout() {
    try {
      await authApi.logout()
    } catch {
      loginNotice = { message: tr('account.auth.benDeYiTuiChuFuResultWeiConfirm'), confirmed: false }
    } finally {
      user.value = null
      restoreLoginLocale()
    }
  }

  function clearSession(message = '', confirmed = false) {
    loginNotice = message ? { message, confirmed } : undefined
    user.value = null
    restoreLoginLocale()
  }

  function takeLoginNotice() {
    const notice = loginNotice
    loginNotice = undefined
    return notice
  }

  return { user, ready, init, login, logout, adoptUser, setLanguage, clearSession, takeLoginNotice }
}
