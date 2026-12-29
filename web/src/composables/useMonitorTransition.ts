import { inject, onScopeDispose, provide, type InjectionKey } from 'vue'
import { useRouter, type RouteLocationNormalized } from 'vue-router'
import { alertsApi } from '@/apis/alerts'
import { hostApi } from '@/apis/hosts'
import type { Host } from '@/apis/types'

export const assetStatusLabels = {
  healthy: 'monitoring.dashboardView.healthyOnline',
  alerting: 'monitoring.dashboardView.alertZhong',
  offline: 'monitoring.dashboardView.offline',
} as const
export type AssetState = keyof typeof assetStatusLabels

interface Origin {
  id: string
  search: string
  status?: AssetState
  offset: number
}

export function monitorState(host: Host, alerts?: Set<string>): AssetState | undefined {
  if (!host.online) return 'offline'
  if (alerts) return alerts.has(host.host_id) ? 'alerting' : 'healthy'
}

export function matchesMonitor(host: Host, search: string, filter?: AssetState, status?: AssetState) {
  return (!filter || status === filter) && `${host.name} ${host.address}`.toLowerCase().includes(search.toLowerCase())
}

export function monitorPanel(main: Element, id: string) {
  return main.querySelector<HTMLElement>(`[data-monitor-id="${CSS.escape(id)}"]`)
}

export function dashboardAlerts(signal: AbortSignal) {
  return Promise.allSettled([
    alertsApi.events({ state: 'active', limit: 3 }, signal),
    alertsApi.activeHostIDs(signal),
  ])
}

interface Load {
  controller: AbortController
  hosts: ReturnType<typeof hostApi.list>
  alerts?: ReturnType<typeof dashboardAlerts>
  restore?: Origin
}

const key: InjectionKey<{
  select(event: MouseEvent, id: string, search: string, status?: AssetState): void
  take(): Load | undefined
}> = Symbol('monitor-card')

export function useMonitorCard() {
  return inject(key, null)
}

// Scope the return position to one direct card → detail → dashboard round trip.
// Never retain a host record or reuse an old permission decision on return.
export function provideMonitorTransition() {
  const router = useRouter()
  let clicked: Origin | undefined
  let origin: Origin | undefined
  let pending: (Load & { to: RouteLocationNormalized; card: Origin }) | undefined

  provide(key, {
    select(event, id, search, status) {
      if (event.button || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey || event.defaultPrevented) return
      const panel = event.currentTarget as Element
      const main = panel.closest('.app-main')
      if (main) clicked = { id, search, status, offset: panel.getBoundingClientRect().top - main.getBoundingClientRect().top }
    },
    take() {
      if (pending?.to !== router.currentRoute.value) return
      const load = pending
      pending = undefined
      return load
    },
  })

  function cancel() {
    pending?.controller.abort()
    pending = undefined
  }
  onScopeDispose(cancel)
  onScopeDispose(router.afterEach((to, from, failure) => {
    if (failure) {
      if (pending?.to === to) cancel()
      return
    }
    if (to.name !== from.name || to.params.hostId !== from.params.hostId) {
      origin = to.name === 'monitoring' && pending?.to === to ? pending.card : undefined
    }
  }))

  return function prepare(to: RouteLocationNormalized, from: RouteLocationNormalized) {
    cancel()
    const back = from.name === 'monitoring' && to.name === 'dashboard' && origin?.id === from.params.hostId
    const forward = from.name === 'dashboard' && to.name === 'monitoring' && clicked?.id === to.params.hostId
    const card = back ? origin : forward ? clicked : undefined
    clicked = undefined
    if (!card) return

    // Start the destination's normal requests during the existing exit fade.
    // Slow or missing data must never delay the route or animate a different host.
    const controller = new AbortController()
    const hosts = hostApi.list(controller.signal)
    const alerts = back ? dashboardAlerts(controller.signal) : undefined
    pending = { to, card, controller, hosts, alerts, restore: back ? card : undefined }
    let ready = false
    Promise.all([hosts, alerts]).then(([list, results]) => {
      const host = list.find(item => item.host_id === card.id)
      if (!host) return
      const active = results?.[1]
      const state = monitorState(host, active?.status === 'fulfilled' ? new Set(active.value) : undefined)
      ready = !back || (!!host.agent_id && matchesMonitor(host, card.search, card.status, state))
    }, () => { /* The destination handles the request error. */ })

    return (main: HTMLElement) => {
      if (!ready || controller.signal.aborted) return
      const panel = monitorPanel(main, card.id)
      if (!panel) return
      const box = panel.getBoundingClientRect()
      const viewport = main.getBoundingClientRect()
      if (box.bottom > viewport.top && box.top < viewport.bottom) return panel
    }
  }
}
