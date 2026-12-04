import { locale, tr } from './i18n'

export const resourceMetrics = [
  { key: 'cpu', label: () => 'CPU', color: 'var(--oc-primary)' },
  { key: 'memory', label: () => tr('monitoring.monitoringView.neiCun'), color: 'var(--oc-success)' },
  { key: 'disk', label: () => tr('monitoring.dashboardView.ciPan'), color: '#a27439' },
] as const

export function reportTime(at?: string) {
  return at ? new Date(at).toLocaleString(locale.value, { dateStyle: 'short', timeStyle: 'medium' }) : '—'
}
