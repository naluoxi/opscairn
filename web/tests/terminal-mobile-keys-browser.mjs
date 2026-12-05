// Run against the built workspace. Browser touch actions and WebSocket payloads are real;
// VisualViewport changes model the software keyboard because headless browsers have no OS keyboard.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const { chromium, webkit } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const dist = process.env.OPSCAIRN_TERMINAL_TEST_DIST ?? fileURLToPath(new URL('../dist', import.meta.url))
const evidence = process.env.OPSCAIRN_TERMINAL_TEST_SCREENSHOTS
const origin = 'http://terminal.test'
const fixtures = {
  '/api/auth/me': { id: '1', username: 'tester', role: 'admin', enabled: true },
  '/api/account/appearance': { version: '0', media: {} },
  '/api/settings/watermark': { value: { enabled: false } },
  '/api/hosts': [{
    host_id: '1', name: 'Terminal keys fixture', agent_id: 'test-agent', online: true, can_agent_terminal: true,
  }],
  '/api/hosts/1/ssh-connections': { enabled: false, connections: [] },
  '/api/asset-groups': [],
  '/api/databases': [],
}

async function openTerminal(browser, options) {
  const page = await browser.newPage({ locale: 'zh-CN', ...options })
  page.setDefaultTimeout(8000)
  const input = []
  const dimensions = []
  const errors = []
  let output
  page.on('pageerror', (error) => errors.push(String(error)))
  if (options.hasTouch) {
    await page.addInitScript(() => {
      const native = window.visualViewport
      const viewport = new EventTarget()
      let keyboard
      Object.defineProperties(viewport, {
        height: { get: () => keyboard?.height ?? native.height },
        width: { get: () => native.width },
        offsetTop: { get: () => keyboard?.offsetTop ?? native.offsetTop },
        offsetLeft: { get: () => native.offsetLeft },
        scale: { get: () => native.scale },
      })
      Object.defineProperty(window, 'visualViewport', { value: viewport })
      window.testKeyboard = (value) => {
        keyboard = value
        viewport.dispatchEvent(new Event('resize'))
        viewport.dispatchEvent(new Event('scroll'))
      }
      document.addEventListener('pointerdown', (event) => {
        if (event.target.closest('.terminal-keys')) window.testPointerType = event.pointerType
      })
    })
  }
  await page.routeWebSocket('**/*', (socket) => {
    const url = new URL(socket.url())
    if (url.host !== new URL(origin).host || url.pathname !== '/api/ws/terminal' ||
      url.searchParams.get('agent') !== 'test-agent') return socket.close()
    output = (data) => socket.send(Buffer.from(data))
    socket.onMessage((message) => {
      if (typeof message !== 'string') input.push(message.toString())
      else {
        const control = JSON.parse(message)
        if (control.type === 'resize') dimensions.push({ cols: control.cols, rows: control.rows })
      }
    })
    socket.send(JSON.stringify({ type: 'latency_ready' }))
    output('keys-fixture> ')
  })
  await page.route('**/*', (route) => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) return route.abort()
    if (Object.hasOwn(fixtures, url.pathname)) return route.fulfill({ json: fixtures[url.pathname] })
    if (url.pathname.startsWith('/assets/')) return route.fulfill({ path: join(dist, url.pathname) })
    if (url.pathname === '/workspace/1') return route.fulfill({ path: join(dist, 'index.html') })
    return route.fulfill({ status: 404, json: {} })
  })
  await page.goto(origin + '/workspace/1')
  const screen = page.locator('.xterm-screen:visible')
  await screen.getByText(/keys-fixture>/).first().waitFor()
  const keys = page.getByRole('group', { name: '终端快捷键' })
  return { page, screen, keys, input, dimensions, errors, output, textarea: page.locator('.xterm textarea:visible') }
}

async function settle(page) {
  await page.evaluate(() => new Promise((done) => {
    requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(done)))
  }))
}

async function frameCheck(client, expected) {
  await settle(client.page)
  assert.deepEqual(client.input.splice(0), expected)
}

async function nativeText(client, text, iphone) {
  if (!iphone) {
    await client.page.keyboard.insertText(text)
    return
  }
  // Model the delayed printable iOS 229 keydown + insertText observed on the device.
  await client.textarea.evaluate(async (element, text) => {
    const key = { key: text, bubbles: true, composed: true, cancelable: true }
    const event = new KeyboardEvent('keydown', key)
    Object.defineProperty(event, 'keyCode', { value: 229 })
    if (!element.dispatchEvent(event)) throw new Error('native keydown canceled')
    await new Promise((done) => setTimeout(done, 15))
    const edit = { data: text, inputType: 'insertText', bubbles: true, composed: true }
    element.dispatchEvent(new InputEvent('beforeinput', { ...edit, cancelable: true }))
    element.value += text
    element.dispatchEvent(new InputEvent('input', edit))
    element.dispatchEvent(new KeyboardEvent('keyup', key))
  }, text)
}

