import { locale, tr } from '@/i18n'

import type { AlertDelivery, AlertEvent, AlertKind, AlertRule } from '@/apis/alerts'

export const alertKinds: Array<{ value: AlertKind; label: string }> = [
  { value: 'agent_data_timeout', get label() { return tr('alerts.alertPresentation.agentShuJuTimeout') } },
  { value: 'cpu', get label() { return tr('alerts.alertPresentation.cpuShiYongLu') } },
  { value: 'memory', get label() { return tr('alerts.alertPresentation.neiCunShiYongLu') } },
  { value: 'root_disk', get label() { return tr('alerts.alertPresentation.genCiPanShiYongLu') } },
  { value: 'smart_health', get label() { return tr('alerts.alertPresentation.ciPanZongTiJianKang') } },
  { value: 'smart_temperature', get label() { return tr('alerts.alertPresentation.ciPanWenDu') } },
  { value: 'smart_media_errors', get label() { return tr('alerts.alertPresentation.meiTiErrorZengZhang') } },
  { value: 'smart_reallocated', get label() { return tr('alerts.alertPresentation.zhongYingSheShanQuZengZhang') } },
  { value: 'smart_pending_sectors', get label() { return tr('alerts.alertPresentation.daiYingSheShanQuZengZhang') } },
  { value: 'smart_uncorrectable', get label() { return tr('alerts.alertPresentation.buKeXiaoZhengShanQuZengZhang') } },
  { value: 'smart_crc', get label() { return tr('alerts.alertPresentation.crcErrorZengZhang') } },
  { value: 'smart_life', get label() { return tr('alerts.alertPresentation.canKaoShengYuShouMing') } },
  { value: 'smart_spare', get label() { return tr('alerts.alertPresentation.availableBeiYongSpace') } },
  { value: 'smart_self_test', get label() { return tr('alerts.alertPresentation.zuiJinZiJianFailed') } },
]

export function alertKindLabel(kind: string): string {
  return alertKinds.find((item) => item.value === kind)?.label ?? tr('alerts.alertPresentation.unknownAlert')
}

export function alertUnit(kind: AlertKind): string {
  if (kind === 'agent_data_timeout') return tr('alerts.alertPresentation.miao')
  if (kind === 'smart_temperature') return '°C'
  if (kind === 'smart_health' || kind === 'smart_self_test') return ''
  if (kind.startsWith('smart_') && kind !== 'smart_life' && kind !== 'smart_spare') return tr('alerts.alertPresentation.ci')
  return '%'
}

export function smartRuleLimits(kind: AlertKind): { min: number; max: number } {
  if (kind === 'agent_data_timeout') return { min: 10, max: 3600 }
  if (kind === 'smart_temperature') return { min: 0, max: 200 }
  if (kind === 'smart_health' || kind === 'smart_self_test') return { min: 1, max: 1 }
  if (kind.startsWith('smart_') && kind !== 'smart_life' && kind !== 'smart_spare') return { min: 1, max: 1e9 }
  return { min: 0, max: 100 }
}

export function alertEventValue(event: AlertEvent): string {
  if (event.exact_value === undefined) return alertValue(event.kind, event.value)
  if (event.kind === 'smart_health') return event.exact_value === '0' ? tr('alerts.alertPresentation.jianKang') : tr('alerts.alertPresentation.yiChang')
  if (event.kind === 'smart_self_test') return event.exact_value === '0' ? tr('alerts.alertPresentation.tongGuo') : tr('alerts.alertPresentation.failed')
  return `${event.exact_value} ${alertUnit(event.kind)}`.trim()
}

export function alertBinary(kind: AlertKind): boolean {
  return kind === 'smart_health' || kind === 'smart_self_test'
}

export function alertGrowth(kind: AlertKind): boolean {
  return kind.startsWith('smart_') && !alertBinary(kind) && !['smart_temperature', 'smart_life', 'smart_spare'].includes(kind)
}

