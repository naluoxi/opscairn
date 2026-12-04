type Axis = 'x' | 'y'

interface ThumbGeometry {
  start: number
  edge: number
  length: number
  range: number
  travel: number
  offset: number
}

const scrollableOverflow = /^(auto|scroll|overlay)$/
const clippingOverflow = /^(auto|scroll|overlay|hidden|clip)$/
const axes: Axis[] = ['y', 'x']
const inset = 3
const minimumThumb = 24

function scrollRange(element: HTMLElement, axis: Axis) {
  if (axis === 'y' && element.hasAttribute('data-hide-vertical-scrollbar')) return 0
  const range = axis === 'y'
    ? element.scrollHeight - element.clientHeight
    : element.scrollWidth - element.clientWidth
  if (range <= 1) return 0
  const style = getComputedStyle(element)
  const overflow = axis === 'y' ? style.overflowY : style.overflowX
  if (scrollableOverflow.test(overflow)) return range
  if (element === document.scrollingElement && overflow === 'visible') {
    const body = getComputedStyle(document.body)
    if (!/^(hidden|clip)$/.test(axis === 'y' ? body.overflowY : body.overflowX)) return range
  }
  return 0
}

function ownsScrollbar(element: HTMLElement) {
  return element.matches('.el-scrollbar__wrap, .session-tabs') || !!element.closest('.monaco-editor, .xterm')
}

function findScroller(target: EventTarget | null) {
  let element = target instanceof Element ? target : null
  while (element) {
    if (element instanceof HTMLElement && !ownsScrollbar(element) &&
        (scrollRange(element, 'y') || scrollRange(element, 'x'))) return element
    element = element.parentElement
  }
}

function contentBox(element: HTMLElement) {
  const box = element.getBoundingClientRect()
  const left = box.left + element.clientLeft
  const top = box.top + element.clientTop
  return { left, top, right: left + element.clientWidth, bottom: top + element.clientHeight }
}

function visibleBox(element: HTMLElement) {
  const viewport = { left: 0, top: 0, right: document.documentElement.clientWidth, bottom: document.documentElement.clientHeight }
  if (element === document.scrollingElement) return viewport
  const box = contentBox(element)
  for (let parent = element.parentElement; parent && parent !== document.documentElement; parent = parent.parentElement) {
    const style = getComputedStyle(parent)
    const clipX = clippingOverflow.test(style.overflowX)
    const clipY = clippingOverflow.test(style.overflowY)
    if (!clipX && !clipY) continue
    const clip = contentBox(parent)
    if (clipX) {
      box.left = Math.max(box.left, clip.left)
      box.right = Math.min(box.right, clip.right)
    }
    if (clipY) {
      box.top = Math.max(box.top, clip.top)
      box.bottom = Math.min(box.bottom, clip.bottom)
    }
  }
  return {
    left: Math.max(viewport.left, box.left),
    top: Math.max(viewport.top, box.top),
    right: Math.min(viewport.right, box.right),
    bottom: Math.min(viewport.bottom, box.bottom),
  }
}

function scrollOffset(element: HTMLElement, axis: Axis) {
  return axis === 'y' ? element.scrollTop : element.scrollLeft
}

