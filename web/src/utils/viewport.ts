import { onBeforeUnmount, onMounted, ref } from 'vue'

export function useMediaQuery(query: string) {
  const media = typeof window === 'undefined' ? undefined : window.matchMedia?.(query)
  const matches = ref(media?.matches ?? false)
  const update = () => { matches.value = media?.matches ?? false }
  onMounted(() => media?.addEventListener('change', update))
  onBeforeUnmount(() => media?.removeEventListener('change', update))
  return matches
}

export function containTabFocus(event: KeyboardEvent, panel: HTMLElement | undefined, toggle?: HTMLElement) {
  if (event.key !== 'Tab' || !panel) return
  const controls = Array.from(panel.querySelectorAll<HTMLElement>(
    'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex="0"]',
  )).filter((element) => element.getClientRects().length > 0)
  const first = controls[0]
  const last = controls[controls.length - 1]
  let next: HTMLElement | undefined
  if (toggle && document.activeElement === toggle) {
    next = event.shiftKey ? last : first
  } else if (event.shiftKey && document.activeElement === first) {
    next = toggle ?? last
  } else if (!event.shiftKey && document.activeElement === last) {
    next = toggle ?? first
  }
  if (next) {
    event.preventDefault()
    next.focus()
  }
}
