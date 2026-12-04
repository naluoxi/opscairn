interface Point {
  x: number
  y: number
}

interface Gesture {
  center: Point
  fingers: number
  distance: number
  started: number
}

function centerOf(touches: TouchList): Point {
  let x = 0
  let y = 0
  for (const touch of Array.from(touches)) {
    x += touch.clientX
    y += touch.clientY
  }
  return { x: x / touches.length, y: y / touches.length }
}

// noVNC handles native pointer input on its canvas. Relative touch translates
// to canvas mouse events so noVNC still owns coordinate scaling and RFB input.
export function bindTrackpad(
  viewer: HTMLElement,
  enabled: () => boolean,
  showPointer: (point?: Point) => void,
): () => void {
  let pointer: Point | undefined
  let gesture: Gesture | undefined

  function onTouch(event: TouchEvent) {
    if (!enabled()) return
    const canvas = viewer.querySelector('canvas')
    if (!canvas) return
    event.preventDefault()
    event.stopPropagation()
    const rect = canvas.getBoundingClientRect()
    if (!rect.width || !rect.height) return

    function dispatch(type: string, button = 0, buttons = 0, deltaX = 0, deltaY = 0) {
      const point = pointer!
      const init = {
        clientX: rect.left + point.x, clientY: rect.top + point.y,
        button, buttons, bubbles: true, cancelable: true,
      }
      canvas!.dispatchEvent(type === 'wheel'
        ? new WheelEvent(type, { ...init, deltaX, deltaY })
        : new MouseEvent(type, init))
    }

    if (event.type === 'touchcancel') {
      gesture = undefined
      return
    }
    if (event.type === 'touchstart') {
      const count = event.touches.length
      if (!gesture) {
        gesture = { center: centerOf(event.touches), fingers: count, distance: 0, started: performance.now() }
        pointer ??= { x: rect.width / 2, y: rect.height / 2 }
      } else {
        gesture.fingers = Math.max(gesture.fingers, count)
        gesture.center = centerOf(event.touches)
      }
      return
    }
    if (!gesture || !pointer) return

    if (event.type === 'touchend') {
      if (event.touches.length) {
        gesture.center = centerOf(event.touches)
        return
      }
      if (gesture.distance < 12 && performance.now() - gesture.started < 380) {
        const button = gesture.fingers === 2 ? 2 : gesture.fingers === 3 ? 1 : 0
        const buttons = gesture.fingers === 2 ? 2 : gesture.fingers === 3 ? 4 : 1
        dispatch('mousedown', button, buttons)
        dispatch('mouseup', button)
      }
      gesture = undefined
      return
    }

    const center = centerOf(event.touches)
    const dx = center.x - gesture.center.x
    const dy = center.y - gesture.center.y
    gesture.center = center
    gesture.distance += Math.hypot(dx, dy)
    if (event.touches.length === 1 && gesture.fingers === 1) {
      pointer.x = Math.max(0, Math.min(rect.width - 1, pointer.x + dx))
      pointer.y = Math.max(0, Math.min(rect.height - 1, pointer.y + dy))
      dispatch('mousemove')
    } else if (event.touches.length === 2) {
      dispatch('wheel', 0, 0, dx * 2, dy * 2)
    }
    const viewport = viewer.getBoundingClientRect()
    showPointer({ x: rect.left + pointer.x - viewport.left, y: rect.top + pointer.y - viewport.top })
  }

  function onMouse(event: MouseEvent) {
    if (!event.isTrusted || !enabled()) return
    const canvas = viewer.querySelector('canvas')
    if (!canvas) return
    const rect = canvas.getBoundingClientRect()
    pointer = { x: event.clientX - rect.left, y: event.clientY - rect.top }
    showPointer()
  }

  const touchEvents = ['touchstart', 'touchmove', 'touchend', 'touchcancel'] as const
  for (const event of touchEvents) viewer.addEventListener(event, onTouch, { capture: true, passive: false })
  viewer.addEventListener('mousemove', onMouse, true)
  return () => {
    for (const event of touchEvents) viewer.removeEventListener(event, onTouch, true)
    viewer.removeEventListener('mousemove', onMouse, true)
  }
}
