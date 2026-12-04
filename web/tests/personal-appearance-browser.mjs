// Opt-in acceptance against a newly provisioned, disposable Panel/PG/Vite.
// No API routes are mocked. Services, users and authorized Agent/SSH fixtures
// are supplied by the private runtime JSON; this script never launches them.
import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { spawn } from 'node:child_process'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, isAbsolute, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { assertQuadrants, canvasFixture, decodedPixels, rejectedFixtures, withOrientation } from './appearance-media-fixtures.mjs'

assert.equal(process.env.OPSCAIRN_PERSONAL_APPEARANCE_ACCEPTANCE, '1', 'explicit disposable-fixture opt-in required')
assert.ok(process.env.OPSCAIRN_PERSONAL_APPEARANCE_RUNTIME, 'private runtime JSON required')
const runtime = JSON.parse(await readFile(process.env.OPSCAIRN_PERSONAL_APPEARANCE_RUNTIME, 'utf8'))
const transientSecrets = []
const origin = new URL(runtime.origin).origin
assert.ok(['127.0.0.1', 'localhost', '[::1]'].includes(new URL(origin).hostname), 'acceptance is restricted to loopback instances')
for (const actor of [runtime.admin, runtime.user]) {
  assert.ok(actor?.username && actor?.password, 'isolated admin and ordinary accounts required')
}
assert.notEqual(runtime.admin.username, runtime.user.username)
process.on('uncaughtException', (error) => {
  let message = String(error.stack ?? error.message)
  for (const actor of [runtime.admin, runtime.user]) message = message.replaceAll(actor.password, '[redacted]')
  for (const secret of transientSecrets) message = message.replaceAll(secret, '[redacted]')
  console.error(`FAIL personal appearance acceptance: ${message}`)
  process.exitCode = 1
})
const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const evidence = resolve(process.env.OPSCAIRN_PERSONAL_APPEARANCE_EVIDENCE ?? runtime.evidenceDir ?? join(root, 'work/personal-appearance-evidence'))
const evidenceRelative = relative(join(root, 'work'), evidence)
assert.ok(!evidenceRelative.startsWith('..') && !isAbsolute(evidenceRelative), 'evidence must stay in the ignored local work directory')
await mkdir(evidence, { recursive: true, mode: 0o700 })
const { chromium, request: requestFactory } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM ?? '/usr/bin/chromium', headless: true, args: ['--no-sandbox'] })
const endpoint = '/api/account/appearance'
const slots = ['avatar', 'page', 'workspace', 'terminal']
const wallpaperSlots = ['page', 'workspace', 'terminal']
const opacityKeys = ['page_mask_opacity', 'workspace_mask_opacity', 'terminal_mask_opacity', 'page_text_opacity', 'workspace_text_opacity', 'terminal_text_opacity']
const opacityLabels = {
  page_mask_opacity: '管理页面背景遮罩', workspace_mask_opacity: '工作台背景遮罩', terminal_mask_opacity: '终端背景遮罩',
  page_text_opacity: '管理页面文字不透明度', workspace_text_opacity: '工作台文字不透明度', terminal_text_opacity: '终端文字不透明度',
}
const defaults = Object.fromEntries(opacityKeys.map((key) => [key, key.includes('_text_') ? 100 : 80]))
const contexts = []
const errors = []
const results = []
const screenshots = []
const terminalFacts = []
const temporaryFiles = []
let completed = false
let ordinary
let administrator
let originalUser
let originalAdmin
let originalWatermark
let fixtureVerified = false
let originalFontPreferences
const sources = [
  'web/src/App.vue', 'web/src/styles/theme.css', 'web/src/stores/appearance.ts',
  'web/src/components/UserMenu.vue', 'web/src/components/PersonalAppearanceSettings.vue',
  'web/src/components/TerminalSession.vue', 'web/src/views/TerminalView.vue', 'web/src/apis/appearance.ts',
  'web/src/personalPrimaryColor.ts',
  'web/src/components/FileTextEditor.vue',
]
const sourceHashes = Object.fromEntries(await Promise.all(sources.map(async (path) => [path, createHash('sha256').update(await readFile(join(root, path))).digest('hex')])))
function checked(label) {
  results.push(label)
  console.log(`PASS ${label}`)
}
async function login(page, actor) {
  await page.goto(origin + '/login')
  await page.getByRole('textbox', { name: '用户名', exact: true }).fill(actor.username)
  await page.getByRole('textbox', { name: '密码', exact: true }).fill(actor.password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.waitForURL((url) => url.pathname !== '/login')
}
async function authenticated(actor, options = {}) {
  const context = await browser.newContext({
    ignoreHTTPSErrors: true, viewport: { width: 1440, height: 1000 }, deviceScaleFactor: 2, ...options,
  })
  contexts.push(context)
  await context.addInitScript(() => {
    window.personalAppearanceResizes = []
    window.personalAppearanceBroadcasts = []
    const send = WebSocket.prototype.send
    WebSocket.prototype.send = function (data) {
      if (typeof data === 'string') {
        try {
          const value = JSON.parse(data)
          if (value.type === 'resize') window.personalAppearanceResizes.push({ cols: value.cols, rows: value.rows })
        } catch {}
      }
      return send.call(this, data)
    }
    const post = BroadcastChannel.prototype.postMessage
    BroadcastChannel.prototype.postMessage = function (data) {
      window.personalAppearanceBroadcasts.push(this.name)
      return post.call(this, data)
    }
  })
  const page = await context.newPage()
  page.on('pageerror', () => errors.push('browser page error'))
  await login(page, actor)
  return { page, context }
}
async function nativeIdentitySession(actor) {
  // Playwright's normal targets emulate every tab as visible. This isolated
  // browser keeps native activation events for the account-boundary case.
  const profile = await mkdtemp(join(tmpdir(), 'opscairn-profile-native-'))
  const nativeProcess = spawn(process.env.OPSCAIRN_CHROMIUM ?? '/usr/bin/chromium', ['--headless=new', '--no-sandbox', '--disable-dev-shm-usage',
    '--disable-background-networking', '--disable-component-update', '--no-first-run', '--no-default-browser-check',
    '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank'], { stdio: ['ignore', 'ignore', 'pipe'] })
  let nativeBrowser
  async function close() {
    await nativeBrowser?.close()
    if (nativeProcess.exitCode === null) {
      nativeProcess.kill('SIGTERM')
      await new Promise((resolve) => nativeProcess.once('exit', resolve))
    }
    await rm(profile, { recursive: true, force: true })
  }
  try {
    const address = await new Promise((resolve, reject) => {
      let stderr = ''
      const timer = setTimeout(() => reject(new Error('native lifecycle browser startup timed out')), 15000)
      nativeProcess.once('exit', (code) => {
        clearTimeout(timer)
        reject(new Error(`native lifecycle browser exited ${code}`))
      })
      nativeProcess.stderr.on('data', (chunk) => {
        stderr += chunk.toString()
        const match = stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/)
        if (match) {
          clearTimeout(timer)
          resolve(match[1])
        }
      })
    })
    nativeBrowser = await chromium.connectOverCDP(address, { noDefaults: true })
    const context = nativeBrowser.contexts()[0]
    const page = await context.newPage()
    await page.setViewportSize({ width: 1440, height: 1000 })
    page.on('pageerror', () => errors.push('browser page error'))
    await login(page, actor)
    return { page, context, close }
  } catch (error) {
    await close()
    throw error
  }
}
async function readAppearance(page) {
  const response = await page.request.get(origin + endpoint)
  assert.equal(response.status(), 200)
  return response.json()
}
function settings(current, values = {}, actions = {}) {
  return {
    version: current.version,
    primary_color: current.primary_color,
    ...Object.fromEntries(opacityKeys.map((key) => [key, current[key]])),
    ...(current.mobile ? { mobile: current.mobile } : {}),
    ...values,
    media: Object.fromEntries((current.mobile ? [...slots, ...wallpaperSlots.map((slot) => `mobile_${slot}`)] : slots)
      .map((slot) => [slot, actions[slot] ?? 'keep'])),
  }
}
async function putAppearance(page, configuration, files = {}, extraParts = {}) {
  const multipart = { settings: JSON.stringify(configuration), ...extraParts }
  for (const [slot, file] of Object.entries(files)) multipart[slot] = { name: file.name, mimeType: file.mimeType, buffer: file.buffer }
  return page.request.put(origin + endpoint, { multipart, headers: { Origin: origin } })
}
async function saveAppearance(page, values = {}, files = {}, actions = {}) {
  const current = await readAppearance(page)
  const replacements = Object.fromEntries(Object.keys(files).map((slot) => [slot, 'replace']))
  const response = await putAppearance(page, settings(current, values, { ...replacements, ...actions }), files)
  assert.equal(response.status(), 200)
  return response.json()
}
async function mediaResponse(page, media, headers = {}) {
  assert.ok(media.url.startsWith(endpoint + '/media/'))
  return page.request.get(origin + media.url, { headers })
}
async function assertMedia(page, media, { order, width, height, transparent = false } = {}) {
  assert.match(media.id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i)
  assert.ok(media.width > 0 && media.height > 0 && media.size_bytes > 0)
  const response = await mediaResponse(page, media)
  assert.equal(response.status(), 200)
  const headers = response.headers()
  assert.equal(headers['content-type'], media.media_type)
  assert.equal(headers['x-content-type-options'], 'nosniff')
  assert.match(headers['cache-control'], /private/)
  assert.match(headers['cache-control'], /no-cache/)
  assert.ok(headers.etag)
  const body = await response.body()
  assert.equal(body.length, media.size_bytes)
  const decoded = await decodedPixels(page, body, media.media_type)
  assert.equal(decoded.width, media.width)
  assert.equal(decoded.height, media.height)
  if (width) assert.equal(decoded.width, width)
  if (height) assert.equal(decoded.height, height)
  assertQuadrants(decoded, order)
  if (transparent) assert.equal(decoded.edgeAlpha, 0, 'normalized PNG retains real transparent pixels')
  const conditional = await mediaResponse(page, media, { 'If-None-Match': headers.etag })
  assert.equal(conditional.status(), 304)
  assert.equal((await conditional.body()).length, 0)
  return headers.etag
}
async function appearanceDialog(page) {
  await page.getByRole('button', { name: '个人菜单', exact: true }).click()
  await page.getByRole('menuitem', { name: '个人外观', exact: true }).click()
  const dialog = page.getByRole('region', { name: '个人外观', exact: true })
  await dialog.waitFor()
  await dialog.locator('input[aria-label="管理页面背景遮罩"]').waitFor()
  await dialog.evaluate((element) => Promise.all(element.getAnimations({ subtree: true })
    .filter((animation) => animation.effect?.getTiming().iterations !== Infinity)
    .map((animation) => animation.finished.catch(() => {}))))
  return dialog
}
async function fillOpacities(dialog, values) {
  for (const [key, value] of Object.entries(values)) await dialog.locator(`input[aria-label="${opacityLabels[key]}"]`).fill(String(value))
}
async function choosePrimary(page, dialog, color) {
  await dialog.locator('.el-color-picker').click()
  const popper = page.locator('.personal-appearance-color-popper:visible')
  await popper.waitFor()
  await popper.locator('input').fill(color)
  await popper.getByRole('button', { name: /^(OK|确定)$/ }).click()
}
async function primaryState(page) {
  return page.evaluate(() => {
    const style = getComputedStyle(document.documentElement)
    const keys = ['--oc-primary', '--oc-selected', '--el-color-primary', '--el-color-primary-light-3', '--el-color-primary-light-9', '--el-color-primary-dark-2', '--personal-primary-fill', '--oc-success', '--oc-danger']
    return Object.fromEntries(keys.map((key) => [key, style.getPropertyValue(key).trim()]))
  })
}
async function selectImage(dialog, slot, fixture) {
  const names = { avatar: '更换头像', page: '选择管理页面背景', workspace: '选择工作台背景', terminal: '选择终端背景' }
  const picker = dialog.getByRole('button', { name: names[slot.replace(/^mobile_/, '')], exact: true })
  const [previous] = await picker.locator('img').elementHandles()
  const [chooser] = await Promise.all([dialog.page().waitForEvent('filechooser'), picker.click()])
  assert.equal(await chooser.element().getAttribute('data-slot'), slot)
  await chooser.setFiles({ name: fixture.name, mimeType: fixture.mimeType, buffer: fixture.buffer })
  if (previous) {
    await dialog.page().waitForFunction((img) => !img.isConnected, previous)
    await previous.dispose()
  }
  const preview = picker.locator('img[src^="blob:"]')
  await preview.evaluate((image) => image.decode())
}

