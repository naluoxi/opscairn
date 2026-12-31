import { nextTick, ref, watch, type Ref } from 'vue'

function bottom(pane: HTMLElement) {
  return Math.max(0, pane.scrollHeight - pane.clientHeight)
}

export function useChatScroll(pane: Ref<HTMLElement | undefined>, thread: Ref<HTMLElement | undefined>) {
  const showJump = ref(false)
  let frame = 0
  let pinned = true

  function cancel() {
    if (frame) cancelAnimationFrame(frame)
    frame = 0
  }

  function measure() {
    const node = pane.value
    if (!node || frame) return
    const distance = bottom(node) - node.scrollTop
    pinned = distance <= 2
    // Hysteresis keeps a growing line or a resizing composer from toggling the control.
    showJump.value = distance > (showJump.value ? 32 : 80)
  }

  watch([pane, thread], ([node, content], _, cleanup) => {
    showJump.value = false
    if (!node || !content) return
    measure()
    const observer = new ResizeObserver(() => {
      if (pinned && !frame) node.scrollTop = bottom(node)
      measure()
    })
    observer.observe(content)
    observer.observe(node)
    const interrupt = () => {
      cancel()
      measure()
    }
    node.addEventListener('scroll', measure, { passive: true })
    const interrupts = ['wheel', 'touchstart', 'pointerdown', 'keydown']
    for (const event of interrupts) node.addEventListener(event, interrupt, { passive: true })
    cleanup(() => {
      cancel()
      observer.disconnect()
      node.removeEventListener('scroll', measure)
      for (const event of interrupts) node.removeEventListener(event, interrupt)
    })
  }, { flush: 'post' })

  // Initial positioning and streaming updates must never start a smooth scroll.
  async function scrollToEnd(force = true) {
    const node = pane.value
    if (!force && (frame || (node && bottom(node) - node.scrollTop > 2))) return
    await nextTick()
    if (pane.value && !frame && (force || pinned)) {
      pane.value.scrollTop = bottom(pane.value)
      measure()
    }
  }

  function jumpToEnd(event: MouseEvent) {
    const node = pane.value
    if (!node || frame) return
    // Keep keyboard focus on the transcript when the button disappears.
    if (event.detail === 0) node.focus({ preventScroll: true })
    if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      void scrollToEnd()
      return
    }
    const start = node.scrollTop
    const duration = Math.min(620, 320 + (bottom(node) - start) * 0.12)
    const began = performance.now()
    const step = (now: number) => {
      const progress = Math.min(1, Math.max(0, (now - began) / duration))
      const eased = progress * progress * (3 - 2 * progress)
      // Re-read the destination without restarting the animation on each delta.
      node.scrollTop = start + (bottom(node) - start) * eased
      frame = progress < 1 ? requestAnimationFrame(step) : 0
      if (!frame) measure()
    }
    frame = requestAnimationFrame(step)
  }

  return { scrollToEnd, showJump, jumpToEnd }
}
