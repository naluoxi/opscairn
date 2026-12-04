import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch, type Ref } from 'vue'
import { CanceledError } from 'axios'
import { preferencesApi, type AccountPreferences } from '@/apis/preferences'
import { settingsApi, type Setting, type WatermarkConfig } from '@/apis/settings'
import { authApi } from '@/apis/auth'
import {
  appearanceApi, defaultPersonalAppearance, desktopMediaSlots, mediaSlots,
  type AppearanceMedia, type AppearanceSettings, type MediaSlot, type PersonalAppearance,
} from '@/apis/appearance'
import { useAuth } from './auth'

const defaultPreferences = (): AccountPreferences => ({ terminal_font_family: 'hack', terminal_font_size: 13, version: '0' })
const defaultWatermark = (): Setting<WatermarkConfig> => ({
  key: 'ui.watermark',
  value: { enabled: false, text: '', gap_x: 160, gap_y: 120, angle: -22 },
  version: '0',
})
const preferences = shallowRef(defaultPreferences())
const watermark = shallowRef(defaultWatermark())
const confirmedPersonalAppearance = shallowRef(defaultPersonalAppearance())
const personalAppearancePreview = shallowRef<PersonalAppearance | null>(null)
const mobileAppearanceViewport = ref(false)
const previewMobileAppearance = ref<boolean>()
const showAIOutputDetails = ref(false)
const outputDetailsPreview = ref<boolean>()
const effectiveShowAIOutputDetails = computed(() =>
  (personalAppearancePreview.value && outputDetailsPreview.value) ?? showAIOutputDetails.value,
)
const ownedMedia = shallowRef<Partial<Record<MediaSlot, { id: string; url: string }>>>({})
const pendingMedia = new Map<MediaSlot, { id: string; promise: Promise<void> }>()
const pendingObjectURLs = new Set<string>()
const effectivePersonalAppearance = computed(() => {
  const value = personalAppearancePreview.value ?? confirmedPersonalAppearance.value
  const mobile = (previewMobileAppearance.value ?? mobileAppearanceViewport.value) ? value.mobile : undefined
  const media: PersonalAppearance['media'] = { avatar: null, page: null, workspace: null, terminal: null }
  for (const slot of desktopMediaSlots) {
    const source: MediaSlot = mobile && slot !== 'avatar' ? `mobile_${slot}` : slot
    const image = value.media[source]
    if (!image) continue
    if (image.url.startsWith('blob:')) {
      media[slot] = image
      continue
    }
    const loaded = ownedMedia.value[source]
    if (loaded?.id === image.id) media[slot] = { ...image, url: loaded.url }
  }
  return { ...value, ...mobile, media }
})
let actorID: string | undefined
let generation = 0
let controller = new AbortController()
let channel: BroadcastChannel | undefined
let identityCheck: Promise<void> | undefined

function checkIdentity(expected: number) {
  if (!actorID || expected !== generation) throw new CanceledError('Identity changed')
}

function clearOwnedMedia() {
  for (const image of Object.values(ownedMedia.value)) {
    if (image) URL.revokeObjectURL(image.url)
  }
  ownedMedia.value = {}
  for (const url of pendingObjectURLs) URL.revokeObjectURL(url)
  pendingObjectURLs.clear()
  pendingMedia.clear()
}

async function loadOwnedMedia(slot: MediaSlot, media: AppearanceMedia, expected: number, signal: AbortSignal) {
  let localURL: string | undefined
  try {
    if (!/^\/api\/account\/appearance\/media\/[0-9a-f-]{36}$/i.test(media.url)) return
    const blob = await appearanceApi.media(media.url, signal)
    checkIdentity(expected)
    if (confirmedPersonalAppearance.value.media[slot]?.id !== media.id) return
    localURL = URL.createObjectURL(blob)
    pendingObjectURLs.add(localURL)
    const image = new Image()
    image.src = localURL
    await image.decode()
    checkIdentity(expected)
    if (confirmedPersonalAppearance.value.media[slot]?.id !== media.id) return
    ownedMedia.value = { ...ownedMedia.value, [slot]: { id: media.id, url: localURL } }
    pendingObjectURLs.delete(localURL)
    localURL = undefined
  } catch {
    // A missing, unauthorized or undecodable owner image uses the default slot.
  } finally {
    if (localURL && pendingObjectURLs.delete(localURL)) URL.revokeObjectURL(localURL)
  }
}

