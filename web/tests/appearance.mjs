import assert from 'node:assert/strict'
import { createRenderer } from 'vue'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
const previous = {
  window: globalThis.window,
  document: globalThis.document,
  BroadcastChannel: globalThis.BroadcastChannel,
  Image: globalThis.Image,
  createObjectURL: URL.createObjectURL,
  revokeObjectURL: URL.revokeObjectURL,
}
const renderer = createRenderer({
  createElement: (tag) => ({ tag, children: [] }),
  createText: (text) => ({ text }),
  createComment: (text) => ({ text }),
  setText: (node, text) => { node.text = text },
  setElementText: (node, text) => { node.text = text },
  parentNode: (node) => node.parent,
  nextSibling: () => null,
  patchProp: () => {},
  insert(node, parent) {
    node.parent = parent
    parent.children.push(node)
  },
  remove(node) {
    const siblings = node.parent?.children
    if (siblings) siblings.splice(siblings.indexOf(node), 1)
  },
})

function deferred() {
  let resolve
  const promise = new Promise((done) => { resolve = done })
  return { promise, resolve }
}

async function settle() {
  for (let i = 0; i < 20; i++) await Promise.resolve()
}

const actorA = { id: '1', username: 'operator-a', role: 'admin', enabled: true }
const actorB = { id: '2', username: 'operator-b', role: 'user', enabled: true }
const preferences = (size = 13, version = '0') => ({ terminal_font_family: 'hack', terminal_font_size: size, version })
const watermark = (text = '', version = '0') => ({
  key: 'ui.watermark',
  value: { enabled: Boolean(text), text, gap_x: 160, gap_y: 120, angle: -22 },
  version,
})
const resultCode = (promise) => promise.then(() => 'succeeded', (error) => error.code)
let app

