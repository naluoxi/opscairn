import { computed, ref, watch, type Ref } from 'vue'
import { getPanelAbout, type PanelAbout } from '@/apis/about'
import type { User } from '@/apis/types'

const channels = ['stable', 'prerelease'] as const

export function usePanelAbout(user: Ref<User | null>) {
  const aboutOpen = ref(false)
  const shown = ref(false)
  const about = ref<PanelAbout>()
  const seen = ref<Partial<Record<typeof channels[number], string>>>({})
  const admin = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
  const notify = computed(() => admin.value && channels.some(channel => {
    const tag = about.value?.[channel]
    return tag && tag !== seen.value[channel] && about.value?.notify_tags?.includes(tag)
  }))

  watch([() => user.value?.id, admin], ([id, isAdmin], _, onCleanup) => {
    aboutOpen.value = shown.value = false
    about.value = undefined
    seen.value = {}
    if (!id) return

    const prefix = `opscairn.about.seen.${id}.`
    if (isAdmin) {
      try {
        for (const channel of channels) seen.value[channel] = localStorage.getItem(prefix + channel) ?? undefined
      } catch { /* Storage may be unavailable in private browsing. */ }
    }

    const controller = new AbortController()
    const pending = ref(false)
    async function refresh() {
      if (pending.value) return
      pending.value = true
      try {
        const info = await getPanelAbout(controller.signal)
        if (!controller.signal.aborted) about.value = info
      } catch {
        if (!controller.signal.aborted) about.value = undefined
      } finally {
        pending.value = false
      }
    }

    // Only administrators need the badge while the dialog is closed.
    if (isAdmin) void refresh()
    const timer = isAdmin ? window.setInterval(refresh, 30 * 60_000) : undefined
    const stopOpen = watch(aboutOpen, open => {
      shown.value = false
      if (open) void refresh()
    })
    // Wait for both the dialog transition and the local snapshot to finish.
    const stopRead = watch([shown, about, pending], ([visible, info, loading]) => {
      if (!isAdmin || !visible || !aboutOpen.value || loading || info?.status !== 'ready') return
      for (const channel of channels) {
        const tag = info[channel]
        if (!tag || tag === seen.value[channel]) continue
        seen.value[channel] = tag
        try {
          localStorage.setItem(prefix + channel, tag)
        } catch { /* Keep the in-memory read state for this session. */ }
      }
    }, { flush: 'post' })
    onCleanup(() => {
      controller.abort()
      window.clearInterval(timer)
      stopOpen()
      stopRead()
    })
  }, { immediate: true })

  return { aboutOpen, shown, about, admin, notify }
}
