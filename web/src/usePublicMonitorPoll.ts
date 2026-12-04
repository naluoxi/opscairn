import { isAxiosError } from 'axios'
import { onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'

// Both visitor views discard old data on route changes, failed refreshes and
// browser history restoration. A slow request cannot repopulate a former view.
export function usePublicMonitorPoll<T>(
  source: () => string | number,
  load: (signal: AbortSignal) => Promise<T>,
  interval: number,
) {
  const value = shallowRef<T>()
  const error = ref<'' | 'unavailable' | 'failed'>('')
  const generation = ref(0)
  const updated = ref<Date>()
  function refresh() {
    generation.value++
  }

  watch(
    [source, generation],
    (_current, _previous, cleanup) => {
      const request = new AbortController()
      let timer: ReturnType<typeof setTimeout>
      value.value = undefined
      updated.value = undefined
      error.value = ''
      async function poll() {
        try {
          const result = await load(request.signal)
          if (request.signal.aborted) return
          value.value = result
          updated.value = new Date()
          error.value = ''
        } catch (cause) {
          if (request.signal.aborted) return
          value.value = undefined
          updated.value = undefined
          error.value = isAxiosError(cause) && cause.response?.status === 404 ? 'unavailable' : 'failed'
        }
        if (!request.signal.aborted) timer = setTimeout(poll, interval)
      }
      cleanup(() => {
        clearTimeout(timer)
        request.abort()
      })
      void poll()
    },
    { immediate: true, flush: 'sync' },
  )

  function restored(event: PageTransitionEvent) {
    if (event.persisted) refresh()
  }
  function hide() {
    value.value = undefined
  }
  onMounted(() => {
    window.addEventListener('pageshow', restored)
    window.addEventListener('pagehide', hide)
  })
  onBeforeUnmount(() => {
    window.removeEventListener('pageshow', restored)
    window.removeEventListener('pagehide', hide)
  })
  return { value, error, updated, refresh }
}
