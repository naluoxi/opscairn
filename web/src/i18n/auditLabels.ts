import { formatMessage, locale, type Locale } from './index'
import zhCN from './zh-CN/audit-labels.json'
import enUS from './en-US/audit-labels.json'
import zhTW from './zh-TW/audit-labels.json'
import jaJP from './ja-JP/audit-labels.json'
import koKR from './ko-KR/audit-labels.json'
import esES from './es-ES/audit-labels.json'
import ptBR from './pt-BR/audit-labels.json'
import frFR from './fr-FR/audit-labels.json'
import deDE from './de-DE/audit-labels.json'

type LabelGroup = keyof typeof zhCN
type AuditMessage = keyof typeof zhCN.messages

// Every supported locale supplies its own complete catalogue of audit labels.
const packs: Record<Locale, typeof zhCN> = {
  'zh-CN': zhCN,
  'en-US': enUS,
  'zh-TW': zhTW,
  'ja-JP': jaJP,
  'ko-KR': koKR,
  'es-ES': esES,
  'pt-BR': ptBR,
  'fr-FR': frFR,
  'de-DE': deDE,
}

export function auditLabel(group: LabelGroup, code: string): string | undefined {
  const labels: Record<string, string> = packs[locale.value][group]
  return Object.prototype.hasOwnProperty.call(labels, code) ? labels[code] : undefined
}

export function auditMessage(key: AuditMessage, values?: Record<string, string>): string {
  return formatMessage(packs[locale.value].messages[key], values)
}