export function alertRecovery(rule: AlertRule): string {
  return alertGrowth(rule.kind) ? tr('alerts.alertPresentation.lianXuLiangCiWuZengZhang') : alertValue(rule.kind, rule.recovery_threshold)
}

export function alertValue(kind: AlertKind, value: number | null): string {
  if (value === null || !Number.isFinite(value)) return '—'
  if (kind === 'smart_health') return value === 0 ? tr('alerts.alertPresentation.mingQueZhengChang') : tr('alerts.alertPresentation.jianKangYiChang')
  if (kind === 'smart_self_test') return value === 0 ? tr('alerts.alertPresentation.ziJianTongGuo') : tr('alerts.alertPresentation.ziJianFailed')
  return `${Number(value.toFixed(1))}${kind === 'agent_data_timeout' ? tr('alerts.alertPresentation.miao2') : alertUnit(kind)}`
}

export function alertPhase(event: AlertEvent): string {
  return { firing: tr('alerts.alertPresentation.chuFa'), recovered: tr('alerts.alertPresentation.restore'), closed: tr('alerts.alertPresentation.close') }[event.phase] ?? tr('alerts.alertPresentation.unknownShiJian')
}

export function alertIncidentState(state: string): string {
  const labels: Record<string, string> = { active: tr('alerts.alertPresentation.alertZhong'), recovered: tr('alerts.alertPresentation.yiRestore'), closed: tr('alerts.alertPresentation.yiGuanBi') }
  return labels[state] ?? tr('alerts.alertPresentation.unknownStatus')
}

export function alertReason(reason: string, kind?: AlertKind): string {
  if (reason === 'recovered' && kind?.startsWith('smart_') && !['smart_health', 'smart_self_test', 'smart_temperature', 'smart_life', 'smart_spare'].includes(kind)) return tr('alerts.alertPresentation.zengZhangYiTingZhi')
  const labels: Record<string, string> = {
    threshold_exceeded: tr('alerts.alertPresentation.chaoGuoYuZhi'),
    maintenance_ended: tr('alerts.alertPresentation.weiHuJieShuHouRengYiChang'),
    data_timeout: tr('alerts.alertPresentation.weiShouDaoXinCaiYang'),
    recovered: tr('alerts.alertPresentation.restoreZhengChang'),
    policy_changed: tr('alerts.alertPresentation.ruleYiGengGai'),
    source_changed: tr('alerts.alertPresentation.agentYiGengHuan'),
    source_removed: tr('alerts.alertPresentation.agentYiYiChu'),
  }
  return labels[reason] ?? tr('alerts.alertPresentation.statusYiBianHua')
}

export type AlertRuleField = 'threshold' | 'recovery_threshold' | 'hold_seconds'

