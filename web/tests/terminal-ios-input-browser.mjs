// Run after pnpm run build. HTTP and WebSocket traffic stays inside Playwright.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const playwright = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const engine = process.env.OPSCAIRN_TERMINAL_TEST_BROWSER ?? 'chromium'
const dist = resolve(process.env.OPSCAIRN_TERMINAL_TEST_DIST ?? fileURLToPath(new URL('../dist', import.meta.url)))
const origin = 'http://terminal.test'
const printable = 'qwertyuiopasdfghjklzxcvbnm'
const host = { host_id: '1', name: 'Terminal input fixture', agent_id: 'test-agent', online: true, can_agent_terminal: true }
const fixtures = {
  '/api/auth/me': { id: '1', username: 'tester', role: 'admin', enabled: true },
  '/api/account/appearance': { version: '0', media: {} },
  '/api/settings/watermark': { value: { enabled: false } },
  '/api/hosts': [host],
  '/api/hosts/1/ssh-connections': { enabled: false, connections: [] },
  '/api/asset-groups': [],
  '/api/databases': [],
}
const browser = await playwright[engine].launch({
  executablePath: engine === 'chromium' ? process.env.OPSCAIRN_CHROMIUM : undefined,
})

async function openTerminal(options = {}) {
  const page = await browser.newPage(options)
  const frames = []
  await page.routeWebSocket('**/*', (socket) => {
    const url = new URL(socket.url())
    if (url.host !== new URL(origin).host || url.pathname !== '/api/ws/terminal' ||
      url.searchParams.get('agent') !== host.agent_id) {
      return socket.close()
    }
    socket.send(Buffer.from('input-test> '))
    socket.onMessage((message) => {
      if (typeof message === 'string') return
      frames.push(message.toString())
      socket.send(message)
    })
  })
  await page.route('**/*', (route) => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) return route.abort()
    if (Object.hasOwn(fixtures, url.pathname)) return route.fulfill({ json: fixtures[url.pathname] })
    if (url.pathname.startsWith('/assets/')) return route.fulfill({ path: join(dist, url.pathname) })
    if (url.pathname === '/workspace/1') return route.fulfill({ path: join(dist, 'index.html') })
    return route.fulfill({ status: 404, json: {} })
  })
  await page.goto(`${origin}/workspace/1`)
  const terminal = page.locator('.xterm:visible')
  await terminal.locator('.xterm-rows').getByText('input-test>', { exact: false }).first().waitFor()
  const textarea = terminal.locator('textarea')
  await terminal.locator('.xterm-screen').click()
  assert.equal(await textarea.evaluate((input) => input === document.activeElement), true, 'terminal has focus')
  return { page, terminal, textarea, frames }
}

async function type229(textarea, text, staggered = false) {
  await textarea.evaluate(async (input, { text, staggered }) => {
    const nextTask = () => new Promise((done) => setTimeout(done, 12))
    for (const key of text) {
      const init = { key, bubbles: true, cancelable: true, composed: true }
      const down = new KeyboardEvent('keydown', init)
      Object.defineProperty(down, 'keyCode', { value: 229 })
      input.dispatchEvent(down)
      if (down.defaultPrevented) throw new Error('native text insertion was canceled')
      // Four updates happen before xterm's timer, reflecting the mixed timings in the device trace.
      if (staggered && !'werg'.includes(key)) await nextTask()
      const edit = { data: key, inputType: 'insertText', bubbles: true, composed: true }
      if (!input.dispatchEvent(new InputEvent('beforeinput', { ...edit, cancelable: true }))) {
        throw new Error('native beforeinput was canceled')
      }
      input.value += key
      input.dispatchEvent(new InputEvent('input', edit))
      if (staggered) await nextTask()
      input.dispatchEvent(new KeyboardEvent('keyup', init))
    }
  }, { text, staggered })
}

