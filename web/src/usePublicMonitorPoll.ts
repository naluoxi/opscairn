import { isAxiosError } from 'axios'
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { onBeforeRouteUpdate, useRoute, useRouter, type RouteLocationNormalized } from 'vue-router'
import { publicMonitorApi, type MonitorWallpapers, type PublicBoard, type PublicNodeDetail } from '@/apis/publicMonitor'

type Board = PublicBoard | { node: PublicNodeDetail; wallpapers: MonitorWallpapers }
type Snapshot = { value: Board; error: '' } | { value: undefined; error: 'unavailable' | 'failed' }

interface Navigation {
  route: RouteLocationNormalized
  key: string
  request: AbortController
  snapshot?: Snapshot
}

export function usePublicMonitorPoll(fadeOut: (sharedKey?: string) => Promise<boolean>, cancelFade: () => void) {
  const route = useRoute()
  const key = computed(() => String(route.params.key || ''))
  const value = shallowRef<Board>()
  const error = ref<Snapshot['error']>('')
  const generation = ref(0)
  const updated = ref<Date>()
  const hidden = ref(false)
  const pending = shallowRef<Navigation>()
  const navigating = computed(() => !!pending.value)

  async function read(target: string, signal: AbortSignal): Promise<Snapshot> {
    try {
      const board = target ? await publicMonitorApi.detail(target, signal) : await publicMonitorApi.overview(signal)
      return { value: board, error: '' }
    } catch (cause) {
      return { value: undefined, error: isAxiosError(cause) && cause.response?.status === 404 ? 'unavailable' : 'failed' }
    }
  }

  function cancelNavigation() {
    cancelFade()
    pending.value?.request.abort()
    pending.value = undefined
  }

  // Reselecting the current URL cancels a pending navigation without running
  // the route update guard again. Release both the request and its exit frame.
  onBeforeUnmount(useRouter().afterEach((to, from, failure) => {
    if (failure && (pending.value?.route === to || to.fullPath === from.fullPath)) cancelNavigation()
  }))

  // Keep polling the current page until the next page has its own public response.
  // Commit the new snapshot and route together so a shared wallpaper stays mounted.
  onBeforeRouteUpdate(async to => {
    cancelNavigation()
    const target = String(to.params.key || '')
    if (target === key.value) return
    const request = new AbortController()
    const next: Navigation = { route: to, key: target, request }
    pending.value = next
    const snapshot = await read(target, request.signal)
    // Let the router discard superseded navigations without rewinding history.
    if (request.signal.aborted) return
    // Match only public keys present in both responses. A revoked node must
    // disappear immediately, even when the overview itself remains available.
    const from = value.value
    const dest = snapshot.value
    if (from && dest) {
      if ('node' in from && 'nodes' in dest) {
        if (dest.nodes.some(item => item.key === from.node.key)) await fadeOut(from.node.key)
      } else if ('nodes' in from && 'node' in dest) {
        const match = dest.node.key === target && from.nodes.some(item => item.key === target)
        await fadeOut(match ? target : undefined)
      } else {
        await fadeOut()
      }
    }
    if (!request.signal.aborted) next.snapshot = snapshot
  })

  watch(
    [key, generation, hidden],
    ([current, , inactive], previous, cleanup) => {
      const initial = pending.value?.key === current ? pending.value.snapshot : undefined
      if (current !== previous[0]) cancelNavigation()
      if (!initial) {
        value.value = undefined
        updated.value = undefined
        error.value = ''
      }
      if (inactive) return

      const request = new AbortController()
      let timer: ReturnType<typeof setTimeout>
      async function poll(first?: Snapshot) {
        const result = first ?? await read(current, request.signal)
        if (request.signal.aborted) return
        // Never apply an older response after a refresh revoked the board or node.
        const target = pending.value?.key
        if (!result.value || (target && 'nodes' in result.value && !result.value.nodes.some(node => node.key === target))) {
          cancelNavigation()
        }
        value.value = result.value
        updated.value = result.error ? undefined : new Date()
        error.value = result.error
        timer = setTimeout(poll, 3000)
      }
      cleanup(() => {
        clearTimeout(timer)
        request.abort()
      })
      void poll(initial)
    },
    { immediate: true, flush: 'sync' },
  )

  function refresh() {
    cancelNavigation()
    generation.value++
  }
  function restored() {
    hidden.value = false
  }
  function hide() {
    cancelNavigation()
    hidden.value = true
  }
  onMounted(() => {
    window.addEventListener('pageshow', restored)
    window.addEventListener('pagehide', hide)
  })
  onBeforeUnmount(() => {
    cancelNavigation()
    window.removeEventListener('pageshow', restored)
    window.removeEventListener('pagehide', hide)
  })
  return { key, value, error, updated, navigating, hidden, refresh }
}
