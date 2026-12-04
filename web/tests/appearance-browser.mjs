// Opt-in acceptance against an isolated, actual Panel/PostgreSQL/Vite instance.
// This script does not mock routes, provision users, launch services or upload evidence.
// OPSCAIRN_APPEARANCE_RUNTIME may name a private JSON file containing:
// { origin, admin: { username, password }, user: { username, password },
//   agentWorkspacePath, sshWorkspacePath, evidenceDir? }
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { spawnSync } from 'node:child_process'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { dirname, isAbsolute, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

assert.equal(process.env.OPSCAIRN_APPEARANCE_ACCEPTANCE, '1', 'explicit isolated acceptance opt-in required')
const runtime = process.env.OPSCAIRN_APPEARANCE_RUNTIME
  ? JSON.parse(await readFile(process.env.OPSCAIRN_APPEARANCE_RUNTIME, 'utf8'))
  : {}
const origin = process.env.OPSCAIRN_APPEARANCE_URL ?? runtime.origin
assert.ok(origin, 'isolated application URL required')
const appURL = new URL(origin)
assert.ok(['localhost', '127.0.0.1', '[::1]'].includes(appURL.hostname), 'acceptance must target a loopback instance')
assert.equal(appURL.pathname, '/', 'application URL must be an origin')
assert.equal(appURL.username + appURL.password, '', 'credentials belong in the private runtime file')
const admin = {
  username: process.env.OPSCAIRN_APPEARANCE_ADMIN_NAME ?? runtime.admin?.username,
  password: process.env.OPSCAIRN_APPEARANCE_ADMIN_PASSWORD ?? runtime.admin?.password,
}
const user = {
  username: process.env.OPSCAIRN_APPEARANCE_USER_NAME ?? runtime.user?.username,
  password: process.env.OPSCAIRN_APPEARANCE_USER_PASSWORD ?? runtime.user?.password,
}
for (const account of [admin, user]) {
  assert.ok(typeof account.username === 'string' && account.username.length, 'isolated username required')
  assert.ok(typeof account.password === 'string' && account.password.length, 'isolated password required')
}
assert.notEqual(admin.username, user.username, 'acceptance requires separate admin and ordinary users')
process.on('uncaughtException', (error) => {
  let message = String(error.stack ?? error.message)
  for (const account of [admin, user]) message = message.replaceAll(account.password, '[redacted]')
  console.error(`FAIL appearance acceptance: ${message}`)
  process.exitCode = 1
})
const workspacePaths = [
  process.env.OPSCAIRN_APPEARANCE_AGENT_WORKSPACE ?? runtime.agentWorkspacePath,
  process.env.OPSCAIRN_APPEARANCE_SSH_WORKSPACE ?? runtime.sshWorkspacePath,
]
for (const path of workspacePaths) {
  assert.ok(typeof path === 'string' && path.startsWith('/workspace/'), 'real Agent and SSH workspace paths required')
  assert.equal(new URL(path, origin).origin, appURL.origin, 'workspace must remain same-origin')
}
const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const evidence = resolve(process.env.OPSCAIRN_APPEARANCE_EVIDENCE ?? runtime.evidenceDir ?? join(root, 'work/appearance-evidence'))
const evidenceRelative = relative(join(root, 'work'), evidence)
assert.ok(!evidenceRelative.startsWith('..') && !isAbsolute(evidenceRelative), 'evidence must remain in the ignored local work directory')
await mkdir(evidence, { recursive: true, mode: 0o700 })
const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const browser = await chromium.launch({
  executablePath: process.env.OPSCAIRN_CHROMIUM ?? '/usr/bin/chromium',
  headless: true,
  args: ['--no-sandbox'],
})
const results = []
const contexts = []
const errors = []
let completed = false
const sources = [
  'web/src/App.vue',
  'web/src/stores/appearance.ts',
  'web/src/components/TerminalSettings.vue',
  'web/src/components/TerminalSession.vue',
  'web/src/components/GlobalWatermark.vue',
  'web/src/components/WatermarkSettings.vue',
  'web/src/components/UserMenu.vue',
  'web/src/views/TerminalView.vue',
  'web/src/terminalFonts.ts',
  'web/src/styles/theme.css',
]
const sourceHashes = Object.fromEntries(await Promise.all(sources.map(async (path) => [
  path, createHash('sha256').update(await readFile(join(root, path))).digest('hex'),
])))
function checked(label) {
  results.push(label)
  console.log(`PASS ${label}`)
}
async function request(page, path, data, method = 'GET') {
  return page.evaluate(async ({ path, data, method }) => {
    const response = await fetch(path, {
      method,
      headers: { 'Content-Type': 'application/json' },
      ...(method === 'GET' ? {} : { body: JSON.stringify(data) }),
    })
    const text = await response.text()
    return {
      status: response.status,
      body: text ? JSON.parse(text) : null,
      cache: response.headers.get('Cache-Control'),
    }
  }, { path, data, method })
}
async function authenticated(account, viewport = { width: 1440, height: 1000 }) {
  const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport, deviceScaleFactor: 2 })
  contexts.push(context)
  await context.addInitScript(() => {
    window.appearanceResizeEvents = []
    const send = WebSocket.prototype.send
    WebSocket.prototype.send = function (data) {
      if (typeof data === 'string') {
        try {
          const value = JSON.parse(data)
          if (value.type === 'resize') window.appearanceResizeEvents.push({ cols: value.cols, rows: value.rows })
        } catch {}
      }
      return send.call(this, data)
    }
  })
  const page = await context.newPage()
  page.on('pageerror', () => errors.push('browser page error'))
  await page.goto(new URL('/login', origin).href)
  await page.getByRole('textbox', { name: '用户名', exact: true }).fill(account.username)
  await page.getByRole('textbox', { name: '密码', exact: true }).fill(account.password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.waitForURL((url) => url.pathname !== '/login')
  return { context, page }
}
async function terminalDialog(page) {
  await page.getByRole('button', { name: '个人菜单', exact: true }).click()
  await page.getByRole('menuitem', { name: '终端设置', exact: true }).click()
  const dialog = page.getByRole('region', { name: '终端设置', exact: true })
  await dialog.waitFor()
  await dialog.locator('input[aria-label="终端字号"]').waitFor()
  return dialog
}
const fontNames = { hack: 'Hack Nerd Font Mono', 'fira-code': 'Fira Code', 'jetbrains-mono': 'JetBrains Mono' }
async function setFont(page, value, family) {
  const dialog = await terminalDialog(page)
  if (family) {
    await dialog.locator('.el-select__wrapper').click()
    await page.getByRole('option', { name: fontNames[family], exact: true }).click()
  }
  await dialog.locator('input[aria-label="终端字号"]').fill(String(value))
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  const sizes = await save.evaluateHandle((button) => {
    const size = () => {
      const { width, height } = button.getBoundingClientRect()
      return { width, height }
    }
    const result = { idle: size(), busy: null }
    const observer = new MutationObserver(() => {
      if (button.getAttribute('aria-busy') === 'true') {
        result.busy = size()
        observer.disconnect()
      }
    })
    observer.observe(button, { attributes: true, attributeFilter: ['aria-busy'] })
    return result
  })
  await save.click()
  await dialog.locator('button:disabled:not(.is-loading)').filter({ hasText: /^保存$/ }).waitFor()
  const { idle, busy } = await sizes.jsonValue()
  await sizes.dispose()
  assert.deepEqual(busy, idle, 'loading keeps the original save button size')
  const { width, height } = await save.boundingBox()
  assert.deepEqual({ width, height }, idle, 'completed save keeps the original button size')
  const saved = await request(page, '/api/account/preferences')
  assert.equal(saved.status, 200)
  assert.equal(saved.body.terminal_font_size, value)
  if (family) assert.equal(saved.body.terminal_font_family, family)
}
async function capture(page, name, component) {
  await page.screenshot({ path: join(evidence, `${name}-full.png`), fullPage: true, animations: 'disabled' })
  if (component) {
    const panel = component.locator('.el-dialog').first()
    const target = await panel.count() ? panel : component
    await target.screenshot({ path: join(evidence, `${name}-component.png`), animations: 'disabled' })
  }
}
async function currentWatermark(page) {
  const response = await request(page, '/api/settings/watermark')
  assert.equal(response.status, 200)
  return response.body
}
async function setWatermark(page, value) {
  const current = await currentWatermark(page)
  const saved = await request(page, '/api/settings/ui.watermark', { value, version: current.version }, 'PUT')
  assert.equal(saved.status, 200)
  return saved.body
}
async function watermarkSurface(page) {
  const overlay = page.getByTestId('global-watermark')
  await overlay.waitFor()
  await page.waitForFunction(() => {
    const root = document.querySelector('[data-testid="global-watermark"]')
    return root && [...root.querySelectorAll('*')].some((element) => getComputedStyle(element).backgroundImage.startsWith('url('))
  })
  const surface = await overlay.evaluate((element) => {
    const style = getComputedStyle(element)
    const bounds = element.getBoundingClientRect()
    const tiles = [...element.querySelectorAll('*')].map((child) => getComputedStyle(child)).filter((value) => value.backgroundImage !== 'none')
    return {
      position: style.position,
      pointerEvents: style.pointerEvents,
      zIndex: Number(style.zIndex),
      hidden: element.getAttribute('aria-hidden'),
      bounds: { x: bounds.x, y: bounds.y, width: bounds.width, height: bounds.height },
      backgrounds: tiles.map((style) => style.backgroundImage),
      backgroundSizes: tiles.map((style) => style.backgroundSize),
    }
  })
  assert.equal(surface.position, 'fixed')
  assert.equal(surface.pointerEvents, 'none')
  assert.equal(surface.hidden, 'true')
  assert.equal(surface.bounds.x, 0)
  assert.equal(surface.bounds.y, 0)
  assert.deepEqual([surface.bounds.width, surface.bounds.height], Object.values(page.viewportSize()))
  surface.backgroundHash = createHash('sha256').update(surface.backgrounds.join('\n')).digest('hex')
  delete surface.backgrounds
  return surface
}
async function terminalState(page) {
  return page.locator('.xterm:visible').evaluate((element) => {
    const rows = element.querySelector('.xterm-rows')
    return {
      fontSize: Number.parseFloat(getComputedStyle(rows).fontSize),
      fontFamily: getComputedStyle(rows).fontFamily,
      resize: window.appearanceResizeEvents.at(-1),
      resizeCount: window.appearanceResizeEvents.length,
    }
  })
}
async function waitForFont(page, value) {
  await page.waitForFunction((expected) => {
    const rows = [...document.querySelectorAll('.xterm-rows')].find((element) => element.getBoundingClientRect().width > 0)
    return rows && Number.parseFloat(getComputedStyle(rows).fontSize) === expected
  }, value)
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
}
async function loadedFont(page, size, family) {
  const name = fontNames[family]
  const loaded = await page.evaluate(async ({ size, name }) => {
    const regular = `${size}px "${name}"`
    const bold = `bold ${size}px "${name}"`
    const faces = await Promise.all([document.fonts.load(regular), document.fonts.load(bold)])
    return { counts: faces.map((items) => items.length), regular: document.fonts.check(regular), bold: document.fonts.check(bold) }
  }, { size, name })
  assert.ok(loaded.counts.every((count) => count > 0), 'selected built-in font faces are actually registered and loaded')
  assert.equal(loaded.regular && loaded.bold, true)
  assert.ok((await terminalState(page)).fontFamily.includes(name), 'existing terminal uses the selected built-in font')
}
async function remoteTerminalState(terminal, initialize = false) {
  const marker = `appearance-${terminal.name}`
  // ASCII shell input emits UTF-8 text; this checks font fallback without
  // conflating it with a browser/OS input-method composition implementation.
  const unicode = "printf '\\344\\270\\255\\346\\226\\207\\345\\233\\236\\351\\200\\200 \\316\\251 \\360\\237\\247\\255\\n'; "
  const command = `${initialize ? `export OPSCAIRN_UI_MARK=${marker}; ${unicode}` : ''}printf '\\nAPPEARANCE_STATE pid=%s marker=%s dims=' "$$" "$OPSCAIRN_UI_MARK"; stty size`
  terminal.output = ''
  const input = terminal.page.locator('.xterm:visible textarea')
  await input.focus()
  await terminal.page.keyboard.type(command)
  await terminal.page.keyboard.press('Enter')
  const pattern = new RegExp(`APPEARANCE_STATE pid=(\\d+) marker=(${marker}) dims=(\\d+)[ \\t]+(\\d+)`)
  const deadline = Date.now() + 10000
  let match
  while (!(match = terminal.output.match(pattern)) && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  assert.ok(match, 'real remote shell must return its PID, retained variable and terminal dimensions')
  return { pid: match[1], marker: match[2], rows: Number(match[3]), cols: Number(match[4]) }
}
async function fillWatermarkForm(page, value) {
  const section = page.locator('section[aria-label="全局水印"]')
  await section.waitFor()
  await section.locator('input[aria-label="水平间距"]').waitFor()
  const toggle = section.getByRole('switch', { name: '启用水印', exact: true })
  if (await toggle.isChecked() !== value.enabled) await section.locator('.el-switch').click()
  await section.getByRole('textbox', { name: '水印文字', exact: true }).fill(value.text)
  for (const [label, field] of [
    ['水平间距', 'gap_x'],
    ['垂直间距', 'gap_y'],
    ['旋转角度', 'angle'],
  ]) {
    await section.getByRole('spinbutton', { name: label, exact: true }).fill(String(value[field]))
  }
  await section.getByRole('button', { name: '保存', exact: true }).click()
  await page.waitForFunction(async (expected) => {
    const response = await fetch('/api/settings/watermark')
    const setting = await response.json()
    return Object.keys(expected).every((key) => setting.value[key] === expected[key])
  }, value)
  return section
}

let adminPage
let userPage
let originalAdminPreferences
let originalUserPreferences
let originalWatermark
try {
  const administrator = await authenticated(admin)
  adminPage = administrator.page
  const ordinary = await authenticated(user)
  userPage = ordinary.page
  const adminPreferences = await request(adminPage, '/api/account/preferences')
  const userPreferences = await request(userPage, '/api/account/preferences')
  assert.equal(adminPreferences.status, 200)
  assert.equal(userPreferences.status, 200)
  originalAdminPreferences = adminPreferences.body
  originalUserPreferences = userPreferences.body
  originalWatermark = await currentWatermark(adminPage)
  assert.deepEqual((await currentWatermark(userPage)).value, originalWatermark.value)
  assert.match(userPreferences.cache ?? '', /no-store/)
  assert.equal((await request(userPage, '/api/settings')).status, 403)
  assert.equal((await request(userPage, '/api/settings/ui.watermark', {
    value: originalWatermark.value,
    version: originalWatermark.version,
  }, 'PUT')).status, 403)
  checked('ordinary user reads own preferences and effective watermark; admin settings remain forbidden')

  await setFont(adminPage, 17)
  assert.equal((await request(userPage, '/api/account/preferences')).body.terminal_font_size, originalUserPreferences.terminal_font_size)
  await setFont(userPage, 19)
  assert.equal((await request(adminPage, '/api/account/preferences')).body.terminal_font_size, 17)
  checked('menu changes persist separately for admin and ordinary user')

  const savedPreferences = (await request(userPage, '/api/account/preferences')).body
  for (const value of [9, 33, 13.5]) {
    assert.equal((await request(userPage, '/api/account/preferences', {
      terminal_font_family: savedPreferences.terminal_font_family,
      terminal_font_size: value, version: savedPreferences.version,
    }, 'PUT')).status, 400)
  }
  await setFont(userPage, 10)
  await setFont(userPage, 32)
  const stale = await request(userPage, '/api/account/preferences', {
    terminal_font_family: savedPreferences.terminal_font_family,
    terminal_font_size: 15, version: savedPreferences.version,
  }, 'PUT')
  assert.equal(stale.status, 409)
  checked('font bounds 10 and 32 work; invalid values and stale updates are rejected')

  await userPage.reload()
  let dialog = await terminalDialog(userPage)
  assert.equal(await dialog.locator('input[aria-label="终端字号"]').inputValue(), '32')
  await capture(userPage, 'terminal-settings', dialog)
  await dialog.getByRole('spinbutton', { name: '终端字号' }).fill('27')
  await userPage.getByRole('button', { name: '个人菜单', exact: true }).click()
  await userPage.getByRole('menuitem', { name: '个人外观', exact: true }).click()
  await userPage.waitForURL('**/settings/appearance')
  assert.equal(await dialog.getByRole('spinbutton', { name: '终端字号' }).inputValue(), '27')
  await userPage.getByRole('link', { name: '监控总览', exact: true }).click()
  const leave = userPage.getByRole('dialog').filter({ hasText: '放弃未保存的修改' })
  await leave.getByRole('button', { name: '继续编辑' }).click()
  assert.equal(new URL(userPage.url()).pathname, '/settings/appearance')
  await userPage.getByRole('link', { name: '监控总览', exact: true }).click()
  await leave.getByRole('button', { name: '放弃修改' }).click()
  await userPage.waitForURL('**/dashboard')
  assert.equal((await request(userPage, '/api/account/preferences')).body.terminal_font_size, 32)
  checked('section shortcuts preserve the draft and leaving the settings document discards it only after confirmation')
  const secondDevice = await authenticated(user)
  assert.equal((await request(secondDevice.page, '/api/account/preferences')).body.terminal_font_size, 32)
  dialog = await terminalDialog(secondDevice.page)
  assert.equal(await dialog.locator('input[aria-label="终端字号"]').inputValue(), '32')
  assert.ok(await dialog.getByRole('button', { name: '取消', exact: true }).isDisabled())
  checked('saved preference survives reload and a fresh independently authenticated browser context')

  const terminalPages = []
  for (let index = 0; index < workspacePaths.length; index++) {
    const page = await ordinary.context.newPage()
    page.on('pageerror', () => errors.push('browser page error'))
    const terminal = { page, name: index === 0 ? 'agent' : 'ssh', sockets: 0, output: '' }
    page.on('websocket', (socket) => {
      if (!new URL(socket.url()).pathname.startsWith('/api/')) return
      terminal.sockets++
      socket.on('framereceived', ({ payload }) => {
        terminal.output = (terminal.output + (typeof payload === 'string' ? payload : payload.toString('utf8'))).slice(-131072)
      })
    })
    await page.goto(new URL(workspacePaths[index], origin).href)
    await page.getByRole('button', { name: '文件', exact: true }).waitFor()
    await page.waitForFunction(() => !document.querySelector('button[aria-label="文件"]').disabled)
    await waitForFont(page, 32)
    await page.waitForFunction(() => window.appearanceResizeEvents.length > 0)
    const state = await terminalState(page)
    assert.match(state.fontFamily, /Hack Nerd Font Mono/)
    await loadedFont(page, 32, 'hack')
    terminal.before = state
    terminal.remoteBefore = await remoteTerminalState(terminal, true)
    terminal.socketCount = terminal.sockets
    const search = page.locator('.resource-search input')
    await search.focus()
    terminalPages.push(terminal)
  }
  await userPage.bringToFront()
  await setFont(userPage, 18, 'fira-code')
  for (const terminal of terminalPages) {
    await terminal.page.bringToFront()
    await waitForFont(terminal.page, 18)
    await loadedFont(terminal.page, 18, 'fira-code')
    await terminal.page.waitForFunction((previousCount) => window.appearanceResizeEvents.length > previousCount, terminal.before.resizeCount)
    const state = await terminalState(terminal.page)
    assert.ok(state.resize.cols > terminal.before.resize.cols, 'font reduction refits columns and sends an actual terminal resize')
    assert.ok(state.resize.rows > terminal.before.resize.rows, 'font reduction refits rows and sends an actual terminal resize')
    assert.equal(await terminal.page.locator('.resource-search input').evaluate((element) => document.activeElement === element), true, 'cross-tab preference refresh preserves input focus')
    assert.equal(terminal.sockets, terminal.socketCount, 'font changes do not reconnect the actual terminal WebSocket')
    const remote = await remoteTerminalState(terminal)
    assert.equal(remote.pid, terminal.remoteBefore.pid, 'font changes preserve the existing remote shell process')
    assert.equal(remote.marker, terminal.remoteBefore.marker, 'font changes preserve the remote environment')
    assert.deepEqual([remote.cols, remote.rows], [state.resize.cols, state.resize.rows], 'remote stty agrees with the actual resize message')
    assert.equal(await terminal.page.locator('.xterm-rows:visible').evaluate((element) => element.textContent.includes('APPEARANCE_STATE')), true, 'terminal output survives the live font update')
    await capture(terminal.page, `${terminal.name}-font-resize`, terminal.page.locator('.session-terminal:visible'))
  }
  checked('open Agent and SSH terminals load Fira Code after cross-tab font changes and preserve shell, focus and resize state')

  await userPage.bringToFront()
  await setFont(userPage, 20, 'jetbrains-mono')
  for (const terminal of terminalPages) {
    await terminal.page.bringToFront()
    await waitForFont(terminal.page, 20)
    await loadedFont(terminal.page, 20, 'jetbrains-mono')
    const state = await terminalState(terminal.page)
    const remote = await remoteTerminalState(terminal)
    assert.equal(remote.pid, terminal.remoteBefore.pid)
    assert.equal(terminal.sockets, terminal.socketCount)
    assert.deepEqual([remote.cols, remote.rows], [state.resize.cols, state.resize.rows])
    assert.equal(await terminal.page.locator('.xterm-rows:visible').evaluate((element) => element.textContent.includes('中文回退')), true, 'UTF-8 text remains in the terminal buffer with system glyph fallback')
    await capture(terminal.page, `${terminal.name}-jetbrains-font`, terminal.page.locator('.session-terminal:visible'))
  }
  const fontDevice = await authenticated(user)
  const fontDevicePreferences = (await request(fontDevice.page, '/api/account/preferences')).body
  assert.equal(fontDevicePreferences.terminal_font_family, 'jetbrains-mono')
  assert.equal(fontDevicePreferences.terminal_font_size, 20)
  dialog = await terminalDialog(fontDevice.page)
  assert.equal(await dialog.locator('input[aria-label="终端字号"]').inputValue(), '20')
  assert.equal(await dialog.getByText('JetBrains Mono', { exact: true }).count() > 0, true)
  assert.ok(await dialog.getByRole('button', { name: '取消', exact: true }).isDisabled())
  checked('JetBrains Mono faces load in both real terminals and the family/size preference survives an independent login')

  const hiddenAgent = terminalPages[0]
  await hiddenAgent.page.bringToFront()
  const beforeHidden = await remoteTerminalState(hiddenAgent)
  await hiddenAgent.page.locator('.connection-row').filter({ has: hiddenAgent.page.locator('.connection-name') }).filter({ hasText: runtime.sshConnectionName ?? 'Appearance SSH' }).click()
  await hiddenAgent.page.locator('.session-tab.active .tab-protocol[aria-label="SSH"]').waitFor()
  await hiddenAgent.page.waitForFunction(() => !document.querySelector('button[aria-label="文件"]').disabled)
  await waitForFont(hiddenAgent.page, 20)
  const twoSessionSockets = hiddenAgent.sockets
  assert.equal(twoSessionSockets, hiddenAgent.socketCount + 1, 'opening a second workspace session creates one expected SSH socket')
  await userPage.bringToFront()
  await setFont(userPage, 24, 'hack')
  await hiddenAgent.page.bringToFront()
  await waitForFont(hiddenAgent.page, 24)
  await loadedFont(hiddenAgent.page, 24, 'hack')
  await hiddenAgent.page.locator('.session-tab').filter({ has: hiddenAgent.page.locator('.tab-protocol[aria-label="Agent"]') }).getByRole('tab').click()
  await waitForFont(hiddenAgent.page, 24)
  await loadedFont(hiddenAgent.page, 24, 'hack')
  const activatedState = await terminalState(hiddenAgent.page)
  const afterHidden = await remoteTerminalState(hiddenAgent)
  assert.equal(afterHidden.pid, beforeHidden.pid, 'reactivating the hidden session preserves its original shell')
  assert.equal(afterHidden.marker, beforeHidden.marker)
  assert.equal(hiddenAgent.sockets, twoSessionSockets, 'changing hidden session preferences and switching tabs does not reconnect sockets')
  assert.deepEqual([afterHidden.cols, afterHidden.rows], [activatedState.resize.cols, activatedState.resize.rows], 'a hidden terminal refits after its workspace tab becomes visible')
  await capture(hiddenAgent.page, 'hidden-workspace-tab-refit', hiddenAgent.page.locator('.workspace-main'))
  checked('an internally hidden Agent session adopts font changes and refits on activation with its shell and socket intact')

  await adminPage.bringToFront()
  await adminPage.goto(new URL('/settings/watermark', origin).href)
  const watermark = { enabled: true, text: 'OpsCairn · acceptance', gap_x: 160, gap_y: 120, angle: -22 }
  let watermarkSection = await fillWatermarkForm(adminPage, watermark)
  const firstSurface = await watermarkSurface(adminPage)
  await capture(adminPage, 'watermark-settings', watermarkSection)
  await adminPage.reload()
  assert.deepEqual((await currentWatermark(adminPage)).value, watermark)
  await watermarkSurface(adminPage)
  const angledWatermark = { ...watermark, angle: 35 }
  watermarkSection = await fillWatermarkForm(adminPage, angledWatermark)
  let angledSurface = await watermarkSurface(adminPage)
  for (let attempt = 0; angledSurface.backgroundHash === firstSurface.backgroundHash && attempt < 20; attempt++) {
    await new Promise((resolve) => setTimeout(resolve, 50))
    angledSurface = await watermarkSurface(adminPage)
  }
  assert.notEqual(angledSurface.backgroundHash, firstSurface.backgroundHash, 'changing only the angle redraws the canvas watermark')
  assert.deepEqual((await currentWatermark(adminPage)).value, angledWatermark)
  await capture(adminPage, 'watermark-angle-only', watermarkSection)
  const changedWatermark = { ...angledWatermark, gap_x: 80, gap_y: 60 }
  watermarkSection = await fillWatermarkForm(adminPage, changedWatermark)
  let changedSurface = await watermarkSurface(adminPage)
  for (let attempt = 0; JSON.stringify(changedSurface.backgroundSizes) === JSON.stringify(angledSurface.backgroundSizes) && attempt < 20; attempt++) {
    await new Promise((resolve) => setTimeout(resolve, 50))
    changedSurface = await watermarkSurface(adminPage)
  }
  assert.notDeepEqual(changedSurface.backgroundSizes, angledSurface.backgroundSizes, 'changing only the gaps changes the repeated tile dimensions')
  assert.deepEqual((await currentWatermark(adminPage)).value, changedWatermark)
  await capture(adminPage, 'watermark-gap-only', watermarkSection)
  checked('admin watermark form persists text; angle-only redraws and gap-only changes repetition dimensions after reload')

  dialog = await terminalDialog(adminPage)
  const dialogZ = await dialog.evaluate((element) => {
    let current = element
    let highest = 0
    while (current) {
      const z = Number(getComputedStyle(current).zIndex)
      if (Number.isFinite(z)) highest = Math.max(highest, z)
      current = current.parentElement
    }
    return highest
  })
  assert.ok((await watermarkSurface(adminPage)).zIndex > dialogZ, 'watermark covers settings content')
  await dialog.locator('input[aria-label="终端字号"]').fill('20')
  await capture(adminPage, 'watermark-dialog', dialog)
  await dialog.getByRole('button', { name: '取消', exact: true }).click()
  await adminPage.getByRole('dialog').filter({ hasText: '放弃未保存的修改' }).getByRole('button', { name: '放弃修改', exact: true }).click()
  await dialog.locator('button:disabled:not(.is-loading)').filter({ hasText: /^保存$/ }).waitFor()
  await adminPage.goto(new URL('/settings/appearance', origin).href)
  const heading = adminPage.getByRole('heading', { name: '头像', exact: true })
  assert.equal(await heading.evaluate((element) => {
    const selection = window.getSelection()
    const range = document.createRange()
    range.selectNodeContents(element)
    selection.removeAllRanges()
    selection.addRange(range)
    return selection.toString()
  }), '头像')
  const scrollable = adminPage.getByRole('region', { name: '设置内容' })
  await scrollable.evaluate((element) => { element.scrollTop = 0 })
  await scrollable.hover()
  await adminPage.mouse.wheel(0, 700)
  await adminPage.waitForFunction(() => document.querySelector('.settings-content').scrollTop > 0)
  checked('watermark covers dialogs while pointer input, text selection and page scrolling remain usable')

  const agentPage = terminalPages[0].page
  await agentPage.bringToFront()
  await agentPage.reload()
  await waitForFont(agentPage, 24)
  await watermarkSurface(agentPage)
  await agentPage.getByRole('button', { name: '文件', exact: true }).click()
  const drawer = agentPage.getByRole('complementary', { name: '文件管理', exact: true })
  await drawer.waitFor()
  assert.ok((await watermarkSurface(agentPage)).zIndex > Number(await drawer.evaluate((element) => getComputedStyle(element).zIndex)))
  await capture(agentPage, 'watermark-files-drawer', drawer)
  await agentPage.getByRole('button', { name: '关闭文件管理', exact: true }).click()
  await drawer.waitFor({ state: 'hidden' })
  checked('ordinary user watermark covers the dark workspace and file drawer without blocking its controls')

  await userPage.bringToFront()
  await userPage.setViewportSize({ width: 390, height: 844 })
  await userPage.reload()
  await watermarkSurface(userPage)
  dialog = await terminalDialog(userPage)
  const bounds = await dialog.boundingBox()
  assert.ok(bounds.x >= 0 && bounds.x + bounds.width <= 390, 'terminal dialog fits the phone viewport')
  await capture(userPage, 'terminal-settings-mobile', dialog)
  await dialog.getByRole('button', { name: '恢复默认', exact: true }).click()
  assert.equal(await dialog.locator('input[aria-label="终端字号"]').inputValue(), '13')
  assert.equal((await request(userPage, '/api/account/preferences')).body.terminal_font_size, 24, 'restore-default only edits the draft until saved')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await dialog.locator('button:disabled:not(.is-loading)').filter({ hasText: /^保存$/ }).waitFor()
  assert.equal((await request(userPage, '/api/account/preferences')).body.terminal_font_size, 13)
  assert.equal((await request(userPage, '/api/account/preferences')).body.terminal_font_family, 'hack')
  checked('390px terminal dialog remains usable and restoring the default persists only after saving')

  await adminPage.bringToFront()
  await adminPage.setViewportSize({ width: 390, height: 844 })
  await adminPage.goto(new URL('/settings/watermark', origin).href)
  watermarkSection = adminPage.locator('section[aria-label="全局水印"]')
  await watermarkSection.waitFor()
  await watermarkSurface(adminPage)
  await capture(adminPage, 'watermark-settings-mobile', watermarkSection)
  checked('watermark settings and overlay are captured at 390px for visual inspection')

  await fontDevice.page.bringToFront()
  await fontDevice.page.reload()
  await watermarkSurface(fontDevice.page)
  await fontDevice.page.getByRole('button', { name: '个人菜单', exact: true }).click()
  await fontDevice.page.getByRole('menuitem', { name: '退出登录', exact: true }).click()
  await fontDevice.page.waitForURL((url) => url.pathname === '/login')
  assert.equal(await fontDevice.page.getByTestId('global-watermark').count(), 0)
  await fontDevice.page.getByRole('textbox', { name: '用户名', exact: true }).fill(admin.username)
  await fontDevice.page.getByRole('textbox', { name: '密码', exact: true }).fill(admin.password)
  await fontDevice.page.getByRole('button', { name: '登录', exact: true }).click()
  await fontDevice.page.waitForURL((url) => url.pathname !== '/login')
  dialog = await terminalDialog(fontDevice.page)
  assert.equal(await dialog.locator('input[aria-label="终端字号"]').inputValue(), '17')
  assert.ok(await dialog.getByRole('button', { name: '取消', exact: true }).isDisabled())
  checked('logout removes the watermark and switching accounts in one tab reloads the new user preferences')

  await setWatermark(adminPage, { ...changedWatermark, enabled: false })
  await userPage.reload()
  await userPage.getByTestId('global-watermark').waitFor({ state: 'hidden' })
  const anonymous = await browser.newContext({ ignoreHTTPSErrors: true })
  contexts.push(anonymous)
  const loginPage = await anonymous.newPage()
  await loginPage.goto(new URL('/login', origin).href)
  assert.equal(await loginPage.getByTestId('global-watermark').count(), 0)
  assert.equal((await request(loginPage, '/api/account/preferences')).status, 401)
  assert.equal((await request(loginPage, '/api/settings/watermark')).status, 401)
  checked('disabled watermark disappears and unauthenticated login has no watermark or settings access')
  completed = true
} catch (error) {
  await Promise.allSettled(contexts.flatMap((context, contextIndex) => context.pages().map((page, pageIndex) =>
    page.screenshot({ path: join(evidence, `failure-${contextIndex}-${pageIndex}.png`), fullPage: true }),
  )))
  throw error
} finally {
  async function restorePreferences(page, previous) {
    if (!page || !previous) return
    const current = await request(page, '/api/account/preferences')
    assert.equal(current.status, 200)
    assert.equal((await request(page, '/api/account/preferences', {
      terminal_font_family: previous.terminal_font_family,
      terminal_font_size: previous.terminal_font_size,
      version: current.body.version,
    }, 'PUT')).status, 200)
  }
  try {
    await restorePreferences(adminPage, originalAdminPreferences)
    await restorePreferences(userPage, originalUserPreferences)
    if (adminPage && originalWatermark) await setWatermark(adminPage, originalWatermark.value)
  } finally {
    await Promise.all(contexts.map((context) => context.close()))
    await browser.close()
  }
  const revision = spawnSync('git', ['rev-parse', 'HEAD'], { cwd: root, encoding: 'utf8' })
  await writeFile(join(evidence, 'results.json'), JSON.stringify({
    passed: completed && errors.length === 0,
    results,
    pageErrors: errors.length,
    backend: 'actual isolated Go Panel and PostgreSQL; real Agent and SSH terminals',
    screenshots: 'local only, CSS viewport at deviceScaleFactor 2',
    baseRevision: revision.status === 0 ? revision.stdout.trim() : 'unavailable',
    sourceHashes,
  }, null, 2) + '\n', { mode: 0o600 })
}
assert.deepEqual(errors, [], 'browser page errors occurred')
console.log(`PASS ${results.length} appearance acceptance groups; local evidence only`)