async function composeChinese(textarea, composingKeydown) {
  await textarea.evaluate((input, composingKeydown) => {
    const init = { bubbles: true, cancelable: true, composed: true }
    const keydown = (key, isComposing = false) => {
      const event = new KeyboardEvent('keydown', { ...init, key, isComposing })
      Object.defineProperty(event, 'keyCode', { value: 229 })
      input.dispatchEvent(event)
    }
    const prefix = input.value
    keydown('n')
    input.dispatchEvent(new CompositionEvent('compositionstart', init))
    if (composingKeydown) keydown('i', true)
    input.dispatchEvent(new CompositionEvent('compositionupdate', { ...init, data: 'ni' }))
    input.value = prefix + 'ni'
    input.dispatchEvent(new InputEvent('input', { ...init, data: 'ni', inputType: 'insertCompositionText', isComposing: true }))
    if (composingKeydown) input.dispatchEvent(new KeyboardEvent('keyup', { ...init, key: 'i' }))
    input.dispatchEvent(new CompositionEvent('compositionend', { ...init, data: '你' }))
    input.value = prefix + '你'
    input.dispatchEvent(new InputEvent('input', { ...init, data: '你', inputType: 'insertText' }))
    input.dispatchEvent(new KeyboardEvent('keyup', { ...init, key: 'n' }))
  }, composingKeydown)
}

async function settle(page) {
  // Let xterm's composition timers and WebSocket delivery finish before checking for duplicates.
  await page.evaluate(() => new Promise((done) => setTimeout(done, 50)))
}

try {
  const iphone = await openTerminal({
    userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Mobile/15E148 Safari/604.1',
    viewport: { width: 402, height: 874 },
    ...(engine === 'firefox' ? {} : { isMobile: true }),
    hasTouch: true,
  })
  await type229(iphone.textarea, printable, true)
  await settle(iphone.page)
  assert.deepEqual(iphone.frames, [...printable], 'one WebSocket frame per printable key')
  await iphone.terminal.locator('.xterm-rows').getByText(printable, { exact: false }).first().waitFor()
  const screenshotDir = process.env.OPSCAIRN_TERMINAL_TEST_SCREENSHOTS
  if (screenshotDir) {
    await mkdir(screenshotDir, { recursive: true })
    await iphone.page.screenshot({ path: join(screenshotDir, 'workspace.png'), fullPage: true })
    await iphone.terminal.screenshot({ path: join(screenshotDir, 'terminal.png'), scale: 'css' })
  }

  for (const composingKeydown of [false, true]) {
    iphone.frames.length = 0
    await composeChinese(iphone.textarea, composingKeydown)
    await settle(iphone.page)
    await type229(iphone.textarea, 'fast burst')
    await settle(iphone.page)
    assert.deepEqual(iphone.frames, ['你', ...'fast burst'], 'composition commits once and fast typing resumes')
  }

  iphone.frames.length = 0
  await iphone.textarea.press('Backspace')
  await iphone.textarea.press('Enter')
  await iphone.textarea.evaluate((input) => {
    const clipboardData = new DataTransfer()
    clipboardData.setData('text/plain', 'paste fixture')
    const paste = new ClipboardEvent('paste', { bubbles: true, cancelable: true })
    Object.defineProperty(paste, 'clipboardData', { value: clipboardData })
    input.dispatchEvent(paste)
  })
  await settle(iphone.page)
  assert.deepEqual(iphone.frames, ['\x7f', '\r', 'paste fixture'], 'editing keys and paste use xterm')
  await iphone.page.close()

  const android = {
    userAgent: 'Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Mobile Safari/537.36',
    viewport: { width: 412, height: 880 },
    isMobile: true,
    hasTouch: true,
  }
  const otherClients = engine === 'chromium' ? [['desktop', {}], ['Android', android]] : [['desktop', {}]]
  for (const [name, options] of otherClients) {
    const client = await openTerminal(options)
    await type229(client.textarea, printable, true)
    await settle(client.page)
    assert.deepEqual(client.frames, [...'werg'], `the iOS workaround does not apply on ${name}`)
    client.frames.length = 0
    await client.textarea.press('a')
    await client.textarea.press('Backspace')
    await client.textarea.press('Enter')
    await settle(client.page)
    assert.deepEqual(client.frames, ['a', '\x7f', '\r'], `${name} keyboard uses xterm`)
    await client.page.close()
  }
  console.log(`Passed on ${engine}: iOS printable 229, Chinese composition, editing keys, paste and ${otherClients.map(([name]) => name).join('/')} keyboard routing`)
} finally {
  await browser.close()
}
