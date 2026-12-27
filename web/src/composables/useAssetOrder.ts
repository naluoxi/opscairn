import { computed, nextTick, onScopeDispose, ref, watch, type Ref } from 'vue'
import { isAxiosError } from 'axios'
import { preferencesApi, type AssetKind } from '@/apis/preferences'
import { tr } from '@/i18n'
import { useAuth } from '@/stores/auth'
import { useAlertDialog } from '@/utils/dialogs'
import { moveTableRow } from '@/utils/rowDrag'

export function orderedItems<T>(items: T[], ids: string[], key: (item: T) => string): T[] {
  const ranks = new Map(ids.map((id, index) => [id, index]))
  return items.slice().sort((a, b) => (ranks.get(key(a)) ?? ids.length) - (ranks.get(key(b)) ?? ids.length))
}

const channelName = 'opscairn:asset-order'

export function useAssetOrderUpdates(callback: (kind: AssetKind, ids: string[]) => void) {
  const { user } = useAuth()
  if (!window.BroadcastChannel) return
  const channel = new BroadcastChannel(channelName)
  channel.onmessage = ({ data }) => {
    if (user.value && data?.accountId === user.value.id && (data.kind === 'hosts' || data.kind === 'databases')
      && Array.isArray(data.ids) && data.ids.every((id: unknown) => typeof id === 'string')) {
      callback(data.kind, data.ids)
    }
  }
  onScopeDispose(() => channel.close())
  return channel
}

export function useAssetOrder<T>(
  kind: AssetKind,
  items: Ref<T[]>,
  visible: Readonly<Ref<T[]>>,
  key: (item: T) => string,
  loading: Ref<boolean>,
  reload: () => Promise<void>,
) {
  const { user } = useAuth()
  const showAlert = useAlertDialog()
  const feedback = ref<{ id: string; state: 'saving' | 'saved' | 'failed' }>()
  const saving = computed(() => feedback.value?.state === 'saving')
  const account = computed(() => user.value?.id)
  const enabled = computed(() => !!account.value && account.value !== '0' && visible.value.length > 1)
  let timer: number | undefined
  let cancel: (() => void) | undefined
  let disposed = false
  let pending: string[] | undefined

  watch([visible, loading, account], () => cancel?.(), { flush: 'sync' })
  onScopeDispose(() => {
    disposed = true
    cancel?.()
    window.clearTimeout(timer)
  })
  const channel = useAssetOrderUpdates((updated, ids) => {
    if (kind !== updated || saving.value) return
    if (loading.value) pending = ids
    else items.value = orderedItems(items.value, ids, key)
  })
  watch(loading, busy => {
    if (!busy && pending) {
      items.value = orderedItems(items.value, pending, key)
      pending = undefined
    }
  })

  async function save(from: number, to: number, accountId: string) {
    const previous = items.value
    const moved = visible.value.slice()
    const slots = new Set(moved.map(key))
    const [item] = moved.splice(from, 1)
    moved.splice(to, 0, item)
    // Group/search filters only expose some slots in the account's full sequence.
    let index = 0
    items.value = previous.map(entry => slots.has(key(entry)) ? moved[index++] : entry)
    const optimistic = items.value
    const ids = optimistic.map(key)
    const id = key(item)
    feedback.value = { id, state: 'saving' }
    try {
      await preferencesApi.setAssetOrder(kind, accountId, previous.map(key), ids)
    } catch (error) {
      if (disposed || account.value !== accountId) return
      feedback.value = { id, state: 'failed' }
      if (items.value === optimistic) items.value = previous
      const conflict = isAxiosError(error) && error.response?.status === 409
      if (conflict) void reload()
      void showAlert(tr(conflict ? 'common.assetOrder.changed' : 'common.assetOrder.retry'), tr('common.assetOrder.failed'))
      return
    }
    if (channel) {
      // A user can leave the list while its save is still in flight.
      const sender = disposed ? new BroadcastChannel(channelName) : channel
      sender.postMessage({ accountId, kind, ids })
      if (disposed) sender.close()
    }
    if (disposed || account.value !== accountId) return
    feedback.value = { id, state: 'saved' }
    timer = window.setTimeout(() => { feedback.value = undefined }, 1500)
  }

  function start(event: PointerEvent | KeyboardEvent) {
    const accountId = account.value
    if (!accountId || !enabled.value || loading.value || saving.value || cancel) return
    if (event instanceof PointerEvent && (!event.isPrimary || event.button !== 0)) return
    const handle = event.currentTarget as HTMLElement
    window.clearTimeout(timer)
    feedback.value = undefined
    cancel = moveTableRow(event, visible.value.length, (from, to) => {
      void save(from, to, accountId)
      if (event instanceof KeyboardEvent) {
        void nextTick(() => {
          handle.focus({ preventScroll: true })
          handle.scrollIntoView({ block: 'nearest' })
        })
      }
    }, () => { cancel = undefined })
  }

  function handleProps(id: string) {
    return {
      busy: saving.value || loading.value,
      feedback: feedback.value?.id === id ? feedback.value.state : undefined,
      onMove: start,
    }
  }
  return { enabled, saving, handleProps }
}
