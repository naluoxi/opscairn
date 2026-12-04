import { locale, tr } from '@/i18n'

import type { AIModel, ReasoningCapabilities, ReasoningRange } from '@/apis/ai'

export interface ReasoningSetting {
  reasoning: string
  thinking_budget: number
}

export function numericSetting(value: number | null | undefined): ReasoningSetting {
  return { reasoning: value == null ? '' : String(value), thinking_budget: 0 }
}

export function budgetSetting(value: number | null | undefined): ReasoningSetting {
  return { reasoning: '', thinking_budget: value ?? 0 }
}

export const namedEfforts = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra']
export const anthropicEfforts = ['low', 'medium', 'high', 'max']

export function emptyCapabilities(): ReasoningCapabilities {
  return {
    named_efforts: [],
    supports_none: false,
    supports_adaptive: false,
    numeric_range: null,
    budget_range: null,
  }
}

// A missing declaration retains the historical protocol-level compatibility path.
// These options are not a claim that a provider has verified support.
export function capabilitiesFor(model: AIModel): ReasoningCapabilities {
  if (model.reasoning_capabilities != null) {
    return {
      ...emptyCapabilities(),
      ...model.reasoning_capabilities,
      named_efforts: model.reasoning_capabilities.named_efforts ?? [],
    }
  }
  const anthropic = model.protocol === 'anthropic'
  return {
    named_efforts: anthropic ? anthropicEfforts : namedEfforts,
    supports_none: true,
    supports_adaptive: anthropic,
    numeric_range:
      !anthropic && model.effort_format === 'numeric' ? { min: 1, max: 100 } : null,
    budget_range:
      anthropic && model.max_output_tokens > 1024
        ? { min: 1024, max: model.max_output_tokens - 1 }
        : null,
  }
}

export function effortLabel(value: string): string {
  const labels: Record<string, string> = {
    '': tr('ai.reasoning.fuWuShangDefault'),
    none: tr('ai.reasoning.guanBiSiKao'),
    adaptive: tr('ai.reasoning.ziShiYing'),
    minimal: tr('ai.reasoning.jiDi'),
    low: tr('ai.reasoning.di'),
    medium: tr('ai.reasoning.zhong'),
    high: tr('ai.reasoning.gao'),
    xhigh: tr('ai.reasoning.jiGao'),
    max: 'Max',
    ultra: 'Ultra',
  }
  return labels[value] ?? value
}

export function settingLabel(setting: ReasoningSetting): string {
  if (setting.thinking_budget) return tr('ai.reasoning.yuSuanTokens', { date: setting.thinking_budget.toLocaleString(locale.value) })
  if (/^\d+$/.test(setting.reasoning)) return tr('ai.reasoning.shuZhiQiangDu', { reasoning: setting.reasoning })
  return effortLabel(setting.reasoning)
}

function within(value: number, range: ReasoningRange | null): boolean {
  return !!range && Number.isInteger(value) && value >= range.min && value <= range.max
}

export function settingIssue(model: AIModel | undefined, setting: ReasoningSetting): string {
  if (!model) return tr('ai.reasoning.chooseModel')
  const caps = capabilitiesFor(model)
  if (setting.thinking_budget !== 0) {
    if (setting.reasoning || model.protocol !== 'anthropic') {
      return tr('ai.reasoning.shouDongYuSuanBuNengShiShiYong')
    }
    if (
      !within(setting.thinking_budget, caps.budget_range) ||
      setting.thinking_budget >= model.max_output_tokens
    ) {
      return tr('ai.reasoning.currentShouDongYuSuanBuQingAgainChoose')
    }
    return ''
  }
  if (setting.reasoning === '') return ''
  if (setting.reasoning === 'none') return caps.supports_none ? '' : tr('ai.reasoning.ciModelWeiShengMingZhiBiSiKao')
  if (setting.reasoning === 'adaptive') {
    return model.protocol === 'anthropic' && caps.supports_adaptive ? '' : tr('ai.reasoning.ciModelWeiShengMingZhiYingSiKao')
  }
  if (/^\d+$/.test(setting.reasoning)) {
    const allowed = model.protocol !== 'anthropic' &&
      model.effort_format === 'numeric' &&
      within(Number(setting.reasoning), caps.numeric_range)
    return allowed ? '' : tr('ai.reasoning.currentShuZhiQiangDuBuQingAgainChoose')
  }
  return caps.named_efforts.includes(setting.reasoning) ? '' : tr('ai.reasoning.ciModelWeiShengMingZhiQingAgainChoose')
}