async function deviceWallpapers() {
  const { page: desktop } = await authenticated(runtime.user)
  const { page: mobile } = await authenticated(runtime.user, {
    viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true,
  })
  const inherited = await readAppearance(desktop)
  assert.ok(runtime.legacyAppearance, 'device acceptance requires a snapshot taken before migrating the same fixture account')
  const legacy = runtime.legacyAppearance
  assert.equal(inherited.version, legacy.version)
  assert.equal(inherited.media.avatar?.id, legacy.media.avatar?.id)
  for (const field of opacityKeys) {
    assert.equal(inherited[field], legacy[field])
    assert.equal(inherited.mobile[field], legacy[field])
  }
  for (const slot of wallpaperSlots) {
    const original = inherited.media[slot]
    const copy = inherited.media[`mobile_${slot}`]
    assert.equal(original.id, legacy.media[slot].id)
    assert.notEqual(copy.id, original.id)
    assert.deepEqual(await (await mediaResponse(mobile, copy)).body(), await (await mediaResponse(desktop, original)).body())
  }
  const fontRequest = (page) => page.request.get(origin + '/api/account/preferences').then(response => response.json())
  const fonts = await fontRequest(desktop)
  assert.deepEqual(fonts, runtime.legacyFonts)
  checked('migration keeps the three old desktop IDs and copies their image bytes and opacities to independent mobile slots')

  const desktopSettings = await appearanceDialog(desktop)
  const mobileSettings = await appearanceDialog(mobile)
  assert.equal(await desktopSettings.getByRole('radio', { name: '桌面端' }).isChecked(), true)
  assert.equal(await mobileSettings.getByRole('radio', { name: '移动端' }).isChecked(), true)
  await waitRegionImage(mobile, 'page')
  assert.equal((await regionStyle(mobile, 'page')).textAlpha, `${legacy.page_text_opacity}%`)
  const desktopPNG = runtime.desktopWallpaperPath
    ? { name: 'desktop-wallpaper.png', mimeType: 'image/png', buffer: await readFile(runtime.desktopWallpaperPath) }
    : await canvasFixture(desktop, { width: 960, height: 540 })
  await selectImage(desktopSettings, 'page', desktopPNG)
  await fillOpacities(desktopSettings, { page_mask_opacity: 29, page_text_opacity: 92, workspace_mask_opacity: 37, terminal_text_opacity: 83 })
  await desktopSettings.getByRole('button', { name: '预览', exact: true }).click()
  await desktop.waitForFunction(() => getComputedStyle(document.documentElement).getPropertyValue('--personal-text-alpha').trim() === '92%')
  assert.deepEqual(await readAppearance(mobile), inherited)
  await desktopSettings.locator('.appearance-wallpaper-device').getByText('移动端', { exact: true }).click()
  await desktop.waitForFunction((opacity) => getComputedStyle(document.documentElement).getPropertyValue('--personal-text-alpha').trim() === opacity, `${legacy.page_text_opacity}%`)
  await desktopSettings.locator('.appearance-wallpaper-device').getByText('桌面端', { exact: true }).click()
  await desktopSettings.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(desktopSettings)
  const desktopSaved = await readAppearance(desktop)
  assert.notEqual(desktopSaved.media.page.id, inherited.media.page.id)
  assert.equal(desktopSaved.page_mask_opacity, 29)
  assert.equal(desktopSaved.page_text_opacity, 92)
  assert.equal(desktopSaved.workspace_mask_opacity, 37)
  assert.equal(desktopSaved.terminal_text_opacity, 83)
  assert.deepEqual(desktopSaved.mobile, inherited.mobile)
  for (const slot of wallpaperSlots) assert.deepEqual(desktopSaved.media[`mobile_${slot}`], inherited.media[`mobile_${slot}`])
  await mobile.reload()
  assert.equal((await waitRegionImage(mobile, 'page')).textAlpha, `${legacy.page_text_opacity}%`)
  const settings = mobile.getByRole('region', { name: '个人外观', exact: true })
  await settings.waitFor()
  assert.equal(await settings.locator('input[aria-label="管理页面背景遮罩"]').inputValue(), String(legacy.page_mask_opacity))
  assert.equal(await settings.getByRole('button', { name: '选择管理页面背景' }).locator('img').getAttribute('src'),
    inherited.media.mobile_page.url)
  checked('device preview stays local, switching the preview preserves both drafts, and the first desktop edit leaves mobile unchanged after reload')
  await desktopSettings.locator('.appearance-wallpaper-device').scrollIntoViewIfNeeded()
  await capture(desktop, 'device-wallpaper-desktop', desktopSettings.locator('.appearance-wallpaper-device'))
  await settings.locator('.appearance-wallpaper-device').scrollIntoViewIfNeeded()
  const mobileBounds = await settings.locator('.appearance-wallpaper-device').boundingBox()
  assert.ok(mobileBounds.x >= 0 && mobileBounds.x + mobileBounds.width <= 390)
  await capture(mobile, 'device-wallpaper-mobile', settings.locator('.appearance-wallpaper-device'))

  const mobileOld = desktopSaved.media.mobile_page
  const picker = settings.getByRole('button', { name: '选择管理页面背景' })
  await picker.focus()
  await settings.getByRole('button', { name: '移除管理页面背景' }).click()
  await fillOpacities(settings, { page_text_opacity: 0, workspace_mask_opacity: 27, terminal_mask_opacity: 42, terminal_text_opacity: 0 })
  await settings.getByRole('button', { name: '预览', exact: true }).click()
  await waitRegionImage(mobile, 'page', false)
  await assertRecoveryText(settings)
  assert.equal((await mediaResponse(mobile, mobileOld)).status(), 200)
  await settings.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(settings)
  assert.equal((await mediaResponse(mobile, mobileOld)).status(), 404)
  await mobile.reload()
  await settings.locator('input[aria-label="管理页面背景遮罩"]').waitFor()
  const cleared = await readAppearance(mobile)
  assert.deepEqual(cleared.media.page, desktopSaved.media.page)
  assert.equal(cleared.media.mobile_page, null)
  assert.equal(cleared.mobile.workspace_mask_opacity, 27)
  assert.equal(cleared.mobile.terminal_text_opacity, 0)
  assert.equal((await waitRegionImage(mobile, 'page', false)).textAlpha, '0%')
  await assertRecoveryText(settings)
  await fillOpacities(settings, { page_text_opacity: 86, terminal_text_opacity: 94 })
  await settings.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(settings)
  await mobile.reload()
  await settings.locator('input[aria-label="管理页面背景遮罩"]').waitFor()
  assert.equal((await waitRegionImage(mobile, 'page', false)).textAlpha, '86%')
  assert.equal((await readAppearance(mobile)).mobile.terminal_text_opacity, 94)
  assert.deepEqual(await fontRequest(mobile), fonts)
  assert.deepEqual((await readAppearance(mobile)).media.avatar, inherited.media.avatar)
  checked('mobile removal stays empty after saving and refreshing; zero text opacity remains recoverable; desktop, avatar and terminal fonts stay intact')

  for (const [source, workspaceMask, terminalMask, terminalText] of [[desktop, 37, 65, 83], [mobile, 27, 42, 94]]) {
    const workspace = await source.context().newPage()
    try {
      await workspace.goto(origin + (runtime.agentWorkspacePath ?? '/workspace'))
      const style = await waitRegionImage(workspace, 'workspace')
      assert.ok(style.backgroundImage.includes(`rgba(17, 17, 17, ${workspaceMask / 100})`))
      if (runtime.agentWorkspacePath) {
        await workspace.waitForFunction(() => {
          const files = document.querySelector('button[aria-label="文件"]')
          return files && !files.disabled
        })
        await waitTerminalAppearance(workspace, terminalText, terminalMask)
      }
    } finally {
      await workspace.close()
    }
  }
  checked(runtime.agentWorkspacePath
    ? 'desktop and mobile render their saved workspace and terminal values in a live Agent session'
    : 'desktop and mobile render their saved workspace values in the real workspace route')
}
async function cancelDialog(page, dialog, dirty = true) {
  if (dirty) {
    await dialog.getByRole('button', { name: '取消', exact: true }).click()
    const confirmation = page.getByRole('dialog').filter({ hasText: '放弃未保存的修改' })
    await confirmation.getByRole('button', { name: '放弃修改', exact: true }).click()
  }
  await waitForCleanSettings(dialog)
}
async function waitForCleanSettings(section) {
  await section.locator('button:disabled:not(.is-loading)').filter({ hasText: /^保存$/ }).waitFor()
}
async function capture(page, name, component) {
  const full = `${name}-full.png`
  await page.screenshot({ path: join(evidence, full), fullPage: true, animations: 'disabled' })
  screenshots.push(full)
  if (component) {
    const panel = component.locator('.el-dialog').first()
    const selected = await panel.count() ? panel : component
    const crop = `${name}-component.png`
    await selected.screenshot({ path: join(evidence, crop), animations: 'disabled' })
    screenshots.push(crop)
  }
}
async function saveInDialog(page, values) {
  const dialog = await appearanceDialog(page)
  await fillOpacities(dialog, values)
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(dialog)
  const current = await readAppearance(page)
  for (const [key, value] of Object.entries(values)) assert.equal(current[key], value)
  return current
}
async function setTerminalFont(page, family, size = 13) {
  const current = await (await page.request.get(origin + '/api/account/preferences')).json()
  if (current.terminal_font_family === family && current.terminal_font_size === size) return
  await page.getByRole('button', { name: '个人菜单', exact: true }).click()
  await page.getByRole('menuitem', { name: '终端设置', exact: true }).click()
  const dialog = page.getByRole('region', { name: '终端设置', exact: true })
  await dialog.locator('input[aria-label="终端字号"]').waitFor()
  await dialog.locator('.el-select__wrapper').click()
  const names = { hack: 'Hack Nerd Font Mono', 'fira-code': 'Fira Code', 'jetbrains-mono': 'JetBrains Mono' }
  await page.getByRole('option', { name: names[family], exact: true }).click()
  await dialog.locator('input[aria-label="终端字号"]').fill(String(size))
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(dialog)
}
async function regionStyle(page, region) {
  return page.locator(`[data-appearance-region="${region}"]`).evaluate((element) => {
    const style = getComputedStyle(element)
    return { backgroundImage: style.backgroundImage, backgroundSize: style.backgroundSize, opacity: style.opacity, textAlpha: style.getPropertyValue('--personal-text-alpha').trim() }
  })
}
async function waitRegionImage(page, region, enabled = true) {
  await page.waitForFunction(({ region, enabled }) => {
    const element = document.querySelector(`[data-appearance-region="${region}"]`)
    if (!element) return false
    return getComputedStyle(element).backgroundImage.includes('blob:') === enabled
  }, { region, enabled })
  return regionStyle(page, region)
}
function wireTerminal(page, name) {
  const terminal = { page, name, sockets: 0, output: '' }
  page.on('pageerror', () => errors.push('browser page error'))
  page.on('websocket', (socket) => {
    if (!new URL(socket.url()).pathname.startsWith('/api/')) return
    terminal.sockets++
    socket.on('framereceived', ({ payload }) => {
      // The actual terminal protocol renders binary PTY frames. String frames
      // carry latency/personal-space control messages and are not stdout.
      if (!Buffer.isBuffer(payload)) return
      terminal.output = (terminal.output + payload.toString('utf8')).slice(-131072)
    })
  })
  return terminal
}
async function remoteState(terminal, initialize = false) {
  const marker = `media-${terminal.name}`
  const prefix = initialize ? `export OPSCAIRN_MEDIA_MARK=${marker}; printf '\\033[31mMEDIA_ANSI16\\033[0m \\033[38;5;202mMEDIA_ANSI256\\033[0m \\033[38;2;10;200;90mMEDIA_RGB\\033[0m \\033[2mMEDIA_DIM\\033[0m \\033[44mMEDIA_BG\\033[0m MEDIA_NORMAL\\n'; ` : ''
  const command = `${prefix}printf '\\nMEDIA_STATE pid=%s marker=%s dims=' "$$" "$OPSCAIRN_MEDIA_MARK"; stty size`
  terminal.output = ''
  await terminal.page.locator('.xterm:visible textarea').focus()
  await terminal.page.keyboard.type(command)
  await terminal.page.keyboard.press('Enter')
  const pattern = new RegExp(`MEDIA_STATE pid=(\\d+) marker=(${marker}) dims=(\\d+)[ \\t]+(\\d+)`)
  const deadline = Date.now() + 10000
  let match
  while (!(match = terminal.output.match(pattern)) && Date.now() < deadline) await new Promise((resolve) => setTimeout(resolve, 50))
  assert.ok(match, 'actual remote Shell returns its PID variable and stty dimensions')
  return { pid: match[1], marker: match[2], rows: Number(match[3]), cols: Number(match[4]) }
}
async function terminalStyle(page) {
  // Compare the real painted blink phase, rather than sampling a visible block
  // against its deliberately transparent half-cycle a few milliseconds later.
  const paintedCursor = await page.waitForFunction(() => {
    const cursor = [...document.querySelectorAll('[data-testid="session-terminal"] .xterm-cursor')].find((element) => element.getBoundingClientRect().width > 0)
    if (!cursor) return false
    const style = getComputedStyle(cursor)
    const color = cursor.classList.contains('xterm-cursor-outline') ? style.outlineColor : style.backgroundColor
    return color !== 'rgba(0, 0, 0, 0)' ? color : false
  })
  const cursorColor = await paintedCursor.jsonValue()
  const state = await page.locator('[data-testid="session-terminal"]:visible').evaluate((element) => {
    const style = getComputedStyle(element)
    const glyphs = [...element.querySelectorAll('.xterm-rows span')].filter((span) => span.textContent.trim() && !span.classList.contains('xterm-cursor'))
    const palette = [...new Set(glyphs.map((span) => {
      const glyph = getComputedStyle(span)
      return JSON.stringify({ color: glyph.color, fill: glyph.webkitTextFillColor, decoration: glyph.textDecorationColor })
    }))].sort()
    const ancestors = []
    let current = element.querySelector('.xterm-rows')
    while (current) {
      ancestors.push(getComputedStyle(current).opacity)
      current = current.parentElement
    }
    return {
      background: style.backgroundImage, size: style.backgroundSize, color: style.backgroundColor,
      state: element.getAttribute('data-background-state'), textAlpha: style.getPropertyValue('--terminal-text-alpha').trim(),
      opacity: style.opacity, ancestors, palette,
      inputFocused: element.querySelector('textarea') === document.activeElement,
      selection: [...new Set([...element.querySelectorAll('.xterm-selection div')].map((selected) => getComputedStyle(selected).backgroundColor))],
      resize: window.personalAppearanceResizes.at(-1), resizeCount: window.personalAppearanceResizes.length,
    }
  })
  return { ...state, cursorColor }
}
async function waitTerminalAppearance(page, text, mask) {
  await page.waitForFunction(({ text, mask }) => [...document.querySelectorAll('[data-testid="session-terminal"]')].some((element) => {
    if (element.getBoundingClientRect().width === 0) return false
    const style = getComputedStyle(element)
    return element.getAttribute('data-background-state') === 'ready'
      && style.getPropertyValue('--terminal-text-alpha').trim() === `${text}%`
      && style.backgroundImage.includes(mask === 100 ? 'rgb(24, 24, 24)' : `rgba(24, 24, 24, ${mask / 100})`)
  }), { text, mask })
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
}
async function selectTerminalText(page) {
  const line = page.locator('.xterm-rows:visible > div').filter({ hasText: 'MEDIA_ANSI16 MEDIA_ANSI256' }).last()
  const box = await line.boundingBox()
  assert.ok(box, 'fixture output is visible for genuine mouse selection')
  await page.mouse.move(box.x + 2, box.y + box.height / 2)
  await page.mouse.down()
  await page.mouse.move(box.x + Math.min(140, box.width / 2), box.y + box.height / 2, { steps: 6 })
  await page.mouse.up()
  await page.waitForFunction(() => document.querySelectorAll('.xterm-selection div').length > 0)
}
async function paintedGlyphs(page, label) {
  const line = page.locator('.xterm-rows:visible > div').filter({ hasText: 'MEDIA_ANSI16 MEDIA_ANSI256' }).last()
  const buffer = await line.screenshot({ animations: 'disabled' })
  const file = `${label}-glyph-row.png`
  await writeFile(join(evidence, file), buffer, { mode: 0o600 })
  screenshots.push(file)
  return page.evaluate(async (base64) => {
    const bytes = Uint8Array.from(atob(base64), (character) => character.charCodeAt(0))
    const image = await createImageBitmap(new Blob([bytes], { type: 'image/png' }))
    const canvas = document.createElement('canvas')
    canvas.width = image.width
    canvas.height = image.height
    const context = canvas.getContext('2d')
    context.drawImage(image, 0, 0)
    const data = context.getImageData(0, 0, canvas.width, canvas.height).data
    const colors = { normal: [215, 220, 228], indexed: [255, 95, 0], rgb: [10, 200, 90] }
    const counts = Object.fromEntries(Object.keys(colors).map((key) => [key, 0]))
    for (let index = 0; index < data.length; index += 4) for (const [key, color] of Object.entries(colors)) {
      if (color.every((value, channel) => Math.abs(data[index + channel] - value) <= 3)) counts[key]++
    }
    image.close()
    return counts
  }, buffer.toString('base64'))
}
async function assertRecoveryText(dialog) {
  const visible = await dialog.getByRole('heading', { name: '头像', exact: true }).evaluate((element) => {
    const style = getComputedStyle(element)
    const canvas = document.createElement('canvas')
    canvas.width = canvas.height = 1
    const context = canvas.getContext('2d')
    context.fillStyle = style.webkitTextFillColor
    context.fillRect(0, 0, 1, 1)
    return { alpha: context.getImageData(0, 0, 1, 1).data[3], opacity: style.opacity }
  })
  assert.equal(visible.alpha, 255, 'appearance recovery dialog stays fully readable at zero page text opacity')
  assert.equal(visible.opacity, '1')
}
async function shellCommand(terminal, command, marker) {
  terminal.output = ''
  await terminal.page.locator('.xterm:visible textarea').focus()
  await terminal.page.keyboard.type(`${command} && printf '\\n${marker}\\n'`)
  await terminal.page.keyboard.press('Enter')
  const pattern = new RegExp(`\\r?\\n${marker}\\r?\\n`)
  const deadline = Date.now() + 10000
  while (!pattern.test(terminal.output) && Date.now() < deadline) await new Promise((resolve) => setTimeout(resolve, 50))
  assert.match(terminal.output, pattern, 'exact fixture Shell command completed')
}
async function monacoState(dialog) {
  await dialog.locator('.monaco-editor textarea').focus()
  await dialog.locator('.monaco-editor textarea').press('ControlOrMeta+A')
  return dialog.locator('.monaco-editor').evaluate((element) => ({
    background: getComputedStyle(element.querySelector('.monaco-editor-background')).backgroundColor,
    tokens: [...new Set([...element.querySelectorAll('.view-line span')].map((span) => {
      const style = getComputedStyle(span)
      return JSON.stringify({ color: style.color, fill: style.webkitTextFillColor })
    }))].sort(),
    selection: [...new Set([...element.querySelectorAll('.selected-text')].map((selected) => getComputedStyle(selected).backgroundColor))].sort(),
  }))
}