function refreshOwnedMedia(expected: number, signal: AbortSignal) {
  const mobile = Boolean(confirmedPersonalAppearance.value.mobile &&
    (previewMobileAppearance.value ?? mobileAppearanceViewport.value))
  const next = { ...ownedMedia.value }
  for (const slot of mediaSlots) {
    const media = confirmedPersonalAppearance.value.media[slot]
    const loaded = next[slot]
    if (loaded && loaded.id !== media?.id) {
      URL.revokeObjectURL(loaded.url)
      delete next[slot]
    }
    if (slot !== 'avatar' && slot.startsWith('mobile_') !== mobile) continue
    if (!media || next[slot]?.id === media.id || pendingMedia.get(slot)?.id === media.id) continue
    const promise = loadOwnedMedia(slot, media, expected, signal).finally(() => {
      if (pendingMedia.get(slot)?.promise === promise) pendingMedia.delete(slot)
    })
    pendingMedia.set(slot, { id: media.id, promise })
  }
  ownedMedia.value = next
}

export function previewPersonalAppearance(value: PersonalAppearance | null, showOutputDetails?: boolean, mobile?: boolean) {
  if (!actorID && value) return
  const previousMobile = previewMobileAppearance.value ?? mobileAppearanceViewport.value
  personalAppearancePreview.value = value
  outputDetailsPreview.value = showOutputDetails
  previewMobileAppearance.value = value ? mobile : undefined
  if (actorID && previousMobile !== (previewMobileAppearance.value ?? mobileAppearanceViewport.value)) {
    refreshOwnedMedia(generation, controller.signal)
  }
}

function loadAIOutputDetails() {
  try {
    showAIOutputDetails.value = Boolean(actorID && window.localStorage.getItem(`opscairn.ai.output-details.${actorID}`) === 'true')
  } catch {
    showAIOutputDetails.value = false
  }
}

export function saveAIOutputDetails(value: boolean) {
  if (!actorID) throw new CanceledError('Identity changed')
  window.localStorage.setItem(`opscairn.ai.output-details.${actorID}`, String(value))
  showAIOutputDetails.value = value
  channel?.postMessage('ai-output-details-changed')
}

export async function loadPersonalAppearance() {
  const expected = generation
  const signal = controller.signal
  await verifyIdentity(expected)
  checkIdentity(expected)
  const saved = await appearanceApi.get(signal)
  checkIdentity(expected)
  if (BigInt(saved.version) >= BigInt(confirmedPersonalAppearance.value.version)) confirmedPersonalAppearance.value = saved
  refreshOwnedMedia(expected, signal)
  return confirmedPersonalAppearance.value
}

export async function savePersonalAppearance(settings: AppearanceSettings, files: Partial<Record<MediaSlot, File>>) {
  const expected = generation
  const signal = controller.signal
  await verifyIdentity(expected)
  checkIdentity(expected)
  const saved = await appearanceApi.update(settings, files, signal)
  checkIdentity(expected)
  if (BigInt(saved.version) >= BigInt(confirmedPersonalAppearance.value.version)) confirmedPersonalAppearance.value = saved
  previewPersonalAppearance(null)
  refreshOwnedMedia(expected, signal)
  channel?.postMessage('appearance-changed')
  return confirmedPersonalAppearance.value
}

async function verifyIdentity(expected: number) {
  checkIdentity(expected)
  if (!identityCheck) {
    const actor = actorID
    const auth = useAuth()
    const previous = auth.user.value
    const pending = authApi.me(controller.signal).then((current) => {
      checkIdentity(expected)
      if (current.id !== actor) {
        // A different tab can replace the shared login cookie. Unmount the old
        // workspace before loading the new identity; never keep its sessions.
        auth.clearSession()
        window.location.reload()
        throw new CanceledError('Identity changed in another tab')
      }
      if (identityCheck === pending && previous && auth.user.value === previous &&
        (current.username !== previous.username || current.nickname !== previous.nickname)) {
        auth.user.value = current
      }
    }).finally(() => {
      if (identityCheck === pending) identityCheck = undefined
    })
    identityCheck = pending
  }
  await identityCheck
  checkIdentity(expected)
}

function refreshProfile() {
  if (!actorID) return
  identityCheck = undefined
  void verifyIdentity(generation).catch(() => {})
}