try {
  globalThis.window = new EventTarget()
  const localSettings = new Map()
  window.localStorage = {
    getItem: (key) => localSettings.get(key) ?? null,
    setItem: (key, value) => localSettings.set(key, value),
  }
  let reloads = 0
  window.location = { reload() { reloads++ } }
  const { useAuth } = await server.ssrLoadModule('/src/stores/auth.ts')
  const { authApi } = await server.ssrLoadModule('/src/apis/auth.ts')
  const { preferencesApi } = await server.ssrLoadModule('/src/apis/preferences.ts')
  const { settingsApi } = await server.ssrLoadModule('/src/apis/settings.ts')
  const { appearanceApi, defaultPersonalAppearance } = await server.ssrLoadModule('/src/apis/appearance.ts')
  const { personalPrimaryVariables } = await server.ssrLoadModule('/src/personalPrimaryColor.ts')
  const { default: request } = await server.ssrLoadModule('/src/utils/request.ts')
  const appearance = await server.ssrLoadModule('/src/stores/appearance.ts')
  const auth = useAuth()
  const state = appearance.useAppearance()
  for (const dark of [false, true]) {
    for (const invalid of ['', '#fff', '#1234', '#12345g', 'red', 'var(--accent)', 'rgb(1, 2, 3)', '#112233; color: red']) {
      assert.deepEqual(personalPrimaryVariables(invalid, dark), {}, 'Only a full six-digit hex enables a personal accent')
    }
    for (const [color, foreground] of [['#ffffff', '#111111'], ['#000000', '#ffffff'], ['#f97316', null], ['#7c3aed', null]]) {
      const variables = personalPrimaryVariables(color, dark)
      assert.equal(variables['--personal-primary-fill'], color, 'Filled controls retain the selected color')
      if (foreground) assert.equal(variables['--personal-primary-foreground'], foreground)
      assert.notEqual(variables['--oc-primary'], dark ? '#191919' : '#ffffff', 'Text accent remains distinct from its background')
      for (let shade = 1; shade <= 9; shade++) assert.match(variables[`--el-color-primary-light-${shade}`], /^#[0-9a-f]{6}$/i)
      assert.match(variables['--el-color-primary-dark-2'], /^#[0-9a-f]{6}$/i)
      assert.ok(Object.keys(variables).every((key) => !/success|danger|warning|terminal|ansi/i.test(key)), 'Personal accent does not redefine semantic or terminal colors')
    }
  }
  assert.notEqual(personalPrimaryVariables('#000000', true)['--oc-primary'], '#000000', 'Black text is adjusted for a dark workspace')
  let browserActor = actorA
  let preferenceReads = 0
  let watermarkReads = 0
  let appearanceReads = 0
  let mediaReads = 0
  let decodeImage = async () => {}
  const createdURLs = []
  const revokedURLs = []
  const activeURLs = new Set()
  URL.createObjectURL = (blob) => {
    assert.ok(blob instanceof Blob)
    const value = `blob:appearance-test-${createdURLs.length + 1}`
    createdURLs.push(value)
    activeURLs.add(value)
    return value
  }
  URL.revokeObjectURL = (value) => {
    revokedURLs.push(value)
    activeURLs.delete(value)
  }
  globalThis.Image = class {
    decode() { return decodeImage(this.src) }
  }
  const ownerBlob = () => new Blob(['mock-owner-image'], { type: 'image/png' })
  const ownerMedia = (index) => {
    const id = `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`
    return { id, url: `/api/account/appearance/media/${id}`, media_type: 'image/png', width: 64, height: 64, size_bytes: 16 }
  }
  function personal(version = '0', media = {}, overrides = {}) {
    const value = defaultPersonalAppearance()
    return { ...value, ...overrides, version, media: { ...value.media, ...media } }
  }
  function appearanceSettings(value = state.confirmedPersonalAppearance.value) {
    const { media, primary_color, ...settings } = value
    return { ...settings, primary_color, media: Object.fromEntries(Object.keys(media).map((slot) => [slot, 'keep'])) }
  }
  const channels = []
  class TestChannel {
    constructor(name) {
      this.name = name
      this.sent = []
      this.closed = false
      channels.push(this)
    }
    postMessage(value) { this.sent.push(value) }
    close() { this.closed = true }
    receive(data) { this.onmessage?.({ data }) }
  }
  // Store lifecycle hooks use these event targets; no browser or API is started.
  globalThis.document = new EventTarget()
  document.visibilityState = 'visible'
  globalThis.BroadcastChannel = TestChannel

  function defaultReads() {
    authApi.me = async () => ({ ...browserActor })
    preferencesApi.get = async () => {
      preferenceReads++
      return preferences()
    }
    settingsApi.watermark = async () => {
      watermarkReads++
      return watermark()
    }
    appearanceApi.get = async () => {
      appearanceReads++
      return personal()
    }
    appearanceApi.media = async () => {
      mediaReads++
      return ownerBlob()
    }
    decodeImage = async () => {}
  }
  async function login(actor) {
    auth.user.value = null
    browserActor = actor
    auth.user.value = { ...actor }
    await settle()
  }
  defaultReads()
  auth.user.value = { ...actorA }
  app = renderer.createApp({
    setup() {
      appearance.useAppearanceSync()
      return () => null
    },
  })
  app.mount({ children: [] })
  await settle()
  const channel = channels[0]
  assert.equal(channel.name, 'opscairn-appearance')
  assert.equal(state.effectiveShowAIOutputDetails.value, false)
  appearance.previewPersonalAppearance(personal(), true)
  assert.equal(state.effectiveShowAIOutputDetails.value, true)
  assert.equal(localSettings.size, 0, 'Preview keeps the output setting in this tab')
  appearance.previewPersonalAppearance(null)
  assert.equal(state.effectiveShowAIOutputDetails.value, false)
  appearance.saveAIOutputDetails(true)
  assert.equal(channel.sent.at(-1), 'ai-output-details-changed')

  const oldRead = deferred()
  let oldSignal
  preferencesApi.get = (signal) => {
    oldSignal = signal
    return oldRead.promise
  }
  const readingA = resultCode(appearance.loadPreferences())
  await settle()
  defaultReads()
  preferencesApi.get = async () => preferences(25, '1')
  await login(actorB)
  assert.equal(state.effectiveShowAIOutputDetails.value, false, 'Another account starts with its own display preference')
  assert.equal(oldSignal.aborted, true)
  oldRead.resolve(preferences(31, '9007199254740999'))
  assert.equal(await readingA, 'ERR_CANCELED')
  assert.deepEqual(state.preferences.value, preferences(25, '1'), 'An old user cannot install preferences after identity changes')

  const oldSave = deferred()
  let saveSignal
  preferencesApi.update = (_value, signal) => {
    saveSignal = signal
    return oldSave.promise
  }
  const savingB = resultCode(appearance.savePreferences(preferences(29, '1')))
  await settle()
  const sentBeforeChange = channel.sent.length
  defaultReads()
  await login(actorA)
  assert.equal(state.effectiveShowAIOutputDetails.value, true, 'The returning account recovers its browser preference')
  localSettings.clear()
  channel.receive('ai-output-details-changed')
  assert.equal(state.effectiveShowAIOutputDetails.value, false, 'The workspace tab reloads a changed browser preference')
  oldSave.resolve(preferences(29, '9007199254740999'))
  assert.equal(await savingB, 'ERR_CANCELED')
  assert.equal(saveSignal.aborted, true)
  assert.equal(channel.sent.length, sentBeforeChange, 'An obsolete save does not notify the new user')
  assert.deepEqual(state.preferences.value, preferences())

  const staleRead = deferred()
  preferencesApi.get = () => staleRead.promise
  const readingOlderVersion = appearance.loadPreferences()
  await settle()
  preferencesApi.update = async () => preferences(20, '9007199254740993')
  await appearance.savePreferences(preferences(20))
  staleRead.resolve(preferences(30, '9007199254740992'))
  assert.deepEqual(await readingOlderVersion, preferences(20, '9007199254740993'))
  assert.deepEqual(state.preferences.value, preferences(20, '9007199254740993'), 'Versions above JS integer precision remain ordered')
  assert.equal(channel.sent.at(-1), 'preferences-changed')

  const staleWatermark = deferred()
  settingsApi.watermark = () => staleWatermark.promise
  const readingOlderWatermark = appearance.loadWatermark()
  await settle()
  settingsApi.update = async (key) => {
    assert.equal(key, 'ui.watermark')
    return watermark('current-policy', '9007199254740993')
  }
  await appearance.saveWatermark({ value: watermark('current-policy').value, version: '0' })
  staleWatermark.resolve(watermark('old-policy', '9007199254740992'))
  assert.equal((await readingOlderWatermark).value.text, 'current-policy')
  assert.equal(state.watermark.value.value.text, 'current-policy')
  assert.equal(channel.sent.at(-1), 'watermark-changed')

  defaultReads()
  await login(actorA)
  const beforeForeignMessage = preferenceReads
  channel.receive({ terminal_font_size: 32, version: '999', type: 'preferences-changed' })
  await settle()
  assert.equal(preferenceReads, beforeForeignMessage, 'An object payload is not a preference update')
  assert.deepEqual(state.preferences.value, preferences())
  preferencesApi.get = async () => {
    preferenceReads++
    return preferences(19, '1')
  }
  channel.receive('preferences-changed')
  await settle()
  assert.equal(preferenceReads, beforeForeignMessage + 1)
  assert.equal(state.preferences.value.terminal_font_size, 19, 'A valid signal reads authenticated server values')
  settingsApi.watermark = async () => {
    watermarkReads++
    return watermark('server-policy', '1')
  }
  const beforePolicySignal = watermarkReads
  channel.receive('watermark-changed')
  await settle()
  assert.equal(watermarkReads, beforePolicySignal + 1)
  assert.equal(state.watermark.value.value.text, 'server-policy')
  assert.ok(channel.sent.every((message) => typeof message === 'string'), 'Notifications contain no configuration payload')

  const confirmedPreferences = state.preferences.value
  const beforeConflict = channel.sent.length
  preferencesApi.update = async () => { throw { response: { status: 409 } } }
  await assert.rejects(appearance.savePreferences(preferences(27, '1')), (error) => error.response?.status === 409)
  assert.equal(state.preferences.value, confirmedPreferences, 'A rejected save cannot optimistically replace confirmed preferences')
  assert.equal(channel.sent.length, beforeConflict, 'A rejected save does not announce a change')

  const beforeFocus = [preferenceReads, watermarkReads, appearanceReads]
  window.dispatchEvent(new Event('focus'))
  await settle()
  assert.deepEqual([preferenceReads, watermarkReads, appearanceReads], beforeFocus.map((value) => value + 1))
  document.visibilityState = 'hidden'
  document.dispatchEvent(new Event('visibilitychange'))
  await settle()
  assert.deepEqual([preferenceReads, watermarkReads, appearanceReads], beforeFocus.map((value) => value + 1))
  document.visibilityState = 'visible'
  document.dispatchEvent(new Event('visibilitychange'))
  await settle()
  assert.deepEqual([preferenceReads, watermarkReads, appearanceReads], beforeFocus.map((value) => value + 2))

  browserActor = actorB
  const beforeMismatch = preferenceReads
  assert.equal(await resultCode(appearance.loadPreferences()), 'ERR_CANCELED')
  assert.equal(preferenceReads, beforeMismatch, 'A changed shared login cookie is detected before loading preferences')
  assert.equal(auth.user.value, null)
  assert.equal(reloads, 1)
  assert.deepEqual(state.preferences.value, preferences())
  assert.deepEqual(state.watermark.value, watermark())
  assert.deepEqual(state.confirmedPersonalAppearance.value, personal())

  // Switch accounts at successive microtask boundaries around the identity
  // check. A save may finish for its original actor, but must never target B.
  for (let depth = 0; depth < 12; depth++) {
    defaultReads()
    await login(actorA)
    const identity = deferred()
    authApi.me = () => identity.promise
    const recipients = []
    preferencesApi.update = async (_value, signal) => {
      assert.equal(signal.aborted, false)
      recipients.push(browserActor.id)
      return preferences(21, '1')
    }
    const savingA = resultCode(appearance.savePreferences(preferences(21)))
    const switchAfter = (remaining) => {
      if (remaining > 0) queueMicrotask(() => switchAfter(remaining - 1))
      else {
        defaultReads()
        auth.user.value = null
        browserActor = actorB
        auth.user.value = { ...actorB }
      }
    }
    identity.resolve({ ...actorA })
    queueMicrotask(() => switchAfter(depth))
    await savingA
    await settle()
    assert.ok(recipients.every((id) => id === actorA.id), `A save crossed into B at microtask boundary ${depth}`)
  }

  defaultReads()
  await login(actorA)
  const oldAppearance = deferred()
  let oldAppearanceSignal
  appearanceApi.get = (signal) => {
    oldAppearanceSignal = signal
    return oldAppearance.promise
  }
  const oldAppearanceRequest = resultCode(appearance.loadPersonalAppearance())
  await settle()
  defaultReads()
  await login(actorB)
  const mediaBeforeOldAppearance = mediaReads
  oldAppearance.resolve(personal('9007199254740999', { avatar: ownerMedia(1) }))
  assert.equal(await oldAppearanceRequest, 'ERR_CANCELED')
  assert.equal(oldAppearanceSignal.aborted, true)
  assert.deepEqual(state.confirmedPersonalAppearance.value, personal(), 'A late appearance response cannot populate another user')
  assert.equal(mediaReads, mediaBeforeOldAppearance, 'Obsolete metadata cannot start a media download')

  const oldAppearanceSave = deferred()
  let oldAppearanceSaveSignal
  appearanceApi.update = (_settings, _files, signal) => {
    oldAppearanceSaveSignal = signal
    return oldAppearanceSave.promise
  }
  const oldAppearanceMutation = resultCode(appearance.savePersonalAppearance(appearanceSettings(), {}))
  await settle()
  const beforeOldSaveNotification = channel.sent.length
  defaultReads()
  await login(actorA)
  oldAppearanceSave.resolve(personal('9007199254740999', { page: ownerMedia(2) }))
  assert.equal(await oldAppearanceMutation, 'ERR_CANCELED')
  assert.equal(oldAppearanceSaveSignal.aborted, true)
  assert.equal(channel.sent.length, beforeOldSaveNotification)
  assert.deepEqual(state.confirmedPersonalAppearance.value, personal())

  const oldBlob = deferred()
  let oldBlobSignal
  appearanceApi.get = async () => personal('1', { avatar: ownerMedia(3) })
  appearanceApi.media = (_url, signal) => {
    oldBlobSignal = signal
    return oldBlob.promise
  }
  await appearance.loadPersonalAppearance()
  await settle()
  assert.equal(state.effectivePersonalAppearance.value.media.avatar, null, 'A server image remains hidden until downloaded and decoded')
  const beforeOldBlobURLs = createdURLs.length
  defaultReads()
  await login(actorB)
  oldBlob.resolve(ownerBlob())
  await settle()
  assert.equal(oldBlobSignal.aborted, true)
  assert.equal(createdURLs.length, beforeOldBlobURLs, 'An old user blob cannot allocate an object URL')
  assert.equal(state.effectivePersonalAppearance.value.media.avatar, null)

  const oldDecode = deferred()
  appearanceApi.get = async () => personal('1', { page: ownerMedia(4) })
  decodeImage = () => oldDecode.promise
  await appearance.loadPersonalAppearance()
  await settle()
  const undecodedURL = createdURLs.at(-1)
  assert.ok(activeURLs.has(undecodedURL))
  assert.equal(state.effectivePersonalAppearance.value.media.page, null)
  defaultReads()
  await login(actorA)
  assert.ok(revokedURLs.includes(undecodedURL), 'Switching users immediately releases an image still waiting for decode')
  assert.equal(activeURLs.has(undecodedURL), false)
  const revokedBeforeDecode = revokedURLs.filter((url) => url === undecodedURL).length
  oldDecode.resolve()
  await settle()
  assert.ok(revokedURLs.includes(undecodedURL), 'An obsolete decoded image releases its temporary object URL')
  assert.equal(revokedURLs.filter((url) => url === undecodedURL).length, revokedBeforeDecode, 'Completing obsolete decode does not revoke an already released URL again')
  assert.equal(state.effectivePersonalAppearance.value.media.page, null)

  const replacedDecode = deferred()
  appearanceApi.get = async () => personal('1', { avatar: ownerMedia(5) })
  decodeImage = () => replacedDecode.promise
  await appearance.loadPersonalAppearance()
  await settle()
  const replacedURL = createdURLs.at(-1)
  appearanceApi.get = async () => personal('2', { avatar: ownerMedia(6) })
  decodeImage = async () => {}
  await appearance.loadPersonalAppearance()
  await settle()
  const replacementURL = state.effectivePersonalAppearance.value.media.avatar.url
  assert.equal(state.effectivePersonalAppearance.value.media.avatar.id, ownerMedia(6).id)
  assert.match(replacementURL, /^blob:/)
  replacedDecode.resolve()
  await settle()
  assert.ok(revokedURLs.includes(replacedURL))
  assert.equal(state.effectivePersonalAppearance.value.media.avatar.url, replacementURL, 'An older decode cannot displace a replacement image')
  appearanceApi.get = async () => personal('3')
  await appearance.loadPersonalAppearance()
  assert.ok(revokedURLs.includes(replacementURL), 'Removing a confirmed image revokes its cached object URL')
  assert.equal(state.effectivePersonalAppearance.value.media.avatar, null)

  appearanceApi.get = async () => personal('4', { workspace: ownerMedia(7) })
  decodeImage = async () => { throw new Error('Undecodable image') }
  await appearance.loadPersonalAppearance()
  await settle()
  const failedURL = createdURLs.at(-1)
  assert.ok(revokedURLs.includes(failedURL))
  assert.equal(state.confirmedPersonalAppearance.value.media.workspace.id, ownerMedia(7).id)
  assert.equal(state.effectivePersonalAppearance.value.media.workspace, null, 'Decode failures fall back without exposing an unverified image')
  appearanceApi.get = async () => personal('5', { terminal: ownerMedia(8) })
  appearanceApi.media = async () => { throw { response: { status: 403 } } }
  const beforeDeniedURLs = createdURLs.length
  await appearance.loadPersonalAppearance()
  await settle()
  assert.equal(createdURLs.length, beforeDeniedURLs)
  assert.equal(state.effectivePersonalAppearance.value.media.terminal, null, 'Unavailable owner media uses the default slot')

  appearanceApi.get = async () => personal('6', { avatar: { ...ownerMedia(9), url: 'https://outside.invalid/image.png' } })
  let externalMediaCalls = 0
  appearanceApi.media = async () => {
    externalMediaCalls++
    return ownerBlob()
  }
  await appearance.loadPersonalAppearance()
  await settle()
  assert.equal(externalMediaCalls, 0, 'Only the authenticated owner media route may be downloaded')
  assert.equal(state.effectivePersonalAppearance.value.media.avatar, null)

  const sharedDownload = deferred()
  let sharedDownloads = 0
  appearanceApi.get = async () => personal('7', { avatar: ownerMedia(10) })
  appearanceApi.media = async () => {
    sharedDownloads++
    return sharedDownload.promise
  }
  decodeImage = async () => {}
  await appearance.loadPersonalAppearance()
  await appearance.loadPersonalAppearance()
  assert.equal(sharedDownloads, 1, 'Repeated metadata reads share an in-flight owner image download')
  sharedDownload.resolve(ownerBlob())
  await settle()
  assert.equal(state.effectivePersonalAppearance.value.media.avatar.id, ownerMedia(10).id)

  let appearanceWrites = 0
  const preview = personal('7', { avatar: { ...ownerMedia(11), url: 'blob:local-unsaved-preview' } }, { page_mask_opacity: 35, primary_color: '#f97316' })
  const beforePreviewNotification = channel.sent.length
  appearanceApi.update = async () => {
    appearanceWrites++
    return personal('8')
  }
  appearance.previewPersonalAppearance(preview)
  await settle()
  assert.equal(state.effectivePersonalAppearance.value.page_mask_opacity, 35)
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#f97316')
  assert.equal(state.effectivePersonalAppearance.value.media.avatar.url, 'blob:local-unsaved-preview')
  assert.equal(state.confirmedPersonalAppearance.value.version, '7')
  assert.equal(appearanceWrites, 0)
  assert.equal(channel.sent.length, beforePreviewNotification, 'A local preview neither saves nor broadcasts')
  appearanceApi.media = async () => ownerBlob()
  appearanceApi.get = async () => personal('8', { avatar: ownerMedia(12) }, { page_mask_opacity: 60, primary_color: '#7c3aed' })
  await appearance.loadPersonalAppearance()
  await settle()
  assert.equal(state.effectivePersonalAppearance.value.page_mask_opacity, 35, 'Background refresh does not overwrite an active preview')
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#f97316')
  appearance.previewPersonalAppearance(null)
  assert.equal(state.effectivePersonalAppearance.value.page_mask_opacity, 60)
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#7c3aed', 'Cancel restores the latest saved accent')
  assert.equal(state.effectivePersonalAppearance.value.media.avatar.id, ownerMedia(12).id, 'Cancel restores the newest server baseline')
  assert.match(state.effectivePersonalAppearance.value.media.avatar.url, /^blob:/)

  const staleAppearanceVersion = deferred()
  appearanceApi.get = () => staleAppearanceVersion.promise
  const readingOldAppearanceVersion = appearance.loadPersonalAppearance()
  await settle()
  appearanceApi.update = async (settings) => {
    appearanceWrites++
    assert.equal(settings.primary_color, '#f97316', 'A full appearance update includes the chosen accent')
    return personal('9007199254740993', {}, { page_mask_opacity: 72, primary_color: settings.primary_color })
  }
  appearance.previewPersonalAppearance(preview)
  await appearance.savePersonalAppearance({ ...appearanceSettings(), primary_color: '#f97316' }, {})
  staleAppearanceVersion.resolve(personal('9007199254740992', {}, { page_mask_opacity: 12, primary_color: '#000000' }))
  assert.equal((await readingOldAppearanceVersion).page_mask_opacity, 72)
  assert.equal(state.effectivePersonalAppearance.value.page_mask_opacity, 72, 'Successful save ends the local preview')
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#f97316', 'An older response cannot roll back the saved accent')
  assert.equal(channel.sent.at(-1), 'appearance-changed')
  appearance.previewPersonalAppearance({ ...preview, primary_color: '#7c3aed' })
  const beforeAppearanceConflict = channel.sent.length
  appearanceApi.update = async () => { throw { response: { status: 409 } } }
  await assert.rejects(appearance.savePersonalAppearance(appearanceSettings(), {}), (error) => error.response?.status === 409)
  assert.equal(state.effectivePersonalAppearance.value.page_mask_opacity, 35, 'A failed save retains the local preview')
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#7c3aed')
  assert.equal(state.confirmedPersonalAppearance.value.primary_color, '#f97316')
  assert.equal(channel.sent.length, beforeAppearanceConflict)
  appearance.previewPersonalAppearance(null)
  assert.equal(state.effectivePersonalAppearance.value.page_mask_opacity, 72)
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#f97316')

  defaultReads()
  await login(actorA)
  appearanceApi.get = async () => {
    appearanceReads++
    return personal('1', {}, { terminal_mask_opacity: 42, primary_color: '#7c3aed' })
  }
  const beforeAppearanceSignal = appearanceReads
  channel.receive({ type: 'appearance-changed', media: { avatar: 'blob:untrusted-payload' } })
  await settle()
  assert.equal(appearanceReads, beforeAppearanceSignal)
  channel.receive('appearance-changed')
  await settle()
  assert.equal(appearanceReads, beforeAppearanceSignal + 1)
  assert.equal(state.effectivePersonalAppearance.value.terminal_mask_opacity, 42)
  assert.equal(state.effectivePersonalAppearance.value.primary_color, '#7c3aed', 'Cross-tab invalidation preserves the server accent')

  const form = new FormData()
  form.append('settings', JSON.stringify(appearanceSettings()))
  form.append('avatar', new Blob(['mock-avatar'], { type: 'image/png' }), 'avatar.png')
  await request({
    url: '/unit-only/multipart', method: 'PUT', data: form,
    headers: { 'Content-Type': 'application/json' },
    adapter: async (config) => {
      assert.equal(config.data, form, 'Multipart data must not be JSON serialized')
      assert.ok(config.data instanceof FormData)
      assert.equal(JSON.parse(config.data.get('settings')).primary_color, '#7c3aed')
      assert.equal(config.data.get('avatar').name, 'avatar.png')
      assert.doesNotMatch(String(config.headers.get('Content-Type')), /application\/json/i)
      return { data: { ok: true }, status: 200, statusText: 'OK', headers: {}, config }
    },
  })

  const allSlots = Object.fromEntries(['avatar', 'page', 'workspace', 'terminal'].map((slot, index) => [slot, ownerMedia(20 + index)]))
  appearanceApi.get = async () => {
    appearanceReads++
    return personal('2', allSlots)
  }
  await appearance.loadPersonalAppearance()
  await settle()
  const downloadedSlotURLs = Object.values(state.effectivePersonalAppearance.value.media).map((image) => image.url)
  assert.equal(new Set(downloadedSlotURLs).size, 4)
  assert.ok(downloadedSlotURLs.every((url) => activeURLs.has(url)))

  const beforeLogout = [preferenceReads, watermarkReads, appearanceReads]
  auth.user.value = null
  channel.receive('preferences-changed')
  channel.receive('appearance-changed')
  window.dispatchEvent(new Event('focus'))
  document.dispatchEvent(new Event('visibilitychange'))
  await settle()
  assert.deepEqual([preferenceReads, watermarkReads, appearanceReads], beforeLogout, 'Logged-out pages do not refresh appearance')
  appearance.previewPersonalAppearance(preview)
  const clearedAppearance = personal()
  clearedAppearance.media = { avatar: null, page: null, workspace: null, terminal: null }
  assert.deepEqual(state.effectivePersonalAppearance.value, clearedAppearance, 'Logged-out pages reject a late local preview')
  assert.equal(activeURLs.size, 0, 'Identity cleanup releases all downloaded object URLs')
  assert.ok(downloadedSlotURLs.every((url) => revokedURLs.includes(url)), 'Logout releases avatar and all three background slots')
  app.unmount()
  app = undefined
  assert.equal(channel.closed, true)
  browserActor = actorA
  auth.user.value = { ...actorA }
  window.dispatchEvent(new Event('focus'))
  document.dispatchEvent(new Event('visibilitychange'))
  await settle()
  assert.deepEqual([preferenceReads, watermarkReads, appearanceReads], beforeLogout, 'Unmount removes identity and browser listeners')
  console.log('appearance identity, media, preview, multipart, version and lifecycle checks passed')
} finally {
  app?.unmount()
  globalThis.window = previous.window
  globalThis.document = previous.document
  globalThis.BroadcastChannel = previous.BroadcastChannel
  globalThis.Image = previous.Image
  URL.createObjectURL = previous.createObjectURL
  URL.revokeObjectURL = previous.revokeObjectURL
  await server.close()
}
