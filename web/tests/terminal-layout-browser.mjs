// Run against the production web build with an isolated workspace WebSocket.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const { firefox, chromium, webkit } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const dist = process.env.OPSCAIRN_TERMINAL_TEST_DIST ?? fileURLToPath(new URL('../dist', import.meta.url))
const screenshotDir = process.env.OPSCAIRN_TERMINAL_TEST_SCREENSHOTS
const origin = 'http://terminal.test'
const windowsAgent = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:153.0) Gecko/20100101 Firefox/153.0'
const iphoneAgent = 'Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 Safari/604.1'
const androidAgent = 'Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/151.0.0.0 Mobile Safari/537.36'
const fixtures = {
  '/api/auth/me': { id: '1', username: 'tester', role: 'admin', enabled: true, locale: 'zh-CN' },
  '/api/account/appearance': { version: '0', media: {} },
  '/api/settings/watermark': { value: { enabled: false } },
  '/api/hosts': [
    { host_id: '1', name: 'Terminal layout fixture', group_id: '1', agent_id: 'test-agent', online: true, can_agent_terminal: true },
    { host_id: '3', name: 'Edge', group_id: '2', agent_id: 'edge', online: true, can_agent_terminal: true },
    { host_id: '2', name: 'Auxiliary', group_id: '1', agent_id: 'aux', online: true, can_agent_terminal: true },
  ],
  '/api/asset-groups': [{ id: '1', name: 'North' }, { id: '2', name: 'South' }],
  '/api/databases': [
    { id: '1', name: 'Reports', engine: 'postgres' },
    { id: '2', name: 'Catalog', engine: 'mysql' },
  ],
}

async function openTerminal(browser, { platform, history = false, ...options }) {
  const page = await browser.newPage(options)
  const resizes = []
  const opens = []
  const errors = []
  let fontSize = 13
  page.on('pageerror', (error) => errors.push(String(error)))
  await page.addInitScript((platform) => {
    Object.defineProperty(navigator, 'platform', { value: platform })
  }, platform)
  await page.routeWebSocket('**/*', (socket) => {
    const url = new URL(socket.url())
    if (url.host !== new URL(origin).host || url.pathname !== '/api/ws/terminal' ||
      url.searchParams.get('agent') !== 'test-agent') return socket.close()
    opens.push({ rows: Number(url.searchParams.get('rows')), cols: Number(url.searchParams.get('cols')) })
    socket.onMessage((message) => {
      if (typeof message !== 'string') return
      const control = JSON.parse(message)
      if (control.type !== 'resize') return
      const { rows, cols } = control
      resizes.push({ rows, cols })
      socket.send(Buffer.from('\x1b[2J\x1b[' + rows + ';1Hlast-row ' + cols + 'x' + rows))
    })
    socket.send(JSON.stringify({ type: 'latency_ready' }))
    if (history) {
      const output = Array.from({ length: 200 }, (_, index) => 'fixture history ' + (index + 1)).join('\r\n')
      socket.send(Buffer.from(output + '\r\n'))
    }
  })
  await page.route('**/*', (route) => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) return route.abort()
    if (url.pathname === '/api/account/preferences') {
      return route.fulfill({ json: {
        terminal_font_size: fontSize, terminal_font_family: 'hack', version: String(fontSize),
      } })
    }
    if (url.pathname.endsWith('/ssh-connections')) return route.fulfill({ json: { enabled: false, connections: [] } })
    if (Object.hasOwn(fixtures, url.pathname)) return route.fulfill({ json: fixtures[url.pathname] })
    if (url.pathname.startsWith('/assets/')) return route.fulfill({ path: join(dist, url.pathname) })
    if (url.pathname === '/workspace/1') return route.fulfill({ path: join(dist, 'index.html') })
    return route.fulfill({ status: 404, json: {} })
  })
  await page.goto(origin + '/workspace/1')
  const surface = page.getByTestId('session-terminal').filter({ visible: true })
  await surface.getByText(/last-row/).first().waitFor()
  return {
    page, surface, opens, resizes, errors,
    async changeFont(size) {
      fontSize = size
      await page.evaluate(() => {
        const channel = new BroadcastChannel('opscairn-appearance')
        channel.postMessage('preferences-changed')
        channel.close()
      })
    },
  }
}

