import { onBeforeUnmount, onMounted, shallowRef, type InjectionKey, type Ref } from 'vue'
import { clamp, dragPosition, drawerShadow, motionSettled, releaseMotion, releaseVelocity } from './drawerMotion'

export const aiHistoryDrawerKey: InjectionKey<{
  open: Ref<boolean>
  covered: Readonly<Ref<boolean>>
}> = Symbol('AI history drawer')

type Drawer = {
  layer: 'history' | 'navigation'
  panel: HTMLElement
  open: boolean
  settle: (open: boolean) => void
}

type SwipeZone = {
  surface: HTMLElement
  left?: Drawer
  right?: Drawer
}

const edge = 24
const lockDistance = 8
const directionRatio = 1.35
const slop = 6
const commitDistance = 0.3
const flingDistance = 0.07
const flingSpeed = 0.55
const protectedTargets = [
  'input', 'textarea', 'select', 'label', 'summary',
  '[contenteditable]:not([contenteditable="false"])',
  '[tabindex]:not(a[href], button, [role="button"], [role="link"])',
  '[role="slider"]', '[role="tab"]', '[role="combobox"]', '[role="listbox"]',
  '[role="spinbutton"]', '[role="checkbox"]', '[role="radio"]', '[role="switch"]',
  'pre', 'table', '.ai-markdown-table', 'iframe', 'audio[controls]', 'video',
].join(',')

function isProtected(target: Element, surface: HTMLElement) {
  if (target.closest(protectedTargets) || target.closest('[inert]')) return true
  for (let element: Element | null = target; element && element !== surface; element = element.parentElement) {
    if (element.scrollWidth > element.clientWidth &&
        /^(auto|scroll)$/.test(getComputedStyle(element).overflowX)) return true
  }
  return false
}

export function useDrawerSwipe(zoneFor: (target: Element) => SwipeZone | undefined) {
  const drag = shallowRef<{ layer: Drawer['layer']; offset: number; progress: number; shadow: number }>()
  let frame: number | undefined
  let touch: {
    id: number
    x: number
    y: number
    zone: SwipeZone
    startedAt: number
    drawer?: Drawer
    width: number
    signedSlop: number
    samples: Array<{ x: number; at: number }>
  } | undefined

  function cancel() {
    if (frame !== undefined) cancelAnimationFrame(frame)
    frame = undefined
    touch = undefined
    drag.value = undefined
  }

  function place(drawer: Drawer, width: number, position: number) {
    const progress = clamp(position / width, 0, 1)
    drag.value = { layer: drawer.layer, offset: position - width, progress, shadow: drawerShadow(progress) }
  }

  function snap(drawer: Drawer, width: number, open: boolean, velocity: number) {
    const offset = drag.value?.offset
    const end = open ? width : 0
    const finish = () => {
      cancel()
      drawer.settle(open)
    }
    if (offset === undefined || window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      finish()
      return
    }
    const motion = releaseMotion(offset + width, end, velocity, Math.abs(velocity) >= flingSpeed)
    const started = performance.now()
    function step(now: number) {
      const sample = motion(Math.max(0, now - started))
      if (motionSettled(sample, end)) {
        finish()
        return
      }
      place(drawer, width, sample.x)
      frame = requestAnimationFrame(step)
    }
    frame = requestAnimationFrame(step)
  }

  function cancelTouch() {
    const gesture = touch
    touch = undefined
    if (gesture?.drawer) snap(gesture.drawer, gesture.width, gesture.drawer.open, 0)
  }

  function start(event: TouchEvent) {
    if (frame !== undefined) return
    if (touch) {
      cancelTouch()
      return
    }
    if (event.touches.length !== 1 || !(event.target instanceof Element)) return
    const finger = event.touches[0]!
    if (finger.clientX < edge || (window.visualViewport?.scale ?? 1) > 1) return
    const zone = zoneFor(event.target)
    const selection = window.getSelection()
    if (!zone || isProtected(event.target, zone.surface) || (selection && !selection.isCollapsed)) return
    touch = {
      id: finger.identifier, x: finger.clientX, y: finger.clientY, zone,
      startedAt: event.timeStamp, width: 0, signedSlop: 0, samples: [],
    }
  }

  function move(event: TouchEvent) {
    if (!touch) return
    const finger = event.touches[0]
    if (event.touches.length !== 1 || finger?.identifier !== touch.id) return cancelTouch()
    const latest = touch.samples[touch.samples.length - 1]
    if (event.timeStamp <= (latest?.at ?? touch.startedAt)) return
    const dx = finger.clientX - touch.x
    const dy = Math.abs(finger.clientY - touch.y)
    if (!touch.drawer) {
      if (dy >= lockDistance && dy > Math.abs(dx) / directionRatio) return cancel()
      if (Math.abs(dx) < lockDistance || Math.abs(dx) < dy * directionRatio) return
      const selection = window.getSelection()
      if (selection && !selection.isCollapsed) return cancel()
      const drawer = dx > 0 ? touch.zone.right : touch.zone.left
      if (!drawer) return cancel()
      touch.drawer = drawer
      touch.width = drawer.panel.getBoundingClientRect().width
      if (!touch.width) return cancel()
      touch.signedSlop = Math.sign(dx) * slop
      touch.samples.push({ x: drawer.open ? touch.width : 0, at: touch.startedAt })
    }
    if (event.cancelable) event.preventDefault()
    const origin = touch.drawer.open ? touch.width : 0
    const position = dragPosition(origin + dx - touch.signedSlop, touch.width)
    if (latest?.x === position) return
    place(touch.drawer, touch.width, position)
    touch.samples = touch.samples.filter(sample => event.timeStamp - sample.at <= 90)
    touch.samples.push({ x: position, at: event.timeStamp })
  }

  function end(event: TouchEvent) {
    const gesture = touch
    const finger = event.changedTouches[0]
    if (event.touches.length || finger?.identifier !== gesture?.id) return cancelTouch()
    touch = undefined
    const drawer = gesture?.drawer
    const offset = drag.value?.offset
    if (!gesture || !drawer || !finger || offset === undefined) return
    if (event.cancelable) event.preventDefault()
    const velocity = releaseVelocity(gesture.samples, event.timeStamp)
    const distance = drawer.open ? -offset : gesture.width + offset
    const fling = distance >= gesture.width * flingDistance && (drawer.open ? -velocity : velocity) >= flingSpeed
    const commit = distance >= gesture.width * commitDistance || fling
    snap(drawer, gesture.width, commit ? !drawer.open : drawer.open, velocity)
  }

  // A second finger can cancel from anywhere. Only a locked horizontal drag
  // cancels the native gesture and its synthesized click.
  const handlers = { touchstart: start, touchmove: move, touchend: end, touchcancel: cancelTouch } as const
  onMounted(() => {
    for (const [event, handler] of Object.entries(handlers)) {
      window.addEventListener(event, handler as EventListener, { capture: true, passive: event !== 'touchmove' && event !== 'touchend' })
    }
  })
  onBeforeUnmount(() => {
    cancel()
    for (const [event, handler] of Object.entries(handlers)) {
      window.removeEventListener(event, handler as EventListener, true)
    }
  })
  return { drag, cancel }
}
