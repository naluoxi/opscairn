import { locale, tr } from '@/i18n'

export function smartIdentity(...parts: (string | undefined)[]): string {
  return parts.map(part => part?.trim()).filter(part => part && part.toLowerCase() !== 'unknown').join(' · ')
}

export function smartHealth(health: string): string {
  if (health === 'healthy') return tr('monitoring.diskHealth.zhengChang')
  if (health === 'warning') return tr('monitoring.diskHealth.jingGao')
  if (health === 'critical') return tr('monitoring.diskHealth.yiChang')
  return ''
}

export function smartSelfTest(outcome?: string): string {
  if (outcome === 'passed') return tr('monitoring.smartHistory.tongGuo')
  if (outcome === 'failed') return tr('monitoring.smartHistory.failed')
  return ''
}

export function formatSmartValue(item?: { value: string | null; unit?: string }, metricKey?: string): string {
  if (!item || item.value === null) return '—'
  if (metricKey === 'error_log_entries' && locale.value === 'en-US') return item.value
  if (item.unit === 'bytes') {
    try {
      const n = BigInt(item.value)
      for (const [scale, unit] of [[1000000000000000n, 'PB'], [1000000000000n, 'TB'], [1000000000n, 'GB'], [1000000n, 'MB']] as const) {
        if (n >= scale) return `${n / scale}.${((n % scale) * 100n / scale).toString().padStart(2, '0')} ${unit}`
      }
    } catch { return '—' }
  }
  const units: Record<string, string> = { hours: tr('monitoring.smartValue.xiaoShi'), count: tr('monitoring.smartValue.ci'), minutes: tr('monitoring.smartValue.fenZhong'), bytes: 'B', bitmask: '' }
  return `${item.value} ${units[item.unit ?? ''] ?? item.unit ?? ''}`.trim()
}
