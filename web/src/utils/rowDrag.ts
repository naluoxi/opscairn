// Preview a new slot without moving DOM nodes or changing the pointer capture target.
// The actual list changes only once the lifted row lands.
export function moveTableRow(
  event: PointerEvent | KeyboardEvent,
  count: number,
  commit: (from: number, to: number) => void,
  done: () => void,
) {
  const handle = event.currentTarget as HTMLElement
  const row = handle.closest('tr')!
  const body = row.parentElement as HTMLTableSectionElement
  const rows = Array.from(body.rows)
  const from = rows.indexOf(row)
  const container = body.closest<HTMLElement>('.app-main')
  if (count < 2 || rows.length !== count || from < 0 || !container) return

  const rects = rows.map(item => item.getBoundingClientRect())
  const origin = rects[from]
  const gap = rects[1].top - rects[0].bottom
  const stride = origin.height + gap
  const pointerId = event instanceof PointerEvent ? event.pointerId : undefined
  const listeners = new AbortController()
  const options = { signal: listeners.signal }
  let target = from
  let first = from
  let last = from
  let frame = 0
  let lifted = false
  let closed = false

  function shift(index: number, dy: number) {
    rows[index].style.setProperty('--oc-row-shift', dy ? `${dy}px` : '')
  }

  function preview(to: number) {
    if (!lifted) {
      body.classList.add('oc-reordering')
      row.classList.add('oc-lifted')
      lifted = true
    }
    // Only retarget the neighbours crossed since the last frame.
    for (let i = Math.min(target, to); i <= Math.max(target, to); i++) {
      if (i !== from) shift(i, i > from && i <= to ? -stride : i < from && i >= to ? stride : 0)
    }
    target = to
    first = Math.min(first, to)
    last = Math.max(last, to)
  }

  function detach() {
    cancelAnimationFrame(frame)
    listeners.abort()
    if (pointerId !== undefined && handle.hasPointerCapture(pointerId)) handle.releasePointerCapture(pointerId)
  }

  function clear() {
    closed = true
    detach()
    body.classList.remove('oc-reordering')
    row.classList.remove('oc-lifted', 'oc-landing')
    for (let i = first; i <= last; i++) shift(i, 0)
    done()
  }

  async function land(to: number) {
    detach()
    preview(to)
    row.classList.add('oc-landing')
    shift(from, to > from ? rects[to].bottom - origin.bottom : rects[to].top - origin.top)
    // Includes neighbours still travelling when the pointer was released.
    const moving = rows.slice(first, last + 1)
    const transitions = moving.flatMap(item => item.getAnimations())
      .filter(animation => animation instanceof CSSTransition)
    await Promise.allSettled(transitions.map(animation => animation.finished))
    if (closed) return
    clear()
    if (to !== from) commit(from, to)
  }

  if (event instanceof KeyboardEvent) {
    const to = from + (event.key === 'ArrowUp' ? -1 : 1)
    if (to < 0 || to >= count) return
    void land(to)
    return clear
  }

  const scroller = container
  const startScroll = scroller.scrollTop
  const startY = event.clientY
  const bounds = scroller.getBoundingClientRect()
  let y = startY

  function render() {
    const offset = y - startY + scroller.scrollTop - startScroll
    const dy = Math.max(rects[0].top - origin.top, Math.min(offset, rects[count - 1].bottom - origin.bottom))
    // Use the leading edge in each direction so tall and short mobile cards can swap.
    let to = from
    if (dy > 0) {
      while (to < count - 1 && origin.bottom + dy > rects[to + 1].top + rects[to + 1].height / 2) to++
    } else {
      while (to > 0 && origin.top + dy < rects[to - 1].bottom - rects[to - 1].height / 2) to--
    }
    preview(to)
    shift(from, dy)
  }

  function follow() {
    frame = 0
    const edge = Math.max(0, y - bounds.bottom + 56) - Math.max(0, bounds.top + 56 - y)
    const previous = scroller.scrollTop
    if (edge) scroller.scrollTop += Math.max(-16, Math.min(16, edge * 0.3))
    render()
    if (scroller.scrollTop !== previous) frame = requestAnimationFrame(follow)
  }

  function cancel() {
    if (lifted) void land(from)
    else clear()
  }

  handle.setPointerCapture(event.pointerId)
  handle.addEventListener('pointermove', e => {
    if (e.pointerId !== event.pointerId) return
    y = e.clientY
    if (!lifted && Math.abs(y - startY) < 4) return
    if (!frame) frame = requestAnimationFrame(follow)
  }, options)
  handle.addEventListener('pointerup', e => {
    if (e.pointerId !== event.pointerId) return
    y = e.clientY
    if (!lifted && Math.abs(y - startY) < 4) return clear()
    render()
    void land(target)
  }, options)
  handle.addEventListener('pointercancel', e => {
    if (e.pointerId === event.pointerId) cancel()
  }, options)
  handle.addEventListener('lostpointercapture', e => {
    if (e.pointerId === event.pointerId) cancel()
  }, options)
  scroller.addEventListener('scroll', () => { if (lifted) render() }, options)
  window.addEventListener('resize', cancel, options)
  window.addEventListener('blur', cancel, options)
  window.addEventListener('keydown', e => {
    if (e.key === 'Escape') cancel()
  }, options)
  return clear
}
