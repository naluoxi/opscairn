import { onScopeDispose, reactive } from 'vue'

export function useActionFeedback() {
  const confirmed = reactive(new Set<string>())
  const timers = new Map<string, ReturnType<typeof setTimeout>>()
  let disposed = false

  function clear(key: string) {
    clearTimeout(timers.get(key))
    timers.delete(key)
    confirmed.delete(key)
  }

  function mark(key: string) {
    if (disposed) return
    clear(key)
    confirmed.add(key)
    timers.set(key, setTimeout(() => clear(key), 4000))
  }

  onScopeDispose(() => {
    disposed = true
    timers.forEach(clearTimeout)
    timers.clear()
  })

  return { confirmed, mark, clear }
}