export function alertRuleError(rule: AlertRule, field?: AlertRuleField): string {
  if (rule.kind.startsWith('smart_')) {
    const low = rule.kind === 'smart_life' || rule.kind === 'smart_spare'
    const binary = alertBinary(rule.kind)
    const growth = alertGrowth(rule.kind)
    const limits = smartRuleLimits(rule.kind)
    if ((!field || field === 'threshold') && (
      !Number.isFinite(rule.threshold) || rule.threshold < limits.min || rule.threshold > limits.max ||
      (growth && !Number.isInteger(rule.threshold)) || (!low && rule.threshold === 0) || (low && rule.threshold === 100)
    )) return tr('alerts.alertPresentation.chuFaYuZhiWuXiao')
    const recoveryInvalid = !Number.isFinite(rule.recovery_threshold) || (
      binary || growth ? rule.recovery_threshold !== 0 : low
        ? rule.recovery_threshold <= rule.threshold || rule.recovery_threshold > 100
        : rule.recovery_threshold < 0 || rule.recovery_threshold >= rule.threshold
    )
    if ((!field || field === 'recovery_threshold') && recoveryInvalid) {
      return low ? tr('alerts.alertPresentation.restoreYuZhiXuGaoYuChaoGuo100') : tr('alerts.alertPresentation.restoreYuZhiWuXiao')
    }
    if ((!field || field === 'hold_seconds') && (
      !Number.isInteger(rule.hold_seconds) || rule.hold_seconds < 0 || rule.hold_seconds > 3600
    )) return tr('alerts.alertPresentation.chiXuTimeXuWei0DeZhengShu')
    return ''
  }
  const timeout = rule.kind === 'agent_data_timeout'
  const minimum = timeout ? 10 : 0
  const maximum = timeout ? 3600 : 100
  if (
    (!field || field === 'threshold') &&
    (!Number.isFinite(rule.threshold) || rule.threshold < minimum || rule.threshold > maximum || (!timeout && rule.threshold === 0))
  ) {
    return timeout ? tr('alerts.alertPresentation.chuFaYuZhiXuWei103600Miao') : tr('alerts.alertPresentation.chuFaYuZhiXuDaChaoGuo100')
  }
  if (
    (!field || field === 'recovery_threshold') &&
    (!Number.isFinite(rule.recovery_threshold) || rule.recovery_threshold < (timeout ? 1 : 0) || rule.recovery_threshold >= rule.threshold)
  ) {
    return timeout ? tr('alerts.alertPresentation.restoreYuZhiXuZhiShaoFaYuZhi') : tr('alerts.alertPresentation.restoreYuZhiXuZhiShaoFaYuZhi2')
  }
  if (
    (!field || field === 'hold_seconds') &&
    (!Number.isInteger(rule.hold_seconds) || rule.hold_seconds < 0 || rule.hold_seconds > 3600)
  ) {
    return tr('alerts.alertPresentation.chiXuTimeXuWei0DeZhengShu')
  }
  return ''
}

export function deliveryState(status: AlertDelivery['status']): string {
  return { pending: tr('alerts.alertPresentation.dengDaiFaSong'), sending: tr('alerts.alertPresentation.faSongZhong'), delivered: tr('alerts.alertPresentation.yiFaSong'), failed: tr('alerts.alertPresentation.faSongFailed'), cancelled: tr('alerts.alertPresentation.cancelled') }[status] ?? tr('alerts.alertPresentation.unknownStatus')
}

export function deliveryCode(code: string): string {
  const labels: Record<string, string> = {
    config_changed: tr('alerts.alertPresentation.notificationConfigYiGengGai'),
    maintenance: tr('alerts.alertPresentation.weiHuJingMo'),
    disabled: tr('alerts.alertPresentation.webhookYiTingYong'),
    credential_unavailable: tr('alerts.alertPresentation.gongXiangLingPaiUnavailable'),
    invalid_config: tr('alerts.alertPresentation.notificationConfigWuXiao'),
    storage_error: tr('alerts.alertPresentation.notificationStatusZanUnavailable'),
    timeout: tr('alerts.alertPresentation.requestTimeout'),
    connect_failed: tr('alerts.alertPresentation.cannotConnectionJieShouDuan'),
    tls_failed: tr('alerts.alertPresentation.tlsXiaoYanFailed'),
    http_4xx: tr('alerts.alertPresentation.jieShouDuanJuJueRequest'),
    http_5xx: tr('alerts.alertPresentation.jieShouDuanFuWuYiChang'),
    redirect_rejected: tr('alerts.alertPresentation.jieShouDuanReturnZhongDingXiang'),
    unexpected_status: tr('alerts.alertPresentation.jieShouDuanReturnYiChangStatus'),
    retry_exhausted: tr('alerts.alertPresentation.zhongShiCiShuYiYongWan'),
  }
  return labels[code] ?? tr('alerts.alertPresentation.faSongFailed')
}

export function alertTime(value?: string | null): string {
  return value ? new Date(value).toLocaleString(locale.value, { hour12: false }) : '—'
}