async function measure(client) {
  const bar = await client.keys.boundingBox()
  assert.ok(bar)
  const visibleBottom = await client.page.evaluate(() => visualViewport.height + visualViewport.offsetTop)
  assert.ok(bar.y + bar.height <= visibleBottom + 1 && visibleBottom - bar.y - bar.height <= 1,
    'the key bar ends at the visible bottom edge')
  const buttons = client.keys.getByRole('button')
  assert.equal(await buttons.count(), 7)
  for (const button of await buttons.all()) {
    const box = await button.boundingBox()
    assert.ok(box && box.height >= 44 && box.width >= 44)
    assert.ok(box.x >= bar.x && box.x + box.width <= bar.x + bar.width + 0.1, 'all keys fit within the viewport')
  }
  const rows = client.screen.locator('.xterm-rows > div')
  const first = await rows.first().boundingBox()
  const last = await rows.last().boundingBox()
  assert.ok(first && last && last.y + last.height <= bar.y - first.height / 2 + 0.1,
    'the last terminal row leaves half a row above the key bar')
  assert.ok(await client.textarea.evaluate((element) => element === document.activeElement), 'terminal keeps focus')
  return bar
}

async function capture(client, name) {
  if (!evidence) return
  await mkdir(evidence, { recursive: true })
  const viewport = await client.page.evaluate(() => ({
    x: Math.floor(visualViewport.offsetLeft), y: Math.floor(visualViewport.offsetTop),
    width: Math.floor(visualViewport.width), height: Math.floor(visualViewport.height),
  }))
  await client.page.screenshot({ path: join(evidence, name + '-full.png'), clip: viewport })
  await client.keys.screenshot({ path: join(evidence, name + '-keys.png') })
}

async function verifyMobile(browser, iphone) {
  const client = await openTerminal(browser, {
    userAgent: iphone
      ? 'Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Mobile/15E148 Safari/604.1'
      : 'Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/151.0.0.0 Mobile Safari/537.36',
    viewport: { width: iphone ? 402 : 360, height: 844 },
    isMobile: true,
    hasTouch: true,
  })
  const { page, screen, keys, textarea } = client
  const name = iphone ? 'iphone' : 'android'
  const ctrl = keys.getByRole('button', { name: 'Ctrl' })
  const press = (name) => keys.getByRole('button', { name, exact: true }).tap()
  const arrows = ['上方向键', '下方向键', '左方向键', '右方向键']

  await screen.tap()
  await measure(client)
  await capture(client, name + '-keyboard-closed')
  const initial = client.dimensions.at(-1)
  await page.evaluate(() => window.testKeyboard({ height: 475, offsetTop: 18 }))
  await settle(page)
  await measure(client)
  assert.ok(client.dimensions.at(-1).rows < initial.rows)
  assert.equal(client.dimensions.at(-1).cols, initial.cols)

  await press('Ctrl')
  assert.equal(await ctrl.getAttribute('aria-pressed'), 'true')
  await frameCheck(client, [])
  await capture(client, name + '-keyboard-open')
  await nativeText(client, 'c', iphone)
  await nativeText(client, 'c', iphone)
  await frameCheck(client, ['\x03', 'c'])
  assert.equal(await ctrl.getAttribute('aria-pressed'), 'false')

  await press('Esc')
  await press('Tab')
  for (const arrow of arrows) await press(arrow)
  await frameCheck(client, ['\x1b', '\t', '\x1b[A', '\x1b[B', '\x1b[D', '\x1b[C'])
  assert.equal(await page.evaluate(() => window.testPointerType), 'touch')
  await measure(client)

  client.output('\x1b[?1h\r\napplication-ready')
  await screen.getByText('application-ready', { exact: true }).first().waitFor()
  for (const arrow of arrows) await press(arrow)
  await press('Ctrl')
  await press('左方向键')
  await press('右方向键')
  await frameCheck(client, ['\x1bOA', '\x1bOB', '\x1bOD', '\x1bOC', '\x1b[1;5D', '\x1bOC'])

  await press('Ctrl')
  await press('Ctrl')
  await nativeText(client, 'z', iphone)
  await press('Ctrl')
  await textarea.evaluate((element) => {
    const clipboardData = new DataTransfer()
    clipboardData.setData('text/plain', 'v')
    const event = new ClipboardEvent('paste', { bubbles: true, cancelable: true })
    Object.defineProperty(event, 'clipboardData', { value: clipboardData })
    element.dispatchEvent(event)
  })
  await frameCheck(client, ['z', 'v'])
  assert.equal(await ctrl.getAttribute('aria-pressed'), 'false')

  await page.evaluate(() => window.testKeyboard(undefined))
  await settle(page)
  await measure(client)
  assert.deepEqual(client.dimensions.at(-1), initial)

  await page.setViewportSize({ width: 320, height: 640 })
  await settle(page)
  await measure(client)
  await capture(client, name + '-320px')
  assert.deepEqual(client.errors, [])
  await page.close()
}

const browsers = []
try {
  const webkitBrowser = await webkit.launch()
  const chromiumBrowser = await chromium.launch()
  browsers.push(webkitBrowser, chromiumBrowser)
  await verifyMobile(webkitBrowser, true)
  await verifyMobile(chromiumBrowser, false)
  const desktop = await openTerminal(chromiumBrowser, { viewport: { width: 1280, height: 800 } })
  assert.equal(await desktop.keys.count(), 0)
  await desktop.screen.click()
  await desktop.textarea.press('Control+c')
  await desktop.textarea.press('ArrowRight')
  await frameCheck(desktop, ['\x03', '\x1b[C'])
  await desktop.page.close()
  console.log('Passed workspace mobile touch, viewport open/close, 320px, control and CSI/SS3 keys')
} finally {
  await Promise.all(browsers.map((browser) => browser.close()))
}
