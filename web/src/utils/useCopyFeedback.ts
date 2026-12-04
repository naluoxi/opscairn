import { onBeforeUnmount, ref } from 'vue'
import { copyWithSelection } from './copyWithSelection'

export function useCopyFeedback({ selectionFirst = false } = {}) {
  const state = ref<'idle' | 'copied' | 'failed'>('idle')
  let attempt = 0
  let timer: ReturnType<typeof setTimeout> | undefined

  function reset() {
    attempt++
    clearTimeout(timer)
    state.value = 'idle'
  }

  async function copy(text: string, fallbackContainer?: HTMLElement) {
    reset()
    const current = attempt
    try {
      if (selectionFirst) {
        await copyWithSelection(text)
      } else if (!navigator.clipboard && fallbackContainer) {
        const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null
        const source = document.createElement('textarea')
        source.value = text
        source.readOnly = true
        source.tabIndex = -1
        Object.assign(source.style, { position: 'fixed', width: '1px', height: '1px', opacity: '0' })
        fallbackContainer.append(source)
        try {
          source.focus({ preventScroll: true })
          source.select()
          if (document.activeElement !== source || source.selectionEnd !== text.length || !document.execCommand('copy')) {
            throw new Error('Clipboard unavailable')
          }
        } finally {
          source.remove()
          previous?.focus({ preventScroll: true })
        }
      } else {
        await navigator.clipboard.writeText(text)
      }
    } catch {
      if (current === attempt) state.value = 'failed'
      return
    }
    if (current !== attempt) return
    state.value = 'copied'
    timer = setTimeout(reset, 1600)
  }

  onBeforeUnmount(reset)
  return { state, copy, reset }
}
