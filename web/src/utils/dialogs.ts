import { tr } from '@/i18n'

import { onScopeDispose, ref, shallowRef } from 'vue'

interface ServerIdentity {
  previous: string
  observed: string
  algorithm?: string
}

interface DialogOptions {
  identity?: ServerIdentity
  confirmButtonText?: string
  cancelButtonText?: string
  icon?: string
  confirmIcon?: string
  type?: 'warning'
  tone?: 'primary' | 'danger'
  closeOnClickModal?: boolean
}

interface CheckboxOption {
  label: string
  warning: string
  confirmText: string
}

interface PromptOptions extends DialogOptions {
  checkbox?: CheckboxOption
  inputValue?: string
  inputPattern?: RegExp
  inputValidator?: (value: string) => boolean | string
  inputErrorMessage?: string
}

interface DialogRequest {
  key: symbol
  title: string
  message: string
  options: PromptOptions
  kind: 'alert' | 'confirm' | 'prompt'
  owner?: symbol
  resolve: (value: string) => void
  reject: (reason: 'cancel') => void
  settled: boolean
}

const queue: DialogRequest[] = []
export const activeDialog = shallowRef<DialogRequest>()
export const dialogVisible = ref(false)

function showNext() {
  if (activeDialog.value || !queue.length) return
  activeDialog.value = queue.shift()
  dialogVisible.value = true
}

function request(message: string, title: string, options: PromptOptions, kind: DialogRequest['kind'], owner?: symbol) {
  return new Promise<string>((resolve, reject) => {
    queue.push({ key: Symbol(), message, title, options, kind, owner, resolve, reject, settled: false })
    showNext()
  })
}

export function confirmDialog(message: string, title: string, options: DialogOptions = {}): Promise<void> {
  return request(message, title, options, 'confirm').then(() => {})
}

export function confirmWithCheckbox(message: string, title: string, options: DialogOptions & { checkbox: CheckboxOption }) {
  return request(message, title, options, 'confirm').then(value => value === 'checked')
}

export function useAlertDialog() {
  const owner = Symbol()
  let disposed = false
  onScopeDispose(() => {
    disposed = true
    for (let index = queue.length - 1; index >= 0; index--) {
      if (queue[index]?.owner === owner) queue.splice(index, 1)[0]?.resolve('')
    }
    if (activeDialog.value?.owner === owner) {
      finishDialog(false)
      // A page can leave before its dialog mounts and emits a close event.
      dialogClosed()
    }
  })
  return (message: string, title: string, options: DialogOptions = {}): Promise<void> =>
    disposed ? Promise.resolve() : request(message, title, options, 'alert', owner).then(() => {})
}

export function confirmServerIdentity(protocol: 'SSH' | 'RDP', review: ServerIdentity & { address: string; port: number }) {
  return confirmDialog(`${protocol} · ${review.address}:${review.port}`, tr('common.dialogs.fuWuQiShenFenFaShengBianHua'), {
    identity: { previous: review.previous, observed: review.observed, algorithm: review.algorithm },
    type: 'warning',
    confirmButtonText: tr('common.dialogs.xinRenBingConnection'),
    cancelButtonText: tr('common.dialogs.cancelConnection'),
    closeOnClickModal: false,
  })
}

export function promptDialog(message: string, title: string, options: PromptOptions = {}) {
  return request(message, title, options, 'prompt').then(value => ({ value }))
}

export function finishDialog(confirmed: boolean, value = '') {
  const current = activeDialog.value
  if (!current || current.settled) return
  current.settled = true
  dialogVisible.value = false
  if (confirmed || current.kind === 'alert') current.resolve(value)
  else current.reject('cancel')
}

export function dialogClosed() {
  activeDialog.value = undefined
  showNext()
}

export function disposeDialogs() {
  finishDialog(false)
  for (const pending of queue.splice(0)) {
    if (pending.kind === 'alert') pending.resolve('')
    else pending.reject('cancel')
  }
  activeDialog.value = undefined
}