export function mountOverlayScrollbars() {
  const events = new AbortController()
  const layer = document.createElement('div')
  layer.className = 'oc-scrollbar-layer'
  layer.setAttribute('aria-hidden', 'true')
  const thumbs = {
    y: document.createElement('div'),
    x: document.createElement('div'),
  }
  const geometry: Partial<Record<Axis, ThumbGeometry>> = {}
  let active: HTMLElement | undefined
  let hovered: EventTarget | null = null
  let frame = 0
  let idleTimer = 0
  let drag: { axis: Axis; pointer: number; start: number; offset: number; geometry: ThumbGeometry } | undefined

  const resize = new ResizeObserver(schedule)
  const content = new MutationObserver(records => {
    if (records.some(record => !layer.contains(record.target))) schedule()
  })

  function setActive(element?: HTMLElement) {
    if (active === element) return
    resize.disconnect()
    content.disconnect()
    active = element
    if (element) {
      resize.observe(element)
      content.observe(element, { childList: true, subtree: true, characterData: true })
    }
  }

  function schedule() {
    if (!frame) frame = requestAnimationFrame(draw)
  }

  function draw() {
    frame = 0
    const element = active
    const visible = element?.isConnected && !element.closest('[inert], [aria-hidden="true"]') &&
      getComputedStyle(element).visibility === 'visible'
    const box = visible && element ? visibleBox(element) : undefined
    for (const axis of axes) {
      const thumb = thumbs[axis]
      let next: ThumbGeometry | undefined
      if (element && box && box.right - box.left > 2 * inset && box.bottom - box.top > 2 * inset) {
        const range = scrollRange(element, axis)
        const vertical = axis === 'y'
        const start = (vertical ? box.top : box.left) + inset
        const end = (vertical ? box.bottom : box.right) - inset
        const track = end - start - (scrollRange(element, vertical ? 'x' : 'y') ? 7 : 0)
        if (range && track > 0) {
          const viewport = vertical ? element.clientHeight : element.clientWidth
          const length = Math.min(track, Math.max(minimumThumb, track * viewport / (viewport + range)))
          const travel = track - length
          const offset = Math.min(range, Math.max(0, scrollOffset(element, axis))) / range * travel
          const edge = vertical ? box.right : box.bottom
          const middle = start + offset + length / 2
          const under = document.elementsFromPoint(vertical ? edge - 4 : middle, vertical ? middle : edge - 4)
            .find(candidate => !layer.contains(candidate))
          if (drag || (under && element.contains(under))) next = { start, edge, length, range, travel, offset }
        }
      }
      geometry[axis] = next
      thumb.classList.toggle('is-visible', !!next)
      if (!next) continue
      thumb.style.left = (axis === 'y' ? next.edge - 9 : next.start + next.offset) + 'px'
      thumb.style.top = (axis === 'y' ? next.start + next.offset : next.edge - 9) + 'px'
      thumb.style.setProperty('--oc-thumb-length', next.length + 'px')
    }
  }

  function resetIdle() {
    window.clearTimeout(idleTimer)
    idleTimer = window.setTimeout(() => {
      if (drag) return
      setActive(findScroller(hovered))
      schedule()
    }, 900)
  }

  function onPointerMove(event: PointerEvent) {
    if (event.pointerType === 'touch' || drag || (event.target instanceof Node && layer.contains(event.target))) return
    if (hovered !== event.target) {
      hovered = event.target
      setActive(findScroller(hovered))
    }
    schedule()
  }

  function onPointerOut(event: PointerEvent) {
    if (event.relatedTarget || drag) return
    hovered = null
    setActive()
    schedule()
  }

  function onScroll(event: Event) {
    const target = event.target === document ? document.scrollingElement : event.target
    if (!drag && target instanceof HTMLElement && !ownsScrollbar(target) &&
        (scrollRange(target, 'y') || scrollRange(target, 'x'))) {
      setActive(target)
      resetIdle()
    }
    schedule()
  }

  function hideOutside(event: Event) {
    if (drag || !active || !(event.target instanceof Node) ||
        active.contains(event.target) || layer.contains(event.target)) return
    hovered = null
    setActive()
    schedule()
  }

  for (const axis of axes) {
    const thumb = thumbs[axis]
    thumb.className = 'oc-scrollbar-thumb oc-scrollbar-thumb-' + axis
    layer.append(thumb)
    thumb.addEventListener('pointerdown', event => {
      const track = geometry[axis]
      if (event.button !== 0 || !active || !track?.travel || drag) return
      event.preventDefault()
      drag = {
        axis, pointer: event.pointerId, start: axis === 'y' ? event.clientY : event.clientX,
        offset: scrollOffset(active, axis), geometry: track,
      }
      thumb.classList.add('is-dragging')
      thumb.setPointerCapture(event.pointerId)
    }, { signal: events.signal })
    thumb.addEventListener('pointermove', event => {
      if (!drag || drag.axis !== axis || event.pointerId !== drag.pointer || !active) return
      const position = axis === 'y' ? event.clientY : event.clientX
      const next = drag.offset + (position - drag.start) * drag.geometry.range / drag.geometry.travel
      active.scrollTo(axis === 'y' ? { top: next, behavior: 'instant' } : { left: next, behavior: 'instant' })
      schedule()
    }, { signal: events.signal })
    thumb.addEventListener('lostpointercapture', () => {
      drag = undefined
      thumb.classList.remove('is-dragging')
      resetIdle()
      schedule()
    }, { signal: events.signal })
    thumb.addEventListener('wheel', event => {
      if (!active || event.ctrlKey) return
      event.preventDefault()
      const scale = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? active.clientHeight : 1
      active.scrollBy({
        top: (event.shiftKey ? 0 : event.deltaY) * scale,
        left: (event.shiftKey && !event.deltaX ? event.deltaY : event.deltaX) * scale,
        behavior: 'instant',
      })
    }, { passive: false, signal: events.signal })
  }

  document.body.append(layer)
  document.documentElement.classList.add('oc-overlay-scrollbars')
  document.addEventListener('pointermove', onPointerMove, { passive: true, signal: events.signal })
  document.addEventListener('pointerout', onPointerOut, { passive: true, signal: events.signal })
  document.addEventListener('pointerdown', hideOutside, { capture: true, passive: true, signal: events.signal })
  document.addEventListener('focusin', hideOutside, { signal: events.signal })
  document.addEventListener('scroll', onScroll, { capture: true, passive: true, signal: events.signal })
  window.addEventListener('resize', schedule, { passive: true, signal: events.signal })

  return () => {
    events.abort()
    resize.disconnect()
    content.disconnect()
    cancelAnimationFrame(frame)
    window.clearTimeout(idleTimer)
    layer.remove()
    document.documentElement.classList.remove('oc-overlay-scrollbars')
  }
}