if (runtime.legacyAppearance) {
  try {
    await deviceWallpapers()
    assert.deepEqual(errors, [], 'browser page errors occurred')
  } finally {
    await Promise.all(contexts.map(context => context.close()))
    await browser.close()
  }
  console.log(`PASS ${results.length} device wallpaper acceptance groups`)
  process.exit(0)
}

try {
  administrator = await authenticated(runtime.admin)
  ordinary = await authenticated(runtime.user)
  originalUser = await readAppearance(ordinary.page)
  originalAdmin = await readAppearance(administrator.page)
  assert.ok(slots.every((slot) => originalUser.media[slot] === null && originalAdmin.media[slot] === null), 'new disposable users with no pre-existing private images are required')
  fixtureVerified = true
  const fontsBefore = await (await ordinary.page.request.get(origin + '/api/account/preferences')).json()
  originalFontPreferences = fontsBefore
  let expectedFonts = fontsBefore
  const png = await canvasFixture(ordinary.page)
  const jpeg = await canvasFixture(ordinary.page, { type: 'image/jpeg', width: 320, height: 180 })
  const webp = await canvasFixture(ordinary.page, { type: 'image/webp', width: 96, height: 160 })
  const transparent = await canvasFixture(ordinary.page, { width: 320, height: 180, transparent: true })
  for (const fixture of [png, jpeg, webp]) assertQuadrants(await decodedPixels(ordinary.page, fixture.buffer, fixture.mimeType))
  let saved = await saveAppearance(ordinary.page, {}, { avatar: png, page: jpeg, workspace: webp, terminal: transparent })
  assert.equal(saved.media.avatar.media_type, 'image/png')
  assert.equal(saved.media.page.media_type, 'image/jpeg')
  assert.equal(saved.media.workspace.media_type, 'image/jpeg')
  assert.equal(saved.media.terminal.media_type, 'image/png')
  const etags = {}
  for (const slot of slots) etags[slot] = await assertMedia(ordinary.page, saved.media[slot], { transparent: slot === 'terminal' })
  checked('real PNG JPEG and WebP pixels normalize to safe owner-only media with transparent PNG support')

  const orientations = [[0, 1, 2, 3], [1, 0, 3, 2], [3, 2, 1, 0], [2, 3, 0, 1], [0, 2, 1, 3], [2, 0, 3, 1], [3, 1, 2, 0], [1, 3, 0, 2]]
  for (let orientation = 1; orientation <= 8; orientation++) {
    const old = saved.media.page
    saved = await saveAppearance(ordinary.page, {}, { page: withOrientation(jpeg, orientation) })
    etags.page = await assertMedia(ordinary.page, saved.media.page, {
      order: orientations[orientation - 1], width: orientation >= 5 ? 180 : 320, height: orientation >= 5 ? 320 : 180,
    })
    assert.equal((await mediaResponse(ordinary.page, old)).status(), 404)
  }
  checked('all eight EXIF orientations preserve real corner pixels and replaced UUIDs stop resolving')

  const largeAvatar = await canvasFixture(ordinary.page, { width: 1024, height: 640 })
  const largeBackground = await canvasFixture(ordinary.page, { width: 3000, height: 2000 })
  saved = await saveAppearance(ordinary.page, {}, { avatar: largeAvatar, page: largeBackground })
  assert.equal(Math.max(saved.media.avatar.width, saved.media.avatar.height), 512)
  assert.ok(saved.media.avatar.size_bytes <= 1024 * 1024)
  assert.ok(Math.max(saved.media.page.width, saved.media.page.height) <= 2560)
  assert.ok(saved.media.page.width * saved.media.page.height <= 4_000_000)
  assert.ok(saved.media.page.size_bytes <= 3 * 1024 * 1024)
  assert.ok(Math.abs(saved.media.page.width / saved.media.page.height - 1.5) < 0.01)
  etags.avatar = await assertMedia(ordinary.page, saved.media.avatar)
  etags.page = await assertMedia(ordinary.page, saved.media.page)
  checked('valid larger images are actually resized within avatar and background output dimension and byte limits')

  const anonymous = await browser.newContext()
  contexts.push(anonymous)
  for (const slot of slots) {
    const media = saved.media[slot]
    assert.equal((await mediaResponse(administrator.page, media)).status(), 404)
    assert.equal((await mediaResponse(administrator.page, media, { Range: 'bytes=0-10', 'If-None-Match': etags[slot] })).status(), 404)
    assert.equal((await anonymous.request.get(origin + media.url, { headers: { 'If-None-Match': etags[slot] } })).status(), 401)
  }
  checked('admin and anonymous requests cannot reuse another user media ID ETag or Range to bypass ownership')

  const invalidFiles = rejectedFixtures(png)
  invalidFiles.push(await canvasFixture(ordinary.page, { width: 4000, height: 3001 }))
  invalidFiles.push(await canvasFixture(ordinary.page, { width: 8193, height: 1 }))
  for (let index = 0; index < invalidFiles.length; index++) {
    const response = await putAppearance(ordinary.page, settings(saved, {}, { avatar: 'replace' }), { avatar: invalidFiles[index] })
    assert.equal(response.status(), index < 4 ? 400 : 413)
    assert.deepEqual(await readAppearance(ordinary.page), saved, 'rejected media does not change saved references or version')
  }
  assert.equal(await ordinary.page.evaluate(() => globalThis.appearanceMediaExecuted), undefined)
  checked('disguised SVG HTML GIF truncated bytes and real byte pixel and dimension excess are rejected atomically')

  for (const invalid of [
    { ...settings(saved), terminal_mask_opacity: -1 },
    { ...settings(saved), page_text_opacity: 101 },
    { ...settings(saved), workspace_text_opacity: 70.5 },
    { ...settings(saved), user_id: 'another-user' },
    { ...settings(saved), media: { ...settings(saved).media, unknown: 'keep' } },
    { ...settings(saved), primary_color: '#123' },
    { ...settings(saved), primary_color: '#12345678' },
    { ...settings(saved), primary_color: 'red;opacity:0' },
  ]) assert.equal((await putAppearance(ordinary.page, invalid)).status(), 400)
  assert.equal((await putAppearance(ordinary.page, settings(saved, {}, { avatar: 'replace' }))).status(), 400)
  assert.equal((await putAppearance(ordinary.page, settings(saved), { avatar: png })).status(), 400)
  const duplicate = await ordinary.page.evaluate(async ({ endpoint, configuration }) => {
    const body = new FormData()
    body.append('settings', configuration)
    body.append('settings', configuration)
    return (await fetch(endpoint, { method: 'PUT', body })).status
  }, { endpoint, configuration: JSON.stringify(settings(saved)) })
  assert.equal(duplicate, 400)
  const staleVersion = saved.version
  saved = await saveAppearance(ordinary.page, { page_mask_opacity: 65 })
  assert.equal((await putAppearance(ordinary.page, settings(saved, { version: staleVersion }))).status(), 409)
  checked('strict multipart opacity validation and optimistic conflicts preserve the current complete appearance')

  await ordinary.page.reload()
  const secondTab = await ordinary.context.newPage()
  await secondTab.goto(origin + '/assets')
  let puts = 0
  ordinary.page.on('request', (request) => { if (request.method() === 'PUT' && new URL(request.url()).pathname === endpoint) puts++ })
  let dialog = await appearanceDialog(ordinary.page)
  const beforePreview = await readAppearance(ordinary.page)
  const broadcastsBefore = await ordinary.page.evaluate(() => window.personalAppearanceBroadcasts.length)
  const primaryBefore = await primaryState(ordinary.page)
  await selectImage(dialog, 'avatar', jpeg)
  await selectImage(dialog, 'page', png)
  await fillOpacities(dialog, { page_mask_opacity: 20, page_text_opacity: 75, workspace_text_opacity: 60, terminal_text_opacity: 55 })
  await choosePrimary(ordinary.page, dialog, '#6d28d9')
  await dialog.getByRole('button', { name: '预览', exact: true }).click()
  assert.equal((await primaryState(ordinary.page))['--personal-primary-fill'], '#6d28d9')
  assert.equal((await primaryState(ordinary.page))['--oc-success'], primaryBefore['--oc-success'])
  assert.equal((await primaryState(ordinary.page))['--oc-danger'], primaryBefore['--oc-danger'])
  await capture(ordinary.page, 'local-preview', dialog)
  assert.equal(puts, 0, 'preview does not upload image bytes or configuration')
  assert.equal(await ordinary.page.evaluate(() => window.personalAppearanceBroadcasts.length), broadcastsBefore, 'local preview does not broadcast the draft')
  assert.deepEqual(await readAppearance(ordinary.page), beforePreview)
  assert.deepEqual(await readAppearance(secondTab), beforePreview)
  await cancelDialog(ordinary.page, dialog)
  await ordinary.page.reload()
  assert.deepEqual(await readAppearance(ordinary.page), beforePreview)
  assert.deepEqual(await primaryState(ordinary.page), primaryBefore)
  checked('local Blob preview and cancellation leave server version media and other tabs unchanged')

  dialog = await appearanceDialog(ordinary.page)
  await dialog.getByRole('button', { name: '恢复默认', exact: true }).click()
  assert.equal(await dialog.getByRole('button', { name: /^移除/ }).count(), 0, 'empty image slots have no remove action')
  await dialog.getByRole('button', { name: '预览', exact: true }).click()
  assert.deepEqual(await readAppearance(ordinary.page), beforePreview)
  for (const slot of slots) assert.equal((await mediaResponse(ordinary.page, beforePreview.media[slot])).status(), 200)
  await cancelDialog(ordinary.page, dialog)
  assert.deepEqual(await readAppearance(ordinary.page), beforePreview)
  checked('restoring defaults remains a cancellable local draft and does not delete saved media early')

  dialog = await appearanceDialog(ordinary.page)
  await selectImage(dialog, 'avatar', webp)
  await selectImage(dialog, 'page', png)
  await fillOpacities(dialog, { page_mask_opacity: 45, workspace_mask_opacity: 55, terminal_mask_opacity: 65, page_text_opacity: 90, workspace_text_opacity: 85, terminal_text_opacity: 80 })
  await choosePrimary(ordinary.page, dialog, '#6d28d9')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(dialog)
  saved = await readAppearance(ordinary.page)
  assert.notEqual(saved.media.avatar.id, beforePreview.media.avatar.id)
  assert.equal((await mediaResponse(ordinary.page, beforePreview.media.avatar, { 'If-None-Match': etags.avatar })).status(), 404)
  assert.equal(saved.page_mask_opacity, 45)
  assert.equal(saved.terminal_text_opacity, 80)
  assert.equal(saved.primary_color, '#6d28d9')
  const freshDevice = await authenticated(runtime.user)
  assert.deepEqual(await readAppearance(freshDevice.page), saved)
  const sameFont = await (await ordinary.page.request.get(origin + '/api/account/preferences')).json()
  assert.deepEqual(sameFont, fontsBefore, 'personal media and opacity saves do not modify terminal font preferences')
  checked('saving replaces media atomically removes old cached UUIDs and persists all six opacity controls across login')

  await secondTab.bringToFront()
  await waitRegionImage(secondTab, 'page')
  assert.equal((await regionStyle(secondTab, 'page')).textAlpha, '90%')
  await ordinary.page.bringToFront()
  await ordinary.page.reload()
  await waitRegionImage(ordinary.page, 'page')
  assert.match((await regionStyle(ordinary.page, 'page')).backgroundSize, /cover/)
  const avatar = ordinary.page.locator('.user-menu-trigger .user-avatar img')
  await avatar.waitFor()
  await avatar.evaluate((image) => image.decode())
  assert.equal(await avatar.evaluate((image) => getComputedStyle(image).objectFit), 'cover')
  checked('saved avatar and page background decode in a second tab with cover sizing and independent text opacity')

  const terminals = []
  saved = await saveInDialog(ordinary.page, { terminal_text_opacity: 100 })
  for (const [index, path] of [runtime.agentWorkspacePath, runtime.sshWorkspacePath].entries()) {
    assert.ok(path?.startsWith('/workspace/'), 'new fixture must provide actual Agent and SSH workspace paths')
    const page = await ordinary.context.newPage()
    const terminal = wireTerminal(page, index === 0 ? 'agent' : 'ssh')
    await page.goto(origin + path)
    await page.waitForFunction(() => !document.querySelector('button[aria-label="文件"]')?.disabled)
    await waitRegionImage(page, 'workspace')
    await waitTerminalAppearance(page, 100, 65)
    terminal.initial = await remoteState(terminal, true)
    terminal.socketCount = terminal.sockets
    await selectTerminalText(page)
    terminal.before = await terminalStyle(page)
    assert.ok(terminal.before.ancestors.every((opacity) => opacity === '1'))
    assert.ok(terminal.before.selection.length > 0)
    terminals.push(terminal)
  }
  for (const family of ['hack', 'fira-code', 'jetbrains-mono']) {
    await ordinary.page.bringToFront()
    await setTerminalFont(ordinary.page, family)
    for (const terminal of terminals) {
      await terminal.page.bringToFront()
      await terminal.page.waitForFunction((name) => getComputedStyle(document.querySelector('.xterm-rows')).fontFamily.includes(name),
        { hack: 'Hack Nerd Font Mono', 'fira-code': 'Fira Code', 'jetbrains-mono': 'JetBrains Mono' }[family])
      await terminal.page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      terminal.fontState = await remoteState(terminal)
      assert.equal(terminal.fontState.pid, terminal.initial.pid)
      await selectTerminalText(terminal.page)
      await terminal.page.locator('.xterm:visible textarea').focus()
      terminal.before = await terminalStyle(terminal.page)
      assert.equal(terminal.before.inputFocused, true)
    }
    for (const mask of [0, 100]) {
      await ordinary.page.bringToFront()
      saved = await saveInDialog(ordinary.page, { terminal_mask_opacity: mask })
      for (const terminal of terminals) {
        assert.equal(await terminal.page.locator('.xterm:visible textarea').evaluate((element) => document.activeElement === element), true, 'background update preserves the original terminal focus while its browser page is hidden')
        await terminal.page.bringToFront()
        await waitTerminalAppearance(terminal.page, 100, mask)
        const after = await terminalStyle(terminal.page)
        assert.equal(after.inputFocused, true, 'background update preserves focus before the subsequent Shell probe calls focus')
        assert.deepEqual(after.palette, terminal.before.palette, 'mask-only changes preserve normal and ANSI text colors and fill')
        assert.deepEqual(after.selection, terminal.before.selection, 'mask-only changes preserve actual selection backgrounds')
        assert.equal(after.cursorColor, terminal.before.cursorColor, 'mask-only changes preserve the cursor background')
        assert.ok(after.ancestors.every((opacity) => opacity === '1'))
        const remote = await remoteState(terminal)
        assert.deepEqual(remote, terminal.fontState, 'background-only changes preserve Shell PID variable and real PTY dimensions')
        assert.equal(terminal.sockets, terminal.socketCount)
        const painted = await paintedGlyphs(terminal.page, `${terminal.name}-${family}-mask-${mask}`)
        assert.ok(painted.normal > 10 && painted.indexed > 10 && painted.rgb > 10, 'actual opaque glyph core pixels survive the changed background mask')
        terminalFacts.push({ transport: terminal.name, family, mask, ...remote, webSockets: terminal.sockets, painted })
        await selectTerminalText(terminal.page)
        await capture(terminal.page, `${terminal.name}-${family}-mask-${mask}`, terminal.page.locator('[data-testid="session-terminal"]:visible'))
      }
    }
  }
  await ordinary.page.bringToFront()
  await setTerminalFont(ordinary.page, fontsBefore.terminal_font_family, fontsBefore.terminal_font_size)
  expectedFonts = await (await ordinary.page.request.get(origin + '/api/account/preferences')).json()
  checked('all three built-in fonts preserve painted normal indexed RGB and dim text cursor selection and real sessions at both mask endpoints')

  for (const terminal of terminals) {
    await terminal.page.bringToFront()
    await terminal.page.waitForFunction((family) => getComputedStyle(document.querySelector('.xterm-rows')).fontFamily.includes(family),
      { hack: 'Hack Nerd Font Mono', 'fira-code': 'Fira Code', 'jetbrains-mono': 'JetBrains Mono' }[fontsBefore.terminal_font_family])
    await terminal.page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
    await selectTerminalText(terminal.page)
    await terminal.page.locator('.xterm:visible textarea').focus()
    terminal.before = await terminalStyle(terminal.page)
    assert.ok(terminal.before.selection.length > 0, 'text-only alpha case starts with a real selection after the independent font case')
  }

  await ordinary.page.bringToFront()
  saved = await saveInDialog(ordinary.page, { terminal_text_opacity: 35 })
  for (const terminal of terminals) {
    await terminal.page.bringToFront()
    await waitTerminalAppearance(terminal.page, 35, 100)
    const style = await terminalStyle(terminal.page)
    assert.equal(style.textAlpha, '35%')
    assert.notDeepEqual(style.palette, terminal.before.palette, 'text opacity changes glyph fill independently of the background mask')
    assert.deepEqual(style.selection, terminal.before.selection)
    assert.equal(style.cursorColor, terminal.before.cursorColor)
    assert.ok(style.ancestors.every((opacity) => opacity === '1'))
    await capture(terminal.page, `${terminal.name}-text-35`, terminal.page.locator('[data-testid="session-terminal"]:visible'))
  }
  const hidden = terminals[0]
  await hidden.page.bringToFront()
  await hidden.page.locator('.connection-row').filter({ has: hidden.page.locator('.connection-name') }).filter({ hasText: runtime.sshConnectionName ?? 'Appearance SSH' }).click()
  await hidden.page.locator('.session-tab.active .tab-protocol[aria-label="SSH"]').waitFor()
  const expectedSockets = hidden.socketCount + 1
  assert.equal(hidden.sockets, expectedSockets)
  await ordinary.page.bringToFront()
  saved = await saveInDialog(ordinary.page, { terminal_mask_opacity: 40, terminal_text_opacity: 100, workspace_mask_opacity: 30, workspace_text_opacity: 45 })
  await hidden.page.bringToFront()
  await hidden.page.locator('.session-tab').filter({ has: hidden.page.locator('.tab-protocol[aria-label="Agent"]') }).getByRole('tab').click()
  await waitTerminalAppearance(hidden.page, 100, 40)
  await hidden.page.getByRole('button', { name: '收起资产栏', exact: true }).click()
  await hidden.page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  const refit = await terminalStyle(hidden.page)
  const remoteRefit = await remoteState(hidden)
  assert.equal(remoteRefit.pid, hidden.initial.pid)
  assert.equal(remoteRefit.marker, hidden.initial.marker)
  assert.equal(hidden.sockets, expectedSockets)
  assert.ok(remoteRefit.cols > hidden.initial.cols, 'actual layout change refits the visible terminal with an image present')
  assert.deepEqual([remoteRefit.cols, remoteRefit.rows], [refit.resize.cols, refit.resize.rows])
  terminalFacts.push({ transport: 'agent-hidden-then-refit', ...remoteRefit, webSockets: hidden.sockets })
  await capture(hidden.page, 'hidden-terminal-image-refit', hidden.page.locator('.workspace-main'))
  checked('independent terminal text opacity and internally hidden image-backed sessions preserve their Shell and resize correctly on layout changes')

  const temporaryPath = `/tmp/opscairn-profile-${randomBytes(6).toString('hex')}.js`
  assert.match(temporaryPath, /^\/tmp\/opscairn-profile-[0-9a-f]{12}\.js$/)
  temporaryFiles.push({ terminal: hidden, path: temporaryPath })
  await shellCommand(hidden, `printf '%s\\n' 'const marker = "profile";' 'function value() { return 42; }' > '${temporaryPath}'`, 'PROFILE_FILE_READY')
  await hidden.page.getByRole('button', { name: '文件', exact: true }).click()
  const editorDrawer = hidden.page.getByRole('complementary', { name: '文件管理', exact: true })
  await editorDrawer.getByRole('textbox', { name: '目录路径', exact: true }).fill('/tmp')
  await editorDrawer.getByRole('textbox', { name: '目录路径', exact: true }).press('Enter')
  await editorDrawer.getByRole('button', { name: `操作 ${temporaryPath.split('/').at(-1)}`, exact: true }).click()
  await hidden.page.getByRole('menuitem', { name: '编辑文本', exact: true }).click()
  const fileDialog = hidden.page.getByRole('dialog', { name: temporaryPath, exact: true })
  await fileDialog.locator('.monaco-editor').waitFor()
  const monacoBefore = await monacoState(fileDialog)
  assert.ok(monacoBefore.tokens.length > 0 && monacoBefore.selection.length > 0)
  const ansiBeforeTheme = (await terminalStyle(hidden.page)).palette
  const darkBeforeTheme = await primaryState(hidden.page)
  await ordinary.page.bringToFront()
  const lightBeforeTheme = await primaryState(ordinary.page)
  for (const [color, fill, foreground] of [
    ['#ed8b23', 'rgb(237, 139, 35)', 'rgb(17, 17, 17)'],
    ['#6d28d9', 'rgb(109, 40, 217)', 'rgb(255, 255, 255)'],
  ]) {
    await ordinary.page.bringToFront()
    dialog = await appearanceDialog(ordinary.page)
    await choosePrimary(ordinary.page, dialog, color)
    await dialog.getByRole('button', { name: '预览', exact: true }).click()
    await dialog.getByRole('button', { name: '保存', exact: true }).evaluate(async (element) => {
      await Promise.all(element.getAnimations().filter((animation) => animation.effect.getComputedTiming().iterations !== Infinity).map((animation) => animation.finished.catch(() => {})))
    })
    const button = await dialog.getByRole('button', { name: '保存', exact: true }).evaluate((element) => {
      const style = getComputedStyle(element)
      return { fill: style.backgroundColor, foreground: style.color, border: style.borderTopColor }
    })
    assert.equal(button.fill, fill)
    assert.equal(button.foreground, foreground)
    assert.notEqual(button.border, 'rgba(0, 0, 0, 0)')
    await capture(ordinary.page, color === '#ed8b23' ? 'primary-orange-light' : 'primary-purple-light', dialog)
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await waitForCleanSettings(dialog)
    saved = await readAppearance(ordinary.page)
    assert.equal(saved.primary_color, color)
    const light = await primaryState(ordinary.page)
    assert.equal(light['--oc-success'], lightBeforeTheme['--oc-success'])
    assert.equal(light['--oc-danger'], lightBeforeTheme['--oc-danger'])
    assert.equal(light['--el-color-primary'], light['--oc-primary'])
    assert.notEqual(light['--el-color-primary-light-3'], light['--el-color-primary'])
    await ordinary.page.goto(origin + '/assets')
    await ordinary.page.locator('.oc-search input').focus()
    const focusShadow = await ordinary.page.locator('.oc-search input').evaluate((element) => getComputedStyle(element.closest('.el-input__wrapper')).boxShadow)
    assert.notEqual(focusShadow, 'none')
    await hidden.page.bringToFront()
    await hidden.page.waitForFunction((value) => getComputedStyle(document.documentElement).getPropertyValue('--personal-primary-fill').trim() === value, color)
    const dark = await primaryState(hidden.page)
    assert.equal(dark['--oc-success'], darkBeforeTheme['--oc-success'])
    assert.equal(dark['--oc-danger'], darkBeforeTheme['--oc-danger'])
    assert.notEqual(dark['--el-color-primary-light-3'], light['--el-color-primary-light-3'])
    assert.deepEqual((await terminalStyle(hidden.page)).palette, ansiBeforeTheme, 'accent changes preserve actual normal ANSI16 indexed RGB dim and explicit-background glyph colors')
    assert.deepEqual(await monacoState(fileDialog), monacoBefore, 'accent changes preserve the actual plaintext Monaco foreground selection and background')
    await capture(hidden.page, color === '#ed8b23' ? 'primary-orange-dark-monaco' : 'primary-purple-dark-monaco', fileDialog)
  }
  await fileDialog.getByRole('button', { name: '关闭', exact: true }).click()
  await fileDialog.waitFor({ state: 'hidden' })
  await hidden.page.getByRole('button', { name: '关闭文件管理', exact: true }).click()
  await shellCommand(hidden, `rm -- '${temporaryPath}' && test ! -e '${temporaryPath}'`, 'PROFILE_FILE_REMOVED')
  temporaryFiles.pop()
  checked('orange and purple accents update actual light dark ElementPlus controls while semantic colors terminal ANSI and plaintext Monaco remain unchanged')

  originalWatermark = await (await administrator.page.request.get(origin + '/api/settings/watermark')).json()
  assert.equal((await administrator.page.request.put(origin + '/api/settings/ui.watermark', {
    data: { value: { ...originalWatermark.value, enabled: true, text: 'Personal media acceptance' }, version: originalWatermark.version }, headers: { Origin: origin },
  })).status(), 200)
  await ordinary.page.bringToFront()
  await ordinary.page.goto(origin + '/dashboard')
  await waitRegionImage(ordinary.page, 'page')
  await ordinary.page.getByTestId('global-watermark').waitFor()
  await capture(ordinary.page, 'background-dashboard', ordinary.page.locator('.app-main'))
  await ordinary.page.goto(origin + '/assets')
  await waitRegionImage(ordinary.page, 'page')
  await capture(ordinary.page, 'background-assets-table', ordinary.page.locator('.asset-content'))
  dialog = await appearanceDialog(ordinary.page)
  await assertRecoveryText(dialog)
  await capture(ordinary.page, 'background-dialog-watermark', dialog)
  await cancelDialog(ordinary.page, dialog, false)
  await hidden.page.bringToFront()
  await hidden.page.reload()
  await hidden.page.getByRole('button', { name: '文件', exact: true }).waitFor()
  await hidden.page.waitForFunction(() => !document.querySelector('button[aria-label="文件"]').disabled)
  await hidden.page.getByRole('button', { name: '文件', exact: true }).click()
  const drawer = hidden.page.getByRole('complementary', { name: '文件管理', exact: true })
  await drawer.waitFor()
  await hidden.page.getByTestId('global-watermark').waitFor()
  await capture(hidden.page, 'background-drawer-watermark', drawer)
  await hidden.page.getByRole('button', { name: '关闭文件管理', exact: true }).click()
  checked('actual page cards tables dialogs and the workspace drawer remain usable under personal backgrounds and the independent watermark')

  const switched = await nativeIdentitySession(runtime.user)
  const oldSession = (await switched.context.cookies(origin)).find((cookie) => cookie.name === 'opscairn_session')
  assert.ok(oldSession)
  const oldCookie = `${oldSession.name}=${oldSession.value}`
  transientSecrets.push(oldSession.value, oldCookie)
  const oldSessionStatuses = {}
  const lifecycle = []
  async function actualTabLifecycle(page, tab) {
    const session = await switched.context.newCDPSession(page)
    // Playwright 1.62 defaults every target to focused/visible. Disable that
    // test-only emulation here so real tab activation can reach App listeners.
    await session.send('Emulation.setFocusEmulationEnabled', { enabled: false })
    await page.exposeFunction('recordProfileLifecycle', (state) => lifecycle.push({ tab, ...state }))
    await page.addInitScript(() => {
      const record = (event, trusted = null) => window.recordProfileLifecycle({ event, trusted, path: location.pathname, visibility: document.visibilityState, hasFocus: document.hasFocus(), at: Date.now() }).catch(() => {})
      window.addEventListener('focus', (event) => record('focus', event.isTrusted))
      window.addEventListener('blur', (event) => record('blur', event.isTrusted))
      document.addEventListener('visibilitychange', (event) => record('visibilitychange', event.isTrusted))
      record('init')
    })
  }
  await actualTabLifecycle(switched.page, 'old-user-tab')
  let releaseImage
  let sawImage
  const paused = new Promise((resolve) => { sawImage = resolve })
  const release = new Promise((resolve) => { releaseImage = resolve })
  let held = false
  const mediaStatuses = []
  switched.page.on('response', (response) => {
    if (new URL(response.url()).pathname.startsWith(endpoint + '/media/')) mediaStatuses.push(response.status())
  })
  // Delay one real outgoing request, then continue it unchanged after the real
  // login changes. No image or API response is substituted by the harness.
  await switched.page.route('**/api/account/appearance/media/*', async (route) => {
    if (!held) {
      held = true
      sawImage()
      await release
    }
    await route.continue()
  })
  try {
    await switched.page.reload({ waitUntil: 'domcontentloaded' })
    await Promise.race([paused, new Promise((_, reject) => setTimeout(() => reject(new Error('expected real media request was not observed')), 10000))])
    const loginTab = await switched.context.newPage()
    await actualTabLifecycle(loginTab, 'login-tab')
    await loginTab.goto(origin + '/assets')
    await loginTab.bringToFront()
    await switched.page.waitForFunction(() => document.visibilityState === 'hidden' && !document.hasFocus())
    await loginTab.getByRole('button', { name: '个人菜单', exact: true }).click()
    await loginTab.getByRole('menuitem', { name: '退出登录', exact: true }).click()
    await loginTab.waitForURL((url) => url.pathname === '/login')
    const revokedClient = await requestFactory.newContext()
    try {
      oldSessionStatuses.appearance = (await revokedClient.get(origin + endpoint, { headers: { Cookie: oldCookie } })).status()
      oldSessionStatuses.media = (await revokedClient.get(origin + saved.media.avatar.url, { headers: { Cookie: oldCookie } })).status()
      assert.deepEqual(oldSessionStatuses, { appearance: 401, media: 401 }, 'the genuinely logged-out session cannot continue reading either preferences or private media')
    } finally {
      await revokedClient.dispose()
    }
    await login(loginTab, runtime.admin)
    releaseImage()
    await switched.page.bringToFront()
    await switched.page.waitForFunction((name) => location.pathname === '/login' || document.querySelector('.user-menu-trigger')?.textContent.includes(name), runtime.admin.username)
    const observed = await switched.page.evaluate(() => ({
      path: location.pathname, username: document.querySelector('.user-menu-trigger')?.textContent.trim() ?? null,
      visibility: document.visibilityState, hasFocus: document.hasFocus(),
      avatars: document.querySelectorAll('.user-menu-trigger .user-avatar img').length,
      pageBackground: document.querySelector('[data-appearance-region="page"]') ? getComputedStyle(document.querySelector('[data-appearance-region="page"]')).backgroundImage : null,
      terminalPanels: document.querySelectorAll('.session-terminal').length,
    }))
    await writeFile(join(evidence, 'cross-account-observed.json'), JSON.stringify({ ...observed, mediaStatuses, oldSessionStatuses }, null, 2) + '\n', { mode: 0o600 })
    await capture(switched.page, 'delayed-media-account-boundary')
    if (observed.path === '/login') {
      assert.equal(observed.username, null)
      assert.equal(observed.avatars, 0)
      assert.equal(observed.pageBackground, null)
      assert.equal(observed.terminalPanels, 0)
      await login(switched.page, runtime.admin)
    }
    await waitRegionImage(switched.page, 'page', false)
    assert.equal(await switched.page.locator('.user-menu-trigger .user-avatar img').count(), 0)
    assert.deepEqual(await readAppearance(switched.page), originalAdmin, 'the new account reads its own complete settings rather than old user preferences')
    assert.equal((await mediaResponse(switched.page, saved.media.avatar, { 'If-None-Match': etags.avatar })).status(), 404)
    assert.ok(lifecycle.some((state) => state.tab === 'old-user-tab' && state.visibility === 'hidden'))
    assert.ok(lifecycle.some((state) => state.tab === 'old-user-tab' && state.event === 'visibilitychange' && state.visibility === 'visible'))
    await writeFile(join(evidence, 'cross-account-verified.json'), JSON.stringify({ path: new URL(switched.page.url()).pathname, oldSessionStatuses, noOldImages: true, noOldPreferences: true, oldMediaAsAdminStatus: 404 }, null, 2) + '\n', { mode: 0o600 })
  } finally {
    releaseImage()
    await writeFile(join(evidence, 'cross-account-lifecycle.json'), JSON.stringify({ lifecycle, mediaStatuses, oldSessionStatuses }, null, 2) + '\n', { mode: 0o600 })
    if (!switched.page.isClosed()) {
      await writeFile(join(evidence, 'cross-account-final-state.json'), JSON.stringify(await switched.page.evaluate(() => ({ path: location.pathname, username: document.querySelector('.user-menu-trigger')?.textContent.trim() ?? null, oldImageElements: document.querySelectorAll('.user-menu-trigger .user-avatar img').length, visibility: document.visibilityState, hasFocus: document.hasFocus() })), null, 2) + '\n', { mode: 0o600 })
      await switched.page.screenshot({ path: join(evidence, 'cross-account-final-state.png'), fullPage: true, animations: 'disabled' })
    }
    await switched.close()
  }
  checked('a real delayed media request leaves no old user images after account replacement or safe return to login')

  await ordinary.page.bringToFront()
  await saveAppearance(ordinary.page, {}, { mobile_page: png })
  await ordinary.page.setViewportSize({ width: 390, height: 844 })
  await ordinary.page.reload()
  await waitRegionImage(ordinary.page, 'page')
  dialog = await appearanceDialog(ordinary.page)
  const bounds = await dialog.boundingBox()
  assert.ok(bounds.x >= 0 && bounds.x + bounds.width <= 390)
  const dialogBody = ordinary.page.getByRole('region', { name: '设置内容' })
  await dialog.locator('.appearance-avatar-section').scrollIntoViewIfNeeded()
  assert.equal(await dialogBody.evaluate((element) => element.scrollWidth <= element.clientWidth + 1), true)
  assert.equal(await dialog.locator('.el-input-number__increase,.el-input-number__decrease').count(), 0)
  await capture(ordinary.page, 'appearance-mobile-cover-top', dialog)
  await dialog.locator('footer').scrollIntoViewIfNeeded()
  assert.equal(await dialogBody.evaluate((element) => element.scrollWidth <= element.clientWidth + 1), true)
  const footer = await dialog.locator('footer').boundingBox()
  assert.ok(footer.y >= 0 && footer.y + footer.height <= 844, 'actions reachable at the end of the form')
  await capture(ordinary.page, 'appearance-mobile-cover-bottom', dialog)
  await cancelDialog(ordinary.page, dialog, false)
  const avatarToRemove = saved.media.avatar
  dialog = await appearanceDialog(ordinary.page)
  await dialog.getByRole('button', { name: '更换头像', exact: true }).hover()
  await dialog.getByRole('button', { name: '移除头像', exact: true }).click()
  await dialog.getByRole('button', { name: '预览', exact: true }).click()
  assert.equal((await mediaResponse(ordinary.page, avatarToRemove)).status(), 200)
  await cancelDialog(ordinary.page, dialog)
  dialog = await appearanceDialog(ordinary.page)
  await dialog.getByRole('button', { name: '更换头像', exact: true }).focus()
  await dialog.getByRole('button', { name: '移除头像', exact: true }).click()
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(dialog)
  saved = await readAppearance(ordinary.page)
  assert.equal(saved.media.avatar, null)
  assert.equal((await mediaResponse(ordinary.page, avatarToRemove)).status(), 404)
  assert.equal(await ordinary.page.locator('.user-menu-trigger .user-avatar img').count(), 0)
  checked('avatar removal is cancellable until saved and then deletes its UUID and restores the initial-letter fallback')
  await saveInDialog(ordinary.page, { page_text_opacity: 0, workspace_text_opacity: 0, terminal_text_opacity: 0 })
  dialog = await appearanceDialog(ordinary.page)
  await assertRecoveryText(dialog)
  await capture(ordinary.page, 'appearance-zero-text-recovery', dialog)
  await dialog.getByRole('button', { name: '恢复默认', exact: true }).click()
  await dialog.getByRole('button', { name: '预览', exact: true }).click()
  await waitRegionImage(ordinary.page, 'page', false)
  await assertRecoveryText(dialog)
  await capture(ordinary.page, 'appearance-mobile-default-preview', dialog)
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await waitForCleanSettings(dialog)
  const cleared = await readAppearance(ordinary.page)
  assert.ok(slots.every((slot) => cleared.media[slot] === null))
  assert.ok(wallpaperSlots.every((slot) => cleared.media[`mobile_${slot}`] === null))
  assert.equal(cleared.primary_color, '')
  for (const key of opacityKeys) {
    assert.equal(cleared[key], defaults[key])
    assert.equal(cleared.mobile[key], defaults[key])
  }
  for (const slot of slots) if (saved.media[slot]) assert.equal((await mediaResponse(ordinary.page, saved.media[slot], { 'If-None-Match': etags[slot] })).status(), 404)
  assert.deepEqual(await (await ordinary.page.request.get(origin + '/api/account/preferences')).json(), expectedFonts)
  checked('390px cover and default preview remain recoverable at zero text opacity and saving defaults deletes images without changing fonts')
  completed = true
} catch (error) {
  await Promise.allSettled(contexts.flatMap((context, contextIndex) => context.pages().map((page, pageIndex) =>
    page.screenshot({ path: join(evidence, `failure-${contextIndex}-${pageIndex}.png`), fullPage: true, animations: 'disabled' }),
  )))
  throw error
} finally {
  try {
    for (const file of temporaryFiles) {
      const editor = file.terminal.page.getByRole('dialog', { name: file.path, exact: true })
      if (await editor.isVisible()) await editor.getByRole('button', { name: '关闭', exact: true }).click()
      await shellCommand(file.terminal, `rm -- '${file.path}' && test ! -e '${file.path}'`, 'PROFILE_FILE_CLEANUP')
    }
    for (const [actor, previous] of [[ordinary, originalUser], [administrator, originalAdmin]]) {
      if (fixtureVerified && actor && previous) {
        await saveAppearance(actor.page, { ...Object.fromEntries(opacityKeys.map((key) => [key, previous[key]])),
          mobile: previous.mobile, primary_color: previous.primary_color }, {},
        Object.fromEntries(Object.keys(previous.media).map((slot) => [slot, 'remove'])))
      }
    }
    if (fixtureVerified && ordinary && originalFontPreferences) {
      const current = await (await ordinary.page.request.get(origin + '/api/account/preferences')).json()
      await ordinary.page.request.put(origin + '/api/account/preferences', { headers: { Origin: origin }, data: {
        terminal_font_family: originalFontPreferences.terminal_font_family, terminal_font_size: originalFontPreferences.terminal_font_size, version: current.version,
      } })
    }
    if (administrator && originalWatermark) {
      const current = await (await administrator.page.request.get(origin + '/api/settings/watermark')).json()
      await administrator.page.request.put(origin + '/api/settings/ui.watermark', { data: { value: originalWatermark.value, version: current.version }, headers: { Origin: origin } })
    }
  } finally {
    await Promise.all(contexts.map((context) => context.close()))
    await browser.close()
  }
  await writeFile(join(evidence, 'results.json'), JSON.stringify({ passed: completed && errors.length === 0, results, pageErrors: errors.length, sourceHashes, screenshots, terminalFacts }, null, 2) + '\n', { mode: 0o600 })
}
assert.deepEqual(errors, [], 'browser page errors occurred')
console.log(`PASS ${results.length} personal appearance acceptance groups; local evidence only`)
