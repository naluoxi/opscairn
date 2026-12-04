const waitLimit = 5000
const attemptOffsets = [0, 1250, 2500, 3900]
const iconPath = /^\/api\/ai\/web-source-icons\/W[a-z0-9]{1,13}\.[1-9][0-9]?$/

type IconFlight = {
  controller: AbortController
  listeners: Set<(url: string) => void>
  image?: string
}

const flights = new Map<string, IconFlight>()

function showIcon(element: HTMLElement, url: string) {
  const image = document.createElement('img')
  image.alt = ''
  image.decoding = 'async'
  image.onload = () => image.classList.add('site-icon-loaded')
  image.onerror = () => image.remove()
  image.src = url
  element.append(image)
}

async function loadIcon(path: string, flight: IconFlight) {
  const { controller } = flight
  const { signal } = controller
  const started = performance.now()
  const deadline = setTimeout(() => controller.abort(), waitLimit)
  try {
    for (const offset of attemptOffsets) {
      if (offset > 0) await new Promise(resolve => setTimeout(resolve, Math.max(0, started + offset - performance.now())))
      if (signal.aborted || performance.now() - started >= waitLimit) return
      try {
        const response = await fetch(path, { signal, cache: 'no-store', redirect: 'error' })
        // A cold icon can return 204 while Panel is still fetching it.
        if (response.status === 204) continue
        if (response.status !== 200 || response.headers.get('content-type') !== 'image/png') return
        const blob = await response.blob()
        if (signal.aborted || performance.now() - started >= waitLimit || !flight.listeners.size) return
        const url = URL.createObjectURL(blob)
        try {
          const image = new Image()
          image.src = url
          await image.decode()
          if (signal.aborted || performance.now() - started >= waitLimit || !flight.listeners.size) return
          flight.image = url
          for (const listener of flight.listeners) listener(url)
        } catch {
          // A successful HTTP response can still contain an undecodable icon.
        } finally {
          if (flight.image !== url) URL.revokeObjectURL(url)
        }
        return
      } catch {
        if (signal.aborted) return
      }
    }
  } finally {
    clearTimeout(deadline)
  }
}

export function subscribeWebSiteIcon(path: string, listener: (url: string) => void) {
  if (!iconPath.test(path)) return () => {}
  let flight = flights.get(path)
  if (!flight) {
    flight = { controller: new AbortController(), listeners: new Set() }
    flights.set(path, flight)
    void loadIcon(path, flight)
  }
  const current = flight
  current.listeners.add(listener)
  if (current.image) listener(current.image)
  return () => {
    current.listeners.delete(listener)
    // Keep the shared request across a streamed Markdown replacement.
    queueMicrotask(() => {
      if (current.listeners.size || flights.get(path) !== current) return
      current.controller.abort()
      if (current.image) URL.revokeObjectURL(current.image)
      flights.delete(path)
    })
  }
}

export function mountWebSiteIcon(element: HTMLElement, path: string) {
  const unsubscribe = subscribeWebSiteIcon(path, url => showIcon(element, url))
  return () => {
    unsubscribe()
    element.querySelector('img')?.remove()
  }
}