export function announceProfileChange() {
  refreshProfile()
  channel?.postMessage('profile-changed')
}

export async function loadPreferences() {
  const expected = generation
  const signal = controller.signal
  await verifyIdentity(expected)
  checkIdentity(expected)
  const saved = await preferencesApi.get(signal)
  checkIdentity(expected)
  if (BigInt(saved.version) >= BigInt(preferences.value.version)) preferences.value = saved
  return preferences.value
}

export async function savePreferences(value: AccountPreferences) {
  const expected = generation
  const signal = controller.signal
  await verifyIdentity(expected)
  checkIdentity(expected)
  const saved = await preferencesApi.update(value, signal)
  checkIdentity(expected)
  if (BigInt(saved.version) >= BigInt(preferences.value.version)) preferences.value = saved
  channel?.postMessage('preferences-changed')
  return preferences.value
}

export async function loadWatermark() {
  const expected = generation
  const signal = controller.signal
  await verifyIdentity(expected)
  checkIdentity(expected)
  const saved = await settingsApi.watermark(signal)
  checkIdentity(expected)
  if (BigInt(saved.version) >= BigInt(watermark.value.version)) watermark.value = saved
  return watermark.value
}

export async function saveWatermark(value: Pick<Setting<WatermarkConfig>, 'value' | 'version'>) {
  const expected = generation
  const signal = controller.signal
  await verifyIdentity(expected)
  checkIdentity(expected)
  const saved = await settingsApi.update('ui.watermark', value, signal)
  checkIdentity(expected)
  if (BigInt(saved.version) >= BigInt(watermark.value.version)) watermark.value = saved
  channel?.postMessage('watermark-changed')
  return watermark.value
}

function refresh() {
  loadAIOutputDetails()
  if (!actorID) return
  void loadPreferences().catch(() => {})
  void loadWatermark().catch(() => {})
  void loadPersonalAppearance().catch(() => {})
}

function onVisible() {
  if (document.visibilityState === 'visible') refresh()
}

// App owns one synchronizer; terminal instances only consume the shared state.
export function useAppearanceSync(mobileViewport?: Ref<boolean>) {
  const { user } = useAuth()
  if (mobileViewport) watch(mobileViewport, (mobile) => {
    mobileAppearanceViewport.value = mobile
    if (actorID) refreshOwnedMedia(generation, controller.signal)
  }, { immediate: true, flush: 'sync' })
  const stop = watch(() => user.value?.id, (id) => {
    generation++
    controller.abort()
    controller = new AbortController()
    identityCheck = undefined
    actorID = id && id !== '0' ? id : undefined
    preferences.value = defaultPreferences()
    watermark.value = defaultWatermark()
    confirmedPersonalAppearance.value = defaultPersonalAppearance()
    previewPersonalAppearance(null)
    clearOwnedMedia()
    refresh()
  }, { immediate: true, flush: 'sync' })

  onMounted(() => {
    window.addEventListener('focus', refresh)
    document.addEventListener('visibilitychange', onVisible)
    if (typeof BroadcastChannel !== 'undefined') {
      channel = new BroadcastChannel('opscairn-appearance')
      channel.onmessage = (event) => {
        if (!actorID) return
        // Messages carry invalidation only. Re-read the current account's settings.
        if (event.data === 'ai-output-details-changed') loadAIOutputDetails()
        if (event.data === 'preferences-changed') void loadPreferences().catch(() => {})
        if (event.data === 'watermark-changed') void loadWatermark().catch(() => {})
        if (event.data === 'appearance-changed') void loadPersonalAppearance().catch(() => {})
        if (event.data === 'profile-changed') refreshProfile()
      }
    }
  })
  onBeforeUnmount(() => {
    stop()
    generation++
    actorID = undefined
    showAIOutputDetails.value = false
    controller.abort()
    clearOwnedMedia()
    previewPersonalAppearance(null)
    channel?.close()
    channel = undefined
    window.removeEventListener('focus', refresh)
    document.removeEventListener('visibilitychange', onVisible)
  })
}

export function useAppearance() {
  return {
    preferences, watermark,
    confirmedPersonalAppearance, effectivePersonalAppearance, mobileAppearanceViewport,
    showAIOutputDetails, effectiveShowAIOutputDetails,
  }
}
