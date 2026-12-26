import type { Directive, DirectiveBinding } from 'vue'

type RevealKey = string | number | boolean | undefined
type SharedPanel = (container: HTMLElement) => HTMLElement | undefined
type Value = { key: RevealKey; ready?: boolean } | undefined
interface Pane {
  key: RevealKey
  kind: 'page' | 'content'
  snapshot: HTMLElement
  target: Element
  pending: boolean
}

const running = new WeakMap<Element, Animation>()
const midpoint = 0.65
let activeCrossfade: ViewTransition | undefined

export function waitForCrossfade() {
  return activeCrossfade?.finished
}

function motionAllowed(reduced: MediaQueryList) {
  // Shared panes and teleported dialogs can also run in the workspace.
  return !reduced.matches && !document.hidden && !document.documentElement.classList.contains('workspace-theme')
}

// View-transition layers sit above the normal clipping and stacking contexts.
// Use the new bounds so a shorter dialog doesn't expose old rows over its footer.
function snapshotInsets(target: Element) {
  const box = target.closest('.app-main, .el-dialog__body, .el-drawer__body')?.getBoundingClientRect()
  if (box) {
    return [box.top, window.innerWidth - box.right, window.innerHeight - box.bottom, box.left]
      .map(value => Math.max(0, value) + 'px').join(' ')
  }
  const header = target.closest('.public-monitor')?.querySelector('.public-topbar')
  return (header?.getBoundingClientRect().bottom ?? 0) + 'px 0 0'
}

// The browser keeps just the outgoing pixels. Vue can reuse the same element,
// switch tab panes or replace the route without mounting a second live view.
function crossfade(previous: Pane, current: () => Pane | undefined, shared?: SharedPanel) {
  const root = document.documentElement
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
  const source = previous.snapshot
  if (!document.startViewTransition || !previous.target.isConnected || !motionAllowed(reduced)) return

  const oldPanel = shared?.(source)
  let newPanel: HTMLElement | undefined
  let destination: Element | undefined
  return new Promise<void>(resume => {
    const transition = document.startViewTransition(async () => {
      source.removeAttribute('data-oc-snapshot')
      oldPanel?.removeAttribute('data-oc-shared')
      resume()
      // Let the awaiting action, router guards, Vue patch and scroll restoration
      // drain their microtasks. Never freeze rendering for data or another frame.
      await new Promise(resolve => setTimeout(resolve, 0))
      const next = current()
      if (activeCrossfade !== transition || !motionAllowed(reduced)) return skip()
      if (!next || next === previous || !next.target.isConnected) return skip()
      destination = next.snapshot
      if (oldPanel) {
        newPanel = shared?.(next.snapshot)
        newPanel?.setAttribute('data-oc-shared', '')
      }
      root.style.setProperty('--oc-crossfade-insets', snapshotInsets(destination))
      destination.setAttribute('data-oc-snapshot', 'incoming')
    })
    // The browser takes its first snapshot on the next rendering opportunity.
    root.classList.add('oc-crossfade')
    source.setAttribute('data-oc-snapshot', 'outgoing')
    oldPanel?.setAttribute('data-oc-shared', '')
    const skip = () => transition.skipTransition()
    activeCrossfade = transition
    reduced.addEventListener('change', skip)
    document.addEventListener('visibilitychange', skip)
    function cleanup() {
      reduced.removeEventListener('change', skip)
      document.removeEventListener('visibilitychange', skip)
      newPanel?.removeAttribute('data-oc-shared')
      if (activeCrossfade !== transition) return
      activeCrossfade = undefined
      destination?.removeAttribute('data-oc-snapshot')
      root.classList.remove('oc-crossfade')
      root.style.removeProperty('--oc-crossfade-insets')
    }
    // A browser can skip or reject capture, e.g. when the viewport changes.
    transition.ready.catch(() => {})
    transition.finished.then(cleanup, cleanup)
  }).catch(() => {}) // Failure to start a transition must not block navigation.
}