async function verifyTextSave({ page }) {
  const writes = []
  await page.route('**/api/hosts/1/files**', route => {
    const request = route.request()
    const file = { name: 'draft.txt', directory: false, symlink: false, size: '0', modified: '2026-01-01T00:00:00Z', mode: '0644' }
    if (!new URL(request.url()).pathname.endsWith('/text')) return route.fulfill({ json: { path: '/etc', entries: [file] } })
    const original = { path: '/etc/draft.txt', content: '', version: 'v1', size: '0' }
    if (request.method() === 'GET') return route.fulfill({ json: original })
    writes.push([request.headers()['if-match'], request.postData()])
    if (writes.length === 1) return route.fulfill({ status: 503, json: { code: 'agent_updating' } })
    if (writes.length === 2) return route.fulfill({ json: { ...original, content: request.postData(), version: 'v2', size: '5' } })
    return route.fulfill({ status: 400, json: { code: 'outcome_unknown' } })
  })
  await page.getByRole('button', { name: '文件', exact: true }).click()
  await page.getByRole('button', { name: '更多操作：draft.txt' }).click()
  await page.getByText('编辑文本', { exact: true }).click()
  const dialog = page.getByRole('dialog').filter({ hasText: '/etc/draft.txt' })
  const editor = dialog.locator('.monaco-editor').first()
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  await editor.click()
  await page.keyboard.insertText('draft')
  await save.click()
  await dialog.getByText('Agent 正在升级').waitFor()
  assert.ok(await save.isEnabled())
  await save.click()
  await dialog.getByText('已保存', { exact: true }).waitFor()
  assert.deepEqual(writes, [['v1', 'draft'], ['v1', 'draft']])
  await editor.click()
  await page.keyboard.insertText('X')
  await save.click()
  await dialog.getByText('保存失败', { exact: true }).waitFor()
  await dialog.getByText(/请先复制草稿/).waitFor()
  assert.ok(await save.isDisabled())
  await editor.click()
  await page.keyboard.press('ControlOrMeta+s')
  assert.equal(writes.length, 3)
  assert.equal(writes[2][0], 'v2')
  assert.equal(await editor.locator('.view-lines').textContent(), writes[2][1])
}

async function verifyResourceOrder({ page, surface, opens }) {
  const hosts = page.locator('.host-label')
  const databases = page.locator('.database-rows .connection-name')
  assert.deepEqual(await hosts.allTextContents(), ['Terminal layout fixture', 'Auxiliary', 'Edge'])
  assert.deepEqual(await databases.allTextContents(), ['Reports', 'Catalog'])
  const terminal = await surface.elementHandle()
  await page.evaluate(() => {
    const channel = new BroadcastChannel('opscairn:asset-order')
    channel.postMessage({ accountId: '1', kind: 'hosts', ids: ['3', '2', '1'] })
    channel.postMessage({ accountId: '2', kind: 'hosts', ids: ['1', '2', '3'] })
    channel.postMessage({ accountId: '1', kind: 'databases', ids: ['2', '1'] })
    channel.close()
  })
  await databases.first().filter({ hasText: 'Catalog' }).waitFor()
  assert.deepEqual(await databases.allTextContents(), ['Catalog', 'Reports'])
  assert.deepEqual(await hosts.allTextContents(), ['Auxiliary', 'Terminal layout fixture', 'Edge'],
    'apply the current account order within existing groups')
  assert.ok(await terminal.evaluate(node => node.isConnected), 'reordering resources keeps the terminal mounted')
  assert.equal(opens.length, 1)
}

async function measure({ page, surface }) {
  // Allow the ResizeObserver, browser animation frame, and xterm render to run.
  await page.evaluate(() => new Promise((done) => {
    requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(done)))
  }))
  return surface.evaluate((surface) => {
    const terminal = surface.querySelector('.xterm')
    const parent = terminal.parentElement
    const screen = terminal.querySelector('.xterm-screen')
    const rows = screen.querySelectorAll('.xterm-rows > div')
    const first = rows[0]
    const last = rows[rows.length - 1]
    const surfaceRect = surface.getBoundingClientRect()
    const parentRect = parent.getBoundingClientRect()
    const rail = terminal.querySelector('.scrollbar.vertical')
    const keys = surface.closest('.session').querySelector('.terminal-keys')
    return {
      rows: rows.length,
      rowHeight: first.getBoundingClientRect().height,
      cellHeight: parseFloat(screen.style.height) / rows.length,
      fontSize: parseFloat(getComputedStyle(first).fontSize),
      surfaceHeight: surfaceRect.height,
      surfaceWidth: surfaceRect.width,
      fitHeight: parseFloat(getComputedStyle(parent).height),
      fitWidth: parseFloat(getComputedStyle(parent).width),
      screenWidth: parseFloat(screen.style.width),
      railWidth: rail.getBoundingClientRect().width,
      topGap: parentRect.top - surfaceRect.top,
      gap: surfaceRect.bottom - parentRect.bottom,
      naturalGap: parentRect.bottom - last.getBoundingClientRect().bottom,
      lastBottom: last.getBoundingClientRect().bottom,
      fitBottom: parentRect.bottom,
      lastOutput: last.textContent.trimEnd(),
      keysGap: keys ? keys.getBoundingClientRect().top - surfaceRect.bottom : null,
    }
  })
}

