import { computed, readonly, ref } from 'vue'
import zhCN from './zh-CN'
import enUS from './en-US'

export type MessageKey = keyof typeof zhCN

const defaultLocale: Locale = 'zh-CN'

const languageNames = {
  'zh-CN': zhCN['common.languagePicker.simplifiedChinese'],
  'en-US': 'English',
  'zh-TW': '繁體中文',
  'ja-JP': '日本語',
  'ko-KR': '한국어',
  'es-ES': 'Español',
  'pt-BR': 'Português (Brasil)',
  'fr-FR': 'Français',
  'de-DE': 'Deutsch',
} as const

export type Locale = keyof typeof languageNames
type Catalogue = Partial<Record<MessageKey, string>>
const otherCatalogues = import.meta.glob<Catalogue>('./{zh-TW,ja-JP,ko-KR,es-ES,pt-BR,fr-FR,de-DE}/index.ts', {
  eager: true,
  import: 'default',
})
const catalogues: Partial<Record<Locale, Catalogue>> = { 'zh-CN': zhCN, 'en-US': enUS }
const messageKeys = Object.keys(zhCN) as MessageKey[]
for (const value of Object.keys(languageNames) as Locale[]) {
  const catalogue = otherCatalogues[`./${value}/index.ts`]
  if (catalogue && messageKeys.every(key => catalogue[key]?.trim())) catalogues[value] = catalogue
}

export const languageOptions = (Object.keys(languageNames) as Locale[])
  .filter(value => catalogues[value])
  .map(value => ({ value, label: languageNames[value] }))

function browserLocale(): Locale {
  if (typeof window === 'undefined' || typeof navigator === 'undefined') return defaultLocale
  for (const tag of [...(navigator.languages ?? []), navigator.language]) {
    if (!tag) continue
    try {
      const locale = new Intl.Locale(tag)
      if (locale.language === 'zh') {
        const chinese = locale.maximize().script === 'Hant' ? 'zh-TW' : 'zh-CN'
        if (validLocale(chinese)) return chinese
      } else {
        const match = languageOptions.find(({ value }) => value.startsWith(`${locale.language}-`))
        if (match) return match.value
      }
    } catch {
      // A malformed tag does not invalidate later preferences.
    }
  }
  return defaultLocale
}

const loginPreferenceKey = 'opscairn:login-locale'
let loginChoice = storedLoginLocale()
const activeLocale = ref<Locale>(loginChoice ?? browserLocale())
export const locale = readonly(activeLocale)

export const punctuation = computed(() => {
  const chinese = locale.value.startsWith('zh-')
  return {
    list: chinese ? '、' : ', ',
    comma: chinese ? '，' : ', ',
    colon: chinese ? '：' : ': ',
    semicolon: chinese ? '；' : '; ',
    withParentheses: (label: string, detail: string | number) => chinese ? `${label}（${detail}）` : `${label} (${detail})`,
  }
})

function validLocale(value: unknown): value is Locale {
  return typeof value === 'string' && Object.prototype.hasOwnProperty.call(catalogues, value)
}

function storedLoginLocale(): Locale | undefined {
  if (typeof window === 'undefined') return
  try {
    const value = sessionStorage.getItem(loginPreferenceKey)
    return validLocale(value) ? value : undefined
  } catch {
    // The selector still works for this mounted login page.
  }
}

export function restoreLoginLocale() {
  loginChoice = storedLoginLocale()
  activeLocale.value = loginChoice ?? browserLocale()
}

export function selectLoginLocale(choice: Locale) {
  loginChoice = choice
  activeLocale.value = choice
  try {
    sessionStorage.setItem(loginPreferenceKey, choice)
  } catch {
    // The login request can still use the in-memory choice.
  }
}

export function loginLocaleHeaders(): Record<string, string> | undefined {
  return loginChoice ? { 'X-OpsCairn-Locale': loginChoice } : undefined
}

export function applyAccountLocale(value: unknown) {
  activeLocale.value = validLocale(value) ? value : browserLocale()
  loginChoice = undefined
  try {
    sessionStorage.removeItem(loginPreferenceKey)
  } catch {
    // No browser persistence is needed for authenticated users.
  }
  return activeLocale.value
}

// Named placeholders preserve complete sentences and leave caller-supplied text untouched.
export function tr(key: MessageKey, values?: Record<string, unknown>): string {
  return formatMessage(catalogues[locale.value]?.[key] ?? zhCN[key], values)
}

export function formatMessage(message: string, values?: Record<string, unknown>): string {
  return values
    ? message.replace(/\{([A-Za-z_][A-Za-z0-9_]*)\}/g, (placeholder, name: string) =>
      Object.prototype.hasOwnProperty.call(values, name) ? String(values[name]) : placeholder)
    : message
}
