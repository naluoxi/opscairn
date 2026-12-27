import request from '@/utils/request'
import type { Locale } from '@/i18n'
import type { TerminalFontFamily } from '@/terminalFonts'
import type { RunningInputMode } from './ai'

export interface AccountPreferences {
  terminal_font_family: TerminalFontFamily
  terminal_font_size: number
  version: string
}

export type AssetKind = 'hosts' | 'databases'

export const preferencesApi = {
  setAssetOrder: (kind: AssetKind, accountId: string, before: string[], after: string[]) => request<void>({
    url: `/api/account/preferences/asset-order/${kind}`, method: 'PUT', data: { account_id: accountId, before, after },
  }),
  setLocale: (locale: Locale, accountId: string, onlyIfUnset?: boolean) => request<{ locale: Locale }>({
    url: '/api/account/preferences/locale', method: 'PUT', data: { locale, account_id: accountId, only_if_unset: onlyIfUnset },
  }),
  get: (signal?: AbortSignal) => request<AccountPreferences>({
    url: '/api/account/preferences', signal,
  }),
  update: (data: AccountPreferences, signal?: AbortSignal) => request<AccountPreferences>({
    url: '/api/account/preferences', method: 'PUT', data, signal,
  }),
}

export interface AIAccountPreferences {
  running_input_mode: RunningInputMode
  version: string
}

export const aiPreferencesApi = {
  get: (signal?: AbortSignal) => request<AIAccountPreferences>({
    url: '/api/account/ai-preferences', signal,
  }),
  update: (data: AIAccountPreferences, signal?: AbortSignal) => request<AIAccountPreferences>({
    url: '/api/account/ai-preferences', method: 'PUT', data, signal,
  }),
}