function animate({ target, kind }: Pane, leaving: boolean) {
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
  if (!motionAllowed(reduced)) return

  // Never multiply the opacity of a page and a panel inside it.
  const parent = target.parentElement?.closest('[data-oc-revealing]')
  if (parent?.getAttribute('data-oc-revealing') === 'leave') return
  if (parent) running.get(parent)?.cancel()
  for (const child of target.querySelectorAll('[data-oc-revealing]')) {
    running.get(child)?.cancel()
  }

  const previous = running.get(target)
  const start = previous && leaving ? Number(getComputedStyle(target).opacity) : 1
  previous?.cancel()
  const phase = leaving ? 'leave' : 'reveal'
  const animation = target.animate(
    leaving ? [{ opacity: start }, { opacity: midpoint }] : [{ opacity: midpoint }, { opacity: 1 }],
    {
      id: 'oc-' + phase + '-' + kind,
      duration: leaving ? 150 : 200,
      // Smoothstep brings both fades to zero velocity at the content swap.
      easing: 'cubic-bezier(0.333, 0, 0.667, 1)',
      fill: leaving ? 'forwards' : 'none',
    },
  )
  running.set(target, animation)
  target.setAttribute('data-oc-revealing', phase)
  const stop = () => animation.cancel()
  reduced.addEventListener('change', stop)
  document.addEventListener('visibilitychange', stop)
  animation.onfinish = animation.oncancel = () => {
    reduced.removeEventListener('change', stop)
    document.removeEventListener('visibilitychange', stop)
    if (running.get(target) === animation) {
      running.delete(target)
      target.removeAttribute('data-oc-revealing')
    }
  }
  return animation
}

// One instance per switching region, including groups of mutually exclusive tab panes.
export function useReveal() {
  const panes = new WeakMap<HTMLElement, Pane>()
  let active: Pane | undefined
  let outgoing: Animation | undefined

  function cancelFade() {
    if (active?.snapshot.hasAttribute('data-oc-snapshot')) activeCrossfade?.skipTransition()
    outgoing?.cancel()
    outgoing = undefined
  }

  // Start only after navigation checks and any staged data are ready. Keep the
  // final frame until Vue commits the new key, even if it reuses the same node.
  async function fadeOut(overlap = true, shared?: SharedPanel) {
    const previous = active
    if (previous) activeCrossfade?.skipTransition()
    const animation = previous && animate(previous, true)
    cancelFade()
    if (!previous || !animation) return true
    outgoing = animation
    await animation.finished.catch(() => {})
    if (overlap && outgoing === animation && animation.playState === 'finished' && !activeCrossfade) {
      await crossfade(previous, () => active, shared)
    }
    return outgoing === animation
  }

  function update(element: HTMLElement, { value, arg, modifiers }: DirectiveBinding<Value>) {
    const { key, ready } = value ?? {}
    let pane = panes.get(element)
    if (!pane || key !== pane.key) {
      if (pane) {
        cancelFade()
        if (active === pane) active = undefined
        running.get(pane.target)?.cancel()
      }
      // Capture the fixed scrollport so arriving data can't resize the transition
      // layer. Fade only the routed child, keeping the underlying canvas opaque.
      const target = modifiers.child ? element.firstElementChild : element
      if (!target) return
      pane = { key, kind: arg === 'page' ? 'page' : 'content', snapshot: element, target, pending: !!pane || !modifiers.change }
      panes.set(element, pane)
    }
    if (ready === false) return
    active = pane
    if (pane.pending) {
      pane.pending = false
      animate(pane, false)
    }
  }

  const vReveal: Directive<HTMLElement, Value> = {
    mounted: update,
    updated: update,
    beforeUnmount(element) {
      const pane = panes.get(element)
      if (!pane) return
      if (active === pane) {
        cancelFade()
        active = undefined
      }
      running.get(pane.target)?.cancel()
      panes.delete(element)
    },
  }
  return { vReveal, fadeOut, cancelFade }
}