function assertFit(client, geometry) {
  const { rows, cols } = client.resizes.at(-1)
  assert.equal(geometry.fitWidth, geometry.surfaceWidth, 'FitAddon keeps its existing width')
  assert.equal(geometry.topGap, 8, 'the regular top inset remains in place')
  assert.ok(Math.abs(geometry.gap - geometry.rowHeight / 2) < 0.04, 'the entire bottom reserve is half the actual row')
  const expectedRows = Math.floor(Math.floor(geometry.fitHeight) / geometry.cellHeight + 1e-7)
  const availableWidth = Math.floor(geometry.fitWidth) - geometry.railWidth
  const cellWidth = geometry.screenWidth / cols
  assert.equal(rows, expectedRows, 'PTY resize uses the reduced viewport height')
  assert.equal(geometry.rows, rows, 'rendered rows agree with the PTY resize')
  assert.ok(availableWidth - geometry.screenWidth >= -1 && availableWidth - geometry.screenWidth < cellWidth + 1,
    'the reported columns fill the usable width to within one rendered cell')
  assert.equal(geometry.lastOutput, 'last-row ' + cols + 'x' + rows)
  assert.ok(geometry.lastBottom <= geometry.fitBottom + 0.1, 'bottom prompt fits inside the measured viewport')
  assert.ok(geometry.naturalGap < geometry.rowHeight + 0.1, 'only the remainder of a single row stays unused')
}

async function capture(client, name) {
  if (!screenshotDir) return
  await mkdir(screenshotDir, { recursive: true })
  await client.page.screenshot({ path: join(screenshotDir, name + '-full.png'), fullPage: true })
  const box = await client.surface.boundingBox()
  await client.page.screenshot({
    path: join(screenshotDir, name + '-bottom.png'),
    clip: { x: Math.ceil(box.x), y: Math.floor(box.y + box.height - 110), width: Math.floor(box.width), height: 109 },
  })
}

async function captureScrollbar(client, thumb, name) {
  if (!screenshotDir) return
  await mkdir(screenshotDir, { recursive: true })
  await client.page.screenshot({ path: join(screenshotDir, 'scrollbar-' + name + '-full.png'), fullPage: true })
  const box = await thumb.boundingBox()
  const top = Math.max(0, Math.floor(box.y) - 18)
  await client.page.screenshot({
    path: join(screenshotDir, 'scrollbar-' + name + '.png'),
    clip: {
      x: Math.floor(box.x) - 58, y: top, width: 72,
      height: Math.min(client.page.viewportSize().height - top, Math.ceil(box.height) + 36),
    },
  })
}

async function assertThumb(thumb, active) {
  const style = await thumb.evaluate((element, active) => {
    const reference = document.createElement('div')
    reference.style.backgroundColor = active ? 'var(--oc-scrollbar-hover)' : 'var(--oc-scrollbar-thumb)'
    element.append(reference)
    const color = getComputedStyle(reference).backgroundColor
    reference.remove()
    const thumbStyle = getComputedStyle(element, '::before')
    return {
      color, actualColor: thumbStyle.backgroundColor, radius: thumbStyle.borderRadius,
      underlyingColor: getComputedStyle(element).backgroundColor,
      visibleWidth: thumbStyle.width, hitWidth: element.getBoundingClientRect().width,
    }
  }, active)
  assert.equal(style.actualColor, style.color, 'xterm thumb uses the workspace scrollbar color')
  assert.equal(style.radius, '99px')
  assert.equal(style.visibleWidth, active ? '6px' : '4px')
  assert.equal(style.underlyingColor, 'rgba(0, 0, 0, 0)', 'the hit target has no second background')
  assert.equal(style.hitWidth, 14, 'the original hit target spans the full rail')
}

