import { tr } from '@/i18n'

import { computed, nextTick, ref } from 'vue'
import { type FormInstance, type FormItemRule } from 'element-plus'
import { confirmDialog } from '@/utils/dialogs'

export function requiredText(label: string | (() => string)): FormItemRule {
  return {
    required: true,
    whitespace: true,
    get message() { return tr('common.forms.enter', { label: typeof label === 'function' ? label() : label }) },
    trigger: 'blur',
  }
}

export async function validateAndFocus(form?: FormInstance): Promise<boolean> {
  if (!form) return false
  try {
    await form.validate()
    return true
  } catch {
    await nextTick()
    const field = (form.$el as HTMLElement).querySelector<HTMLElement>('.el-form-item.is-error')
    field?.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
    field?.querySelector<HTMLElement>('input, textarea, button, [tabindex="0"]')?.focus({ preventScroll: true })
    return false
  }
}

export function useDraft(value: () => unknown) {
  const saved = ref('')
  return {
    dirty: computed(() => saved.value !== JSON.stringify(value())),
    capture: () => { saved.value = JSON.stringify(value()) },
  }
}

export async function canDiscard(dirty: boolean, busy = false): Promise<boolean> {
  if (busy) return false
  if (!dirty) return true
  return confirmDialog('', tr('common.forms.fangQiWeiSaveDeEdit'), {
    confirmButtonText: tr('common.forms.fangQiEdit'),
    cancelButtonText: tr('common.forms.jiXuEdit'),
    closeOnClickModal: false,
    type: 'warning',
    tone: 'danger',
  }).then(() => true, () => false)
}

function formFailure(error: unknown) {
  return error as { code?: string; config?: { method?: string }; response?: { data?: { error?: unknown; code?: string } } } | undefined
}

export function isAgentUpdating(error: unknown): boolean {
  return formFailure(error)?.response?.data?.code === 'agent_updating'
}

export function hasFormErrorDetail(error: unknown): boolean {
  const failure = formFailure(error)
  if (failure?.response?.data?.code === 'outcome_unknown') return false
  const detail = failure?.response?.data?.error
  return isAgentUpdating(error) || (typeof detail === 'string' && !!detail.trim())
}

// Pass an empty fallback when the dialog title already describes the failure.
export function formError(error: unknown, fallback?: string): string {
  const failure = formFailure(error)
  if (isAgentUpdating(error)) return tr('common.forms.agentUpdating')
  if (failure?.response?.data?.code === 'outcome_unknown') return fallback || tr('common.forms.unknownOutcome')
  if (failure?.response?.data?.code === 'grant_conflict') return tr('account.usersView.grantConflict')
  const detail = failure?.response?.data?.error
  if (typeof detail === 'string' && detail.trim()) return detail
  // Read errors already describe the failure. Writes may need a specific recovery step.
  const method = failure?.config?.method?.toLowerCase()
  const hint = method === 'get' || method === 'head' ? '' : fallback ?? ''
  if (failure?.code === 'ETIMEDOUT' || failure?.code === 'ECONNABORTED') return tr('common.forms.requestTimeout', { fallback: hint }).trimEnd()
  if (failure?.code === 'ERR_NETWORK') return tr('common.forms.wangLuoConnectionFailed', { fallback: hint }).trimEnd()
  return fallback ?? tr('common.forms.requestFailed')
}
