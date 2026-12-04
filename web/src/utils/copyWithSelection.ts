function copySelection(value: string) {
  if (typeof document.execCommand !== 'function') return false
  const previous = document.activeElement as HTMLElement | null
  const field = previous?.matches('input, textarea') ? previous as HTMLInputElement | HTMLTextAreaElement : null
  const start = field?.selectionStart
  const end = field?.selectionEnd
  const direction = field?.selectionDirection
  const selection = document.getSelection()
  const ranges = Array.from({ length: selection?.rangeCount ?? 0 }, (_, index) => selection!.getRangeAt(index).cloneRange())
  const anchor = selection?.anchorNode
  const anchorOffset = selection?.anchorOffset ?? 0
  const focus = selection?.focusNode
  const focusOffset = selection?.focusOffset ?? 0
  const { scrollX, scrollY } = window
  const source = document.createElement('textarea')
  source.readOnly = true
  source.tabIndex = -1
  source.value = value
  Object.assign(source.style, {
    position: 'fixed', top: '0', left: '0', width: '1px', height: '1px',
    opacity: '0', pointerEvents: 'none', fontSize: '16px',
  })
  if (source.value !== value) {
    // Textareas normalize CRLF. Hand the original text to the native copy event.
    source.addEventListener('copy', event => {
      if (!event.clipboardData) return
      event.clipboardData.setData('text/plain', value)
      event.preventDefault()
    })
  }
  document.body.append(source)
  try {
    source.focus({ preventScroll: true })
    source.select()
    if (source.selectionStart !== 0 || source.selectionEnd !== source.value.length) {
      source.setSelectionRange(0, source.value.length)
    }
    return document.activeElement === source && source.selectionStart === 0 &&
      source.selectionEnd === source.value.length && document.execCommand('copy')
  } catch {
    return false
  } finally {
    source.remove()
    previous?.focus?.({ preventScroll: true })
    if (field && start != null && end != null) {
      field.setSelectionRange(start, end, direction ?? undefined)
    } else if (selection) {
      if (ranges.length === 1 && anchor && focus) {
        selection.setBaseAndExtent(anchor, anchorOffset, focus, focusOffset)
      } else {
        selection.removeAllRanges()
        for (const range of ranges) selection.addRange(range)
      }
    }
    if (window.scrollX !== scrollX || window.scrollY !== scrollY) {
      window.scrollTo({ left: scrollX, top: scrollY, behavior: 'instant' })
    }
  }
}

export async function copyWithSelection(value: string) {
  if (!copySelection(value)) await navigator.clipboard.writeText(value)
}