async function verifyScrollbar(browser, viewport) {
  const useWindowsFirefox = browser.browserType().name() === 'firefox'
  const client = await openTerminal(browser, {
    platform: 'Win32', userAgent: useWindowsFirefox ? windowsAgent : undefined, viewport, history: true,
  })
  const { page, surface } = client
  const rail = surface.locator('.xterm-scrollable-element > .scrollbar.vertical')
  const thumb = rail.locator('.slider')
  const railBox = await rail.boundingBox()
  assert.equal(railBox.width, 14, 'xterm retains the original rail')
  const initialResize = client.resizes.at(-1)
  const resizeCount = client.resizes.length
  const latest = surface.getByText(/last-row/).first()
  await latest.waitFor()

  await surface.locator('.xterm-screen').hover()
  if (useWindowsFirefox) await captureScrollbar(client, thumb, 'idle')
  await assertThumb(thumb, false)
  await page.mouse.wheel(0, -400)
  await latest.waitFor({ state: 'detached' })
  await surface.getByText(/fixture history/).first().waitFor()
  await thumb.hover()
  await assertThumb(thumb, true)
  if (useWindowsFirefox) await captureScrollbar(client, thumb, 'hover')

  const thumbBox = await thumb.boundingBox()
  await page.mouse.move(thumbBox.x + thumbBox.width / 2, thumbBox.y + thumbBox.height / 2)
  await page.mouse.down()
  await page.mouse.move(thumbBox.x + thumbBox.width / 2, railBox.y + 1, { steps: 9 })
  assert.ok(await thumb.evaluate((element) => element.classList.contains('active')))
  await assertThumb(thumb, true)
  const oldest = surface.getByText('fixture history 1', { exact: true }).first()
  await oldest.waitFor()
  if (useWindowsFirefox) await captureScrollbar(client, thumb, 'drag')
  await page.mouse.up()
  assert.equal(await thumb.evaluate((element) => element.classList.contains('active')), false)
  await surface.locator('.xterm-screen').hover()
  await page.mouse.wheel(0, 400)
  await oldest.waitFor({ state: 'detached' })
  const scrolledThumb = await thumb.boundingBox()
  const dragX = scrolledThumb.x + scrolledThumb.width / 2
  await page.mouse.move(dragX, scrolledThumb.y + scrolledThumb.height / 2)
  await page.mouse.down()
  await page.mouse.move(dragX, railBox.y + railBox.height - 1, { steps: 9 })
  await page.mouse.up()
  await latest.waitFor()
  assert.equal(client.resizes.length, resizeCount)
  assert.deepEqual(client.resizes.at(-1), initialResize, 'wheel and drag preserve PTY geometry')
  assert.deepEqual(client.errors, [])
  await page.close()
}

