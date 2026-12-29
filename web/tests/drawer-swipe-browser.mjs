import assert from 'node:assert/strict'
import { mkdir, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { setTimeout as pause } from 'node:timers/promises'
import { createServer } from 'vite'

const { chromium, webkit } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const useWebKit = process.env.OPSCAIRN_BROWSER === 'webkit'
const evidence = process.env.OPSCAIRN_DRAWER_EVIDENCE
if (evidence) await mkdir(evidence, { recursive: true })
const server = await createServer({
  optimizeDeps: { include: ['vue', 'vue-router', 'element-plus', 'axios', 'marked', 'dompurify'] },
  server: { host: '127.0.0.1', port: 0, ws: false, hmr: false },
})
const conversations = Array.from({ length: 40 }, (_, i) => ({
  id: String(i + 1), title: i === 0 ? '服务运行检查' : '检查记录 ' + (i + 1),
  title_generated: true, model_id: 'm', tool_version: 2,
  updated_at: '2026-11-24T10:00:00Z',
}))
const output = [
  ...Array.from({ length: 20 }, (_, i) => '巡检结果 ' + (i + 1) + '。服务运行正常。'),
  '```text\n' + 'service-is-running '.repeat(24) + '\n```',
  '| 服务 | 状态 | 最近检查时间 | 备注 |\n| --- | --- | --- | --- |\n| node-agent | 运行中 | 10:00 | ' + '没有观察到异常。'.repeat(12) + ' |',
  '[打开检查详情](#report)',
  ...Array.from({ length: 9 }, (_, i) => '检查完成。第 ' + (i + 1) + ' 项待人工复核。'),
].join('\n\n')
const responses = new Map([
  ['/api/auth/me', { id: '41', username: '验收账号', role: 'user', locale: 'zh-CN' }],
  ['/api/account/ai-preferences', { running_input_mode: 'steer', version: '1' }],
  ['/api/ai/models', [{ id: 'm', name: '测试模型', protocol: 'responses' }]],
  ['/api/ai/conversations', { items: conversations }],
  ['/api/ai/conversations/1/metadata', conversations[0]],
  ['/api/ai/conversations/1', [{
    id: '1', status: 'completed', input: '请检查服务状态。', output,
    reasoning_summary: '', created_at: '2026-11-24T10:00:00Z', usage: {},
  }]],
  ['/api/hosts', []],
  ['/api/alerts/events', { items: [] }],
  ['/api/alerts/active-hosts', []],
  ['/api/dashboard/traffic', { points: [], ranking: [] }],
  ['/api/dashboard/storage', { personal_space: { state: 'disabled' } }],
])
const trace = []

let browser
try {
  await server.listen()
  const origin = 'http://127.0.0.1:' + server.httpServer.address().port
  browser = useWebKit
    ? await webkit.launch({ executablePath: process.env.OPSCAIRN_WEBKIT })
    : await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true,
    ...(evidence && !useWebKit ? { recordVideo: { dir: evidence, size: { width: 390, height: 844 } } } : {}),
  })
  const page = await context.newPage()
  page.setDefaultTimeout(6000)
  const errors = []
  const serveFixture = async target => {
    target.on('pageerror', error => errors.push(error.message))
    await target.route(url => url.origin !== origin, route => route.abort())
    await target.route('**/api/**', route => {
      const path = new URL(route.request().url()).pathname
      return route.fulfill({ json: responses.get(path) ?? {} })
    })
  }
  await serveFixture(page)

  const dispatchDOM = (target, type, points, timestamp) => target.evaluate(({ type, points, timestamp }) => {
    if (type === 'touchStart' && !window.drawerTestTarget) {
      window.drawerTestTarget = document.elementFromPoint(points[0].x, points[0].y)
    }
    const touch = point => ({ identifier: point.id, clientX: point.x, clientY: point.y })
    const active = points.map(touch)
    const changed = active.length ? active : (window.drawerTestPoints ?? []).map(touch)
    const event = new Event(type.toLowerCase(), { bubbles: true, cancelable: true })
    Object.defineProperties(event, { touches: { value: active }, changedTouches: { value: changed } })
    if (timestamp !== undefined) {
      Object.defineProperty(event, 'timeStamp', { value: timestamp * 1000 - performance.timeOrigin })
    }
    window.drawerTestTarget.dispatchEvent(event)
    window.drawerTestPoints = points
    if (!active.length) window.drawerTestTarget = undefined
  }, { type, points, timestamp })
  const session = useWebKit ? undefined : await context.newCDPSession(page)
  const dispatch = (type, points, timestamp) => session
    ? session.send('Input.dispatchTouchEvent', {
        type, timestamp: timestamp ?? Date.now() / 1000,
        touchPoints: points.map(point => ({ ...point, radiusX: 1, radiusY: 1 })),
      })
    : dispatchDOM(page, type, points, timestamp)

  const gestureID = 1
  async function finger(type, x, y, timestamp) {
    if (evidence && !useWebKit) {
      await page.evaluate(({ type, x, y }) => {
        let marker = document.querySelector('.drawer-test-finger')
        if (type === 'touchEnd' || type === 'touchCancel') {
          marker?.remove()
          return
        }
        if (!marker) {
          marker = document.createElement('div')
          marker.className = 'drawer-test-finger'
          marker.setAttribute('aria-hidden', 'true')
          marker.style.cssText = 'position:fixed;z-index:3000;width:26px;height:26px;border:2px solid #fff;border-radius:50%;background:#166f8fb0;box-shadow:0 0 0 1px #166f8f;pointer-events:none;transform:translate(-50%,-50%)'
          document.body.append(marker)
        }
        marker.style.left = x + 'px'
        marker.style.top = y + 'px'
      }, { type, x, y })
    }
    await dispatch(type, x === undefined ? [] : [{ x, y, id: gestureID }], timestamp)
  }

  const history = '#ai-history-panel'
  const nav = '#app-navigation'
  const right = panel => page.locator(panel).evaluate(node => node.getBoundingClientRect().right)
  const width = panel => page.locator(panel).evaluate(node => node.getBoundingClientRect().width)
  const at = (panel, edge) => page.waitForFunction(
    ({ panel, edge }) => Math.abs(document.querySelector(panel).getBoundingClientRect().right - edge) < 2,
    { panel, edge },
  )
  const open = panel => page.locator(panel).getAttribute('aria-modal')
  const shadowAlpha = panel => page.locator(panel).evaluate(node => {
    const shadow = getComputedStyle(node).boxShadow
    return Number(shadow.match(/^rgba\(15, 23, 42, ([\d.]+)\) 8px 0px 32px/)?.[1] ?? NaN)
  })
  const focused = panel => page.waitForFunction(panel => document.activeElement.matches(panel), panel)
  const chat = page.locator('.chat-scroll')
  const historyList = page.locator(history + ' .history-list')
  const idle = () => page.waitForFunction(() => !document.querySelector('[data-dragging-drawer]'))
  const measure = async (phase, panel) => {
    const position = await right(panel)
    trace.push({ phase, position, at: await page.evaluate(() => performance.now()) })
    return position
  }
  async function drag(from, to, steps = 5, interval = 38) {
    const [x, y] = from
    for (let i = 1; i <= steps; i++) {
      if (interval) await pause(interval)
      await finger('touchMove', Math.round(x + (to[0] - x) * i / steps), Math.round(y + (to[1] - y) * i / steps))
    }
    // A final one-pixel nudge flushes Chromium's coalesced input before a hold.
    if (session && interval) await finger('touchMove', to[0] + Math.sign(to[0] - x), to[1] + Math.sign(to[1] - y))
  }
  async function swipe(from, to, wait = 110) {
    await finger('touchStart', ...from)
    await drag(from, to)
    if (wait) await pause(wait)
    await finger('touchEnd')
    await idle()
  }
  async function hold(panel, edge, phase) {
    await at(panel, edge)
    const before = await measure(phase + ' before pause', panel)
    await pause(1100)
    assert.ok(Math.abs(await measure(phase + ' after pause', panel) - before) < 1)
    assert.equal(await page.locator(panel).evaluate(node => getComputedStyle(node).transitionDuration), '0s')
    if (evidence) await page.screenshot({ path: join(evidence, phase + '-full.png') })
  }
  async function release(panel, phase, timestamp) {
    if (evidence) await page.evaluate(panel => {
      window.drawerReleaseFrames = []
      const node = document.querySelector(panel)
      const started = performance.now()
      function frame(at) {
        window.drawerReleaseFrames.push({ at: at - started, position: node.getBoundingClientRect().right })
        if (document.querySelector('[data-dragging-drawer]')) requestAnimationFrame(frame)
      }
      frame(started)
    }, panel)
    await finger('touchEnd', undefined, undefined, timestamp)
    await idle()
    if (!evidence) return
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)))
    const frames = await page.evaluate(() => window.drawerReleaseFrames)
    trace.push({ phase, frames: frames.map((frame, i) => ({
      ...frame,
      velocity: i && frame.at > frames[i - 1].at
        ? (frame.position - frames[i - 1].position) / (frame.at - frames[i - 1].at) : 0,
    })) })
  }

  await page.goto(origin + '/ai?conversation=1')
  await page.getByText('检查完成。第 9 项待人工复核。', { exact: true }).waitFor()
  await page.locator('.el-loading-mask').waitFor({ state: 'hidden' })
  const url = page.url()
  const length = await page.evaluate(() => window.history.length)
  const historyWidth = await width(history)
  const navWidth = await width(nav)
  const body = [185, 620]
  await finger('touchStart', ...body)
  await drag(body, [205, 620], 2)
  await at(history, 14)
  assert.ok(await shadowAlpha(history) < 0.025)
  await drag([205, 620], [345, 620], 8)
  await hold(history, 154, 'history-half')
  assert.equal(await open(nav), null)
  await drag([345, 620], [323, 620], 4)
  await at(history, 132)
  await release(history, 'history release after reversing')
  await at(history, historyWidth)
  assert.equal(await shadowAlpha(history), 0.12)
  await focused('#ai-history-toggle')
  assert.equal(await open(history), 'true')
  assert.equal(await open(nav), null)
  assert.ok(await chat.evaluate(node => node.inert))

  const scroll = await historyList.evaluate(node => (node.scrollTop = 230, node.scrollTop))
  assert.ok(scroll > 0)
  const listBounds = await historyList.boundingBox()
  const historyStart = [145, Math.round(listBounds.y - 5)]
  assert.equal(await page.evaluate(([x, y]) => document.elementFromPoint(x, y)?.closest('button,input') === null, historyStart), true)
  await finger('touchStart', ...historyStart)
  const navSliver = [historyStart[0] + 20, historyStart[1]]
  await drag(historyStart, navSliver, 2)
  await at(nav, 14)
  assert.ok(await shadowAlpha(nav) < 0.025)
  await drag(navSliver, [295, historyStart[1]], 8)
  await hold(nav, 144, 'navigation-half')
  await at(history, historyWidth)
  assert.equal(await open(history), 'true', 'lower drawer stays open during preview')
  await drag([295, historyStart[1]], [318, historyStart[1]], 4)
  await release(nav, 'navigation release after hold')
  await at(nav, navWidth)
  assert.equal(await shadowAlpha(nav), 0.12)
  await focused('#app-navigation .navigation-close')
  assert.equal(await open(nav), 'true')
  assert.equal(await open(history), null)
  assert.ok(await page.locator(history).evaluate(node => node.inert && !node.classList.contains('is-closed')))
  if (evidence) {
    await page.screenshot({ path: join(evidence, 'stacked-drawers-full.png') })
    await page.locator(nav).screenshot({ path: join(evidence, 'top-navigation-detail.png') })
  }

  await page.keyboard.press('Escape')
  await at(nav, 0)
  await focused('#ai-history-toggle')
  assert.equal(await open(history), 'true')
  assert.equal(await historyList.evaluate(node => node.scrollTop), scroll)
  if (evidence) await page.locator(history).screenshot({ path: join(evidence, 'restored-history-detail.png') })
  await swipe(historyStart, [251, historyStart[1]])
  await at(nav, navWidth)
  await page.getByRole('button', { name: '关闭导航遮罩' }).click({ position: { x: 365, y: 330 } })
  await at(nav, 0)
  await focused('#ai-history-toggle')
  assert.equal(await open(history), 'true')
  await swipe(historyStart, [251, historyStart[1]])
  await at(nav, navWidth)
  await swipe([230, 610], [355, 610])
  assert.equal(await open(nav), 'true')
  assert.ok(await page.locator(history).evaluate(node => node.inert))
  await swipe([230, 610], [124, 610])
  await at(nav, 0)
  await focused('#ai-history-toggle')
  assert.equal(await open(history), 'true')
  assert.equal(await historyList.evaluate(node => node.scrollTop), scroll)
  await swipe(historyStart, [40, historyStart[1]])
  await at(history, 0)
  await focused('#ai-history-toggle')

  await finger('touchStart', ...body)
  await drag(body, [240, 620])
  await hold(history, 49, 'history-below-threshold')
  await release(history, 'resting release below threshold')
  await at(history, 0)
  // Preserve a short input interval even if injected browser events take several frames.
  const flingAt = Date.now() / 1000 - 0.1
  await finger('touchStart', ...body, flingAt)
  await finger('touchMove', 229, 620, flingAt + 0.012)
  await finger('touchMove', 273, 620, flingAt + 0.024)
  await finger('touchMove', 274, 620, flingAt + 0.028)
  const flingPosition = await right(history)
  assert.ok(flingPosition >= 73 && flingPosition < historyWidth * 0.3, 'short fling stayed below the distance threshold')
  await release(history, 'short opening fling', flingAt + 0.030)
  await at(history, historyWidth)
  await page.keyboard.press('Escape')
  await at(history, 0)

  await finger('touchStart', ...body)
  await drag(body, [345, 620])
  await finger('touchCancel')
  await idle()
  await at(history, 0)
  await finger('touchStart', ...body)
  await drag(body, [305, 620])
  await dispatch('touchStart', [{ x: 305, y: 620, id: gestureID }, { x: 320, y: 180, id: gestureID + 1 }])
  await dispatch('touchEnd', [])
  await idle()
  await at(history, 0)

  await swipe([12, 620], [180, 620])
  await at(history, 0)
  await chat.evaluate(node => { node.scrollTop = 15 })
  await swipe([145, 480], [151, 265])
  await at(history, 0)
  if (!useWebKit) assert.ok(await chat.evaluate(node => node.scrollTop > 30))

  for (const locator of [chat.locator('pre'), chat.locator('.ai-markdown-table')]) {
    await locator.evaluate(node => {
      node.scrollIntoView({ block: 'center' })
      node.scrollLeft = node.scrollWidth
    })
    const before = await locator.evaluate(node => node.scrollLeft)
    assert.ok(before > 0)
    const box = await locator.boundingBox()
    const y = Math.round(box.y + box.height / 2)
    await swipe([87, y], [255, y])
    await at(history, 0)
    if (!useWebKit) assert.ok(await locator.evaluate(node => node.scrollLeft) < before)
  }
  const link = chat.getByRole('link', { name: '打开检查详情' })
  await link.evaluate(node => {
    node.dataset.drawerTestClicks = '0'
    node.addEventListener('click', () => {
      node.dataset.drawerTestClicks = String(Number(node.dataset.drawerTestClicks) + 1)
    })
    node.scrollIntoView({ block: 'center' })
  })
  const linkBox = await link.boundingBox()
  const linkY = Math.round(linkBox.y + linkBox.height / 2)
  await swipe([Math.max(25, Math.round(linkBox.x + 10)), linkY], [230, linkY])
  await at(history, historyWidth)
  assert.equal(await link.getAttribute('data-drawer-test-clicks'), '0')
  assert.equal(page.url(), url)
  await page.keyboard.press('Escape')
  await at(history, 0)
  const draft = page.getByRole('textbox', { name: '消息内容' })
  await draft.fill('保留草稿')
  const draftBox = await draft.boundingBox()
  const draftY = Math.round(draftBox.y + draftBox.height / 2)
  await swipe([90, draftY], [254, draftY])
  assert.equal(await draft.inputValue(), '保留草稿')
  await at(history, 0)
  await page.getByRole('button', { name: '打开会话列表' }).tap()
  await at(history, historyWidth)
  await page.getByRole('button', { name: '收起会话列表' }).tap()
  await at(history, 0)
  assert.equal(await draft.getAttribute('placeholder'), '输入消息')
  await page.getByRole('button', { name: '打开导航' }).tap()
  await at(nav, navWidth)
  await at(history, 0)
  await page.getByRole('button', { name: '关闭导航', exact: true }).tap()
  await at(nav, 0)
  await focused('.app-header .navigation-toggle')
  assert.equal(await draft.inputValue(), '保留草稿')

  assert.equal(page.url(), url)
  assert.equal(await page.evaluate(() => window.history.length), length)
  // Reply links open a new tab. Keep that tab on the isolated fixture as well.
  await context.route(url, route => route.fulfill({ contentType: 'text/html', body: '<div id="report"></div>' }))
  const [report] = await Promise.all([page.waitForEvent('popup'), link.tap()])
  await report.waitForURL(new URL('#report', url).href)
  await report.close()
  assert.equal(page.url(), url)
  assert.equal(await link.getAttribute('data-drawer-test-clicks'), '1')
  await at(history, 0)

  await page.goto(origin + '/dashboard')
  await page.locator('main.app-main').waitFor()
  await page.getByRole('button', { name: '打开导航' }).tap()
  await at(nav, navWidth)
  await page.getByRole('button', { name: '关闭导航', exact: true }).tap()
  await at(nav, 0)
  await swipe([160, 610], [293, 610])
  await at(nav, navWidth)
  await focused('#app-navigation .navigation-close')
  await swipe([230, 610], [124, 610])
  await at(nav, 0)
  await focused('.app-header .navigation-toggle')
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await swipe([160, 610], [293, 610])
  await at(nav, navWidth)
  await page.keyboard.press('Escape')
  await at(nav, 0)

  if (evidence) await writeFile(join(evidence, 'positions.json'), JSON.stringify(trace, null, 2))
  const video = page.video()
  await context.close()
  if (video) await video.saveAs(join(evidence, 'drawer-drag.webm'))
  console.log(useWebKit ? 'WebKit mobile touch-event fixtures passed' : 'Chromium mobile native touch fixtures passed')

  const desktop = await browser.newPage({ viewport: { width: 1260, height: 844 }, hasTouch: true })
  desktop.setDefaultTimeout(8000)
  await serveFixture(desktop)
  await desktop.goto(origin + '/ai?conversation=1')
  await desktop.getByText('检查完成。第 9 项待人工复核。', { exact: true }).waitFor()
  await desktop.locator('.el-loading-mask').waitFor({ state: 'hidden' })
  const desktopHistory = desktop.locator('.chat-history')
  await desktopHistory.waitFor({ state: 'visible' })
  assert.equal(await desktop.evaluate(() => matchMedia('(max-width: 900px)').matches), false)
  await dispatchDOM(desktop, 'touchStart', [{ x: 610, y: 580, id: gestureID }])
  await dispatchDOM(desktop, 'touchMove', [{ x: 830, y: 580, id: gestureID }])
  await dispatchDOM(desktop, 'touchEnd', [])
  assert.equal(await desktopHistory.getAttribute('aria-modal'), null)
  assert.equal(await desktop.locator(nav).getAttribute('aria-modal'), null)
  assert.equal(await desktop.locator('[data-dragging-drawer]').count(), 0)
  await desktop.close()

  assert.deepEqual(errors, [])
  console.log('Desktop drawer fixtures passed')
} finally {
  await browser?.close()
  await server.close()
}