function reasoningStorageKey(actor: string, model: AIModel): string {
  return 'opscairn.ai.reasoning.' + JSON.stringify([actor, model.id])
}

export function restoreReasoningSetting(actor: string | undefined, model: AIModel | undefined): ReasoningSetting {
  if (actor && actor !== '0' && model) {
    try {
      const raw = window.localStorage.getItem(reasoningStorageKey(actor, model))
      const saved = raw === null ? null : JSON.parse(raw)
      if (
        typeof saved?.reasoning === 'string' &&
        Number.isSafeInteger(saved.thinking_budget) &&
        !settingIssue(model, saved)
      ) {
        return { reasoning: saved.reasoning, thinking_budget: saved.thinking_budget }
      }
    } catch {
      // A new chat can use the provider's default even when storage cannot be read.
    }
  }
  return { reasoning: '', thinking_budget: 0 }
}

export function rememberReasoningSetting(actor: string | undefined, model: AIModel | undefined, setting: ReasoningSetting) {
  if (!actor || actor === '0' || !model || settingIssue(model, setting)) return
  try {
    window.localStorage.setItem(reasoningStorageKey(actor, model), JSON.stringify(setting))
  } catch {
    // An unavailable preference store does not change the current selection.
  }
}

export function switchSetting(
  previous: AIModel | undefined,
  next: AIModel,
  setting: ReasoningSetting,
) {
  const isDefault = setting.reasoning === '' && setting.thinking_budget === 0
  const sameSemantics = previous?.protocol === next.protocol &&
    (!/^\d+$/.test(setting.reasoning) || previous.effort_format === next.effort_format)
  if (isDefault || (sameSemantics && !settingIssue(next, setting))) {
    return { setting: { ...setting }, reset: false }
  }
  return { setting: { reasoning: '', thinking_budget: 0 }, reset: true }
}

export function capabilityIssue(
  model: Pick<AIModel, 'protocol' | 'effort_format' | 'max_output_tokens' | 'reasoning_capabilities'>,
): string {
  const caps = model.reasoning_capabilities
  if (caps == null) return ''
  const allowed = model.protocol === 'anthropic' ? anthropicEfforts : namedEfforts
  const efforts = caps.named_efforts ?? []
  if (efforts.some(value => !allowed.includes(value))) return tr('ai.reasoning.suoXuanXieYiUnsupportedShengMingDangWei')
  if (new Set(efforts).size !== efforts.length) return tr('ai.reasoning.mingMingDangWeiBuNengZhongFu')
  const rangeValid = (range: ReasoningRange) =>
    Number.isInteger(range.min) && Number.isInteger(range.max) && range.min <= range.max
  if (caps.numeric_range && (
    model.protocol === 'anthropic' || model.effort_format !== 'numeric' ||
    !rangeValid(caps.numeric_range) || caps.numeric_range.min < 1 || caps.numeric_range.max > 100
  )) {
    return tr('ai.reasoning.shuZhiQiangDuXuYaoZuiDaZhi')
  }
  if ((caps.supports_adaptive || caps.budget_range) && model.protocol !== 'anthropic') {
    return tr('ai.reasoning.ziShiYingYuShouDongAnthropicXieYi')
  }
  if (caps.budget_range && (
    !rangeValid(caps.budget_range) || caps.budget_range.min < 1024 ||
    caps.budget_range.max >= model.max_output_tokens
  )) {
    return tr('ai.reasoning.shouDongYuSuanFanWeiZuiDaZhi')
  }
  return ''
}