const browsers = []
try {
  const firefoxBrowser = await firefox.launch()
  browsers.push(firefoxBrowser)
  const large = { width: 1440, height: 884 }
  const restored = { width: 1130, height: 720 }
  const windows = await openTerminal(firefoxBrowser, { platform: 'Win32', userAgent: windowsAgent, viewport: large })
  const maximized = await measure(windows)
  await capture(windows, 'maximized')
  assertFit(windows, maximized)
  const full = windows.resizes.at(-1)
  assert.deepEqual(windows.opens, [full], 'initial PTY dimensions already account for the bottom gap')
  await verifyResourceOrder(windows)

  // Hold the real row height constant and pick a height within the old 61/59-row interval.
  const heightAt61 = Math.ceil(large.height - maximized.surfaceHeight + maximized.cellHeight * 61 + 4)
  await windows.page.setViewportSize({ width: large.width, height: heightAt61 })
  const recovered = await measure(windows)
  assertFit(windows, recovered)
  assert.equal(Math.floor(recovered.surfaceHeight / recovered.cellHeight), 61, 'legacy fit reported 61 rows')
  assert.equal(Math.floor((recovered.fitHeight - 8) / recovered.cellHeight), 59, 'stacked padding allowed only 59 rows')
  assert.equal(recovered.rows, 60, 'half-row reserve allows 60 fully visible rows')
  assert.equal(windows.resizes.at(-1).cols, full.cols, 'the 61/59-row comparison preserves columns')
  await capture(windows, 'recovered-60-rows')

  await windows.page.setViewportSize(restored)
  const smaller = await measure(windows)
  assertFit(windows, smaller)
  const reduced = windows.resizes.at(-1)
  assert.ok(reduced.rows < full.rows && reduced.cols < full.cols, 'restoring a smaller window reduces both dimensions')
  await capture(windows, 'restored')

  const otherHeight = Math.ceil(restored.height - smaller.fitHeight + smaller.cellHeight * smaller.rows)
  const edge = []
  const edgeWidths = []
  for (const height of [otherHeight - 1, otherHeight, otherHeight + 1]) {
    await windows.page.setViewportSize({ width: restored.width, height })
    const geometry = await measure(windows)
    assertFit(windows, geometry)
    edge.push(geometry.rows)
    edgeWidths.push(windows.resizes.at(-1).cols)
  }
  assert.ok(edge[2] - edge[0] === 1, 'crossing a one-pixel row boundary changes exactly one row')
  assert.deepEqual(edgeWidths, [reduced.cols, reduced.cols, reduced.cols], 'height-only changes preserve columns')

  await windows.page.setViewportSize(large)
  assertFit(windows, await measure(windows))
  assert.deepEqual(windows.resizes.at(-1), full, 'maximizing again restores the original PTY size')
  await windows.changeFont(23)
  await windows.page.waitForFunction(() => {
    const row = document.querySelector('.xterm-rows > div')
    return row && parseFloat(getComputedStyle(row).fontSize) === 23
  })
  const largerFont = await measure(windows)
  assertFit(windows, largerFont)
  assert.ok(largerFont.rowHeight > maximized.rowHeight && largerFont.gap > maximized.gap)
  assert.ok(windows.resizes.at(-1).cols < full.cols && largerFont.rows < full.rows)
  assert.equal(windows.opens.length, 1, 'font changes preserve the existing connection')
  const resizeCount = windows.resizes.length
  await windows.page.waitForTimeout(190)
  assert.equal(windows.resizes.length, resizeCount, 'a stable viewport does not resend resize frames')
  assert.deepEqual(windows.errors, [])
  await capture(windows, 'larger-font')
  await windows.page.close()

  const scaled = await openTerminal(firefoxBrowser, {
    platform: 'Win32', userAgent: windowsAgent, viewport: restored, deviceScaleFactor: 1.25,
  })
  assert.equal(await scaled.page.evaluate(() => devicePixelRatio), 1.25)
  assertFit(scaled, await measure(scaled))
  await scaled.page.setViewportSize(large)
  assertFit(scaled, await measure(scaled))
  assert.deepEqual(scaled.errors, [])
  await scaled.page.close()

  const chromiumBrowser = await chromium.launch()
  const webkitBrowser = await webkit.launch()
  browsers.push(chromiumBrowser, webkitBrowser)
  for (const [name, browser, options] of [
    ['firefox-desktop', firefoxBrowser, { platform: 'MacIntel', viewport: large }],
    ['chromium-desktop', chromiumBrowser, { platform: 'Win32', viewport: large }],
    ['webkit-desktop', webkitBrowser, { platform: 'MacIntel', viewport: large }],
    ['firefox-compact', firefoxBrowser, {
      platform: 'Linux armv8l', viewport: { width: 360, height: 844 }, hasTouch: true,
      userAgent: 'Mozilla/5.0 (Android 16; Mobile; rv:159.0) Gecko/159.0 Firefox/159.0',
    }],
    ['chromium-mobile', chromiumBrowser, {
      platform: 'Linux armv8l', viewport: { width: 360, height: 844 }, isMobile: true, hasTouch: true,
      userAgent: androidAgent,
    }],
    ['webkit-mobile', webkitBrowser, {
      platform: 'iPhone', viewport: { width: 402, height: 874 }, isMobile: true, hasTouch: true,
      userAgent: iphoneAgent,
    }],
  ]) {
    const client = await openTerminal(browser, options)
    const geometry = await measure(client)
    assertFit(client, geometry)
    const initial = client.resizes.at(-1)
    assert.deepEqual(client.opens, [initial], 'opening the PTY uses the fitted size')
    assert.equal(geometry.keysGap, options.viewport.width <= 900 ? 0 : null, 'the mobile key tray has its own space')
    await client.changeFont(23)
    await client.page.waitForFunction(() => {
      const row = document.querySelector('.xterm-rows > div')
      return row && parseFloat(getComputedStyle(row).fontSize) === 23
    })
    const enlarged = await measure(client)
    assertFit(client, enlarged)
    assert.ok(enlarged.gap > geometry.gap, 'the reserve grows with the actual row height')
    assert.ok(enlarged.rows < initial.rows && client.resizes.at(-1).cols < initial.cols)
    assert.deepEqual(client.opens, [initial], 'font changes resize the existing PTY')
    assert.deepEqual(client.errors, [])
    await capture(client, name)
    if (name === 'chromium-desktop') await verifyTextSave(client)
    await client.page.close()
  }
  await verifyScrollbar(firefoxBrowser, large)
  await verifyScrollbar(chromiumBrowser, large)
  console.log('Passed workspace bottom clearance, PTY dimensions, runtime fonts and xterm scrollbar states and history')
} finally {
  await Promise.all(browsers.map((browser) => browser.close()))
}
