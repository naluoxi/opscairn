// Run after pnpm run build. Use Firefox's isolated headless clipboard.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const { firefox } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const dist = process.env.OPSCAIRN_TERMINAL_TEST_DIST ?? fileURLToPath(new URL('../dist', import.meta.url))
const origin = 'http://terminal.test'
const fixtures = {
  '/api/auth/me': { id: '1', username: 'tester', role: 'admin', enabled: true },
  '/api/account/appearance': { version: '0', media: {} },
  '/api/settings/watermark': { value: { enabled: false } },
  '/api/hosts': [{
    host_id: '1', name: 'Terminal clipboard fixture', agent_id: 'test-agent', online: true, can_agent_terminal: true,
  }],
  '/api/hosts/1/ssh-connections': { enabled: false, connections: [] },
  '/api/asset-groups': [],
  '/api/databases': [],
}

const browser = await firefox.launch({ headless: true })

async function openTerminal(platform, selection, bracketedPaste = true) {
  const page = await browser.newPage({ viewport: { width: 1080, height: 640 } })
  const frames = []
  await page.addInitScript((platform) => {
    Object.defineProperty(navigator, 'platform', { value: platform })
  }, platform)
  await page.routeWebSocket('**/*', (socket) => {
    const url = new URL(socket.url())
    if (url.host !== new URL(origin).host || url.pathname !== '/api/ws/terminal' ||
      url.searchParams.get('agent') !== 'test-agent') return socket.close()
    const pasteMode = bracketedPaste ? '\x1b[?2004h' : '\x1b[?2004l'
    const modeReport = `\x1b[?2004;${bracketedPaste ? 1 : 2}$y`
    socket.onMessage((message) => {
      if (typeof message === 'string') return
      const input = message.toString()
      if (input === modeReport) {
        socket.send(Buffer.from(selection + '\r\nclipboard-test> '))
      } else {
        frames.push(input)
      }
    })
    // Full-screen editors query terminal modes before drawing their next screen.
    socket.send(Buffer.from(pasteMode + '\x1b[?2004$p'))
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
  const terminal = page.locator('.xterm:visible')
  await terminal.locator('.xterm-rows').getByText('clipboard-test>', { exact: false }).first().waitFor()
  const textarea = terminal.locator('textarea')
  await terminal.locator('.xterm-screen').click()
  assert.ok(await textarea.evaluate((element) => element === document.activeElement))
  return { page, terminal, textarea, frames, selection }
}

async function selectFixture({ page, terminal, textarea, selection }) {
  const row = terminal.locator('.xterm-rows').getByText(selection, { exact: true }).first()
  const { x, y } = await row.evaluate((element) => {
    const range = document.createRange()
    range.selectNodeContents(element)
    const rect = range.getBoundingClientRect()
    return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 }
  })
  await page.mouse.dblclick(x, y)
  await terminal.locator('.xterm-selection > div').first().waitFor({ state: 'attached' })
  assert.ok(await textarea.evaluate((element) => element === document.activeElement))
}

async function observePaste(textarea) {
  await textarea.evaluate((element) => {
    element.addEventListener('keydown', (event) => {
      if (event.ctrlKey && event.code === 'KeyV') {
        window.terminalTestPaste?.ctrlV.push(!event.defaultPrevented)
      }
    })
    element.addEventListener('paste', (event) => {
      window.terminalTestPaste?.events.push({
        trusted: event.isTrusted,
        text: event.clipboardData?.getData('text/plain'),
      })
    })
  })
}

const nativeModifier = process.platform === 'darwin' ? 'Meta' : 'Control'

async function seedClipboard(page, text) {
  const source = page.locator('#terminal-test-clipboard')
  await page.evaluate((text) => {
    const field = document.createElement('textarea')
    field.id = 'terminal-test-clipboard'
    field.value = 'Clipboard test source'
    field.style.position = 'fixed'
    document.body.append(field)
    field.addEventListener('copy', (event) => {
      event.clipboardData.setData('text/plain', text)
      event.preventDefault()
    }, { once: true })
    field.focus()
    field.select()
  }, text)
  await source.press(nativeModifier + '+c')
  await source.evaluate((element) => element.remove())
}

async function pasteFromWindowsShortcut({ textarea }) {
  await textarea.evaluate(() => { window.terminalTestPaste = { ctrlV: [], events: [] } })
  await textarea.press('Control+v')
  // The Mac host uses Command for native paste. Linux and Windows use the Ctrl+V above.
  if (process.platform === 'darwin') await textarea.press('Meta+v')
  const { ctrlV, events } = await textarea.evaluate(() => window.terminalTestPaste)
  assert.deepEqual(ctrlV, [true], 'Ctrl+V leaves the browser default enabled')
  assert.equal(events.length, 1, 'the browser emits exactly one paste event')
  assert.equal(events[0].trusted, true, 'paste comes from the browser clipboard')
  return events[0].text
}

async function settle(page) {
  await page.evaluate(() => new Promise((done) => setTimeout(done, 50)))
}

const bracket = (text) => '\x1b[200~' + text + '\x1b[201~'

try {
  const windows = await openTerminal('Win32', 'WindowsClipboardToken')
  await observePaste(windows.textarea)
  await selectFixture(windows)
  const screenshotDir = process.env.OPSCAIRN_TERMINAL_TEST_SCREENSHOTS
  if (screenshotDir) {
    await mkdir(screenshotDir, { recursive: true })
    await windows.page.screenshot({ path: join(screenshotDir, 'workspace.png'), fullPage: true })
    await windows.terminal.screenshot({ path: join(screenshotDir, 'terminal.png'), scale: 'css' })
  }
  windows.frames.length = 0
  await windows.textarea.press('Control+Shift+c')
  assert.equal(await pasteFromWindowsShortcut(windows), windows.selection)
  await windows.textarea.press('Backspace')
  await settle(windows.page)
  assert.deepEqual(windows.frames, [bracket(windows.selection), '\x7f'], 'copy and paste preserve Backspace')

  windows.frames.length = 0
  await selectFixture(windows)
  await windows.textarea.press('Control+c')
  await windows.textarea.press('Control+c')
  await settle(windows.page)
  assert.deepEqual(windows.frames, ['\x03', '\x03'], 'Ctrl+C sends the interrupt even with a selection')

  windows.frames.length = 0
  await windows.terminal.locator('.xterm-screen').click({ button: 'right' })
  await windows.textarea.evaluate((element) => {
    const clipboard = new DataTransfer()
    clipboard.setData('text/plain', 'first\r\nsecond\nthird')
    const event = new ClipboardEvent('paste', { bubbles: true, cancelable: true })
    Object.defineProperty(event, 'clipboardData', { value: clipboard })
    element.dispatchEvent(event)
  })
  await settle(windows.page)
  assert.deepEqual(windows.frames, [bracket('first\rsecond\rthird')], 'context-menu paste flows through xterm once')
  await windows.page.close()

  const lines = ['echo paste-alpha', 'echo paste-beta']
  for (const bracketedPaste of [false, true]) {
    const client = await openTerminal('Win32', 'MultilineClipboardToken', bracketedPaste)
    await observePaste(client.textarea)
    for (const ending of ['\n', '\r\n']) {
      await seedClipboard(client.page, lines.join(ending))
      client.frames.length = 0
      const clipboard = await pasteFromWindowsShortcut(client)
      assert.equal(clipboard, lines.join(ending), 'native paste supplies both lines and the fixture line ending')
      await settle(client.page)
      const payload = lines.join('\r')
      assert.deepEqual(client.frames, [bracketedPaste ? bracket(payload) : payload],
        'one binary frame preserves both lines and the configured paste boundaries')
    }
    await client.page.close()
  }

  const mac = await openTerminal('MacIntel', 'MacClipboardToken')
  if (process.platform === 'darwin') {
    await selectFixture(mac)
    await mac.textarea.press('Meta+c')
    await mac.textarea.press('Meta+v')
    await settle(mac.page)
    assert.deepEqual(mac.frames, [bracket(mac.selection)], 'macOS Command+C/Command+V keep their native behavior')
    mac.frames.length = 0
  }
  await mac.textarea.press('Control+v')
  await settle(mac.page)
  assert.deepEqual(mac.frames, ['\x16'], 'the Windows shortcut does not override Ctrl+V on macOS')

  console.log('Passed Firefox terminal clipboard, two-line LF/CRLF paste with and without brackets, and interrupt regressions')
} finally {
  await browser.close()
}
