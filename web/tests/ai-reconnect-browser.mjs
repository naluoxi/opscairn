import assert from 'node:assert/strict'
import { join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { createServer } from 'vite'

const fixturePath = '/ai-reconnect-fixture.js'
const checkSpinner = process.argv.includes('--task-spinner')
const checkBusyCommands = process.argv.includes('--busy-compact')
const title = '执行连接验收'
const reply = '已检查服务状态。当前实例运行正常。'
const streams = []
const responses = new Map([
  ['/api/auth/me', { id: '1', username: '验收账号', locale: 'zh-CN' }],
  ['/api/account/ai-preferences', { running_input_mode: 'steer', version: '1' }],
  ['/api/ai/models', [{ id: 'm', name: '测试模型', protocol: 'responses', supports_images: true }]],
  ['/api/ai/conversations', { items: [{ id: '1', title, title_generated: true, model_id: 'm', tool_version: 12 }] }],
  ['/api/ai/conversations/1/metadata', { id: '1', title, title_generated: true, model_id: 'm', tool_version: 12 }],
  ['/api/ai/conversations/1', [{
    id: '2', status: 'completed', input: '请检查服务状态。', output: reply,
    reasoning_summary: '', created_at: '2026-11-24T10:00:00Z', usage: {},
  }]],
  ['/api/ai/conversations/1/execution', { mode: 'request', mode_version: '1', operations: [] }],
  ['/api/ai/conversations/1/execution/private-inputs', []],
  ['/api/ai/conversations/1/inputs', []],
  ['/api/ai/conversations/1/workspace', null],
])

const fixture = {
  name: 'ai-reconnect-fixture',
  enforce: 'pre',
  resolveId(id) {
    if (id === fixturePath) return id
  },
  load(id) {
    if (id !== fixturePath) return
    return `
      import { createApp, h } from 'vue'
      import { routeLocationKey } from 'vue-router'
      import ElementPlus from 'element-plus'
      import 'element-plus/dist/index.css'
      import '/src/styles/theme.css'
      import AIChatView from '/src/views/AIChatView.vue'
      import WorkspaceCopilot from '/src/components/WorkspaceCopilot.vue'
      import { useAuth } from '/src/stores/auth.ts'

      if (${checkBusyCommands}) await useAuth().init()
      const copilot = new URL(location.href).searchParams.has('copilot')
      const app = createApp({
        render: () => copilot
          ? h(WorkspaceCopilot, { visible: true, overlay: false, panel: { width: 390, min: 320, max: 800 } })
          : h(AIChatView),
      })
      app.use(ElementPlus)
      app.provide(routeLocationKey, { params: { conversationId: '1' }, query: {} })
      app.mount('#fixture')
    `
  },
  configureServer(server) {
    server.middlewares.use((request, response, next) => {
      const path = request.url.split('?')[0]
      if (path === '/api/ai/conversations/1/execution/events') {
        response.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' })
        response.flushHeaders()
        streams.push(response)
      } else if (responses.has(path)) {
        response.setHeader('Content-Type', 'application/json')
        response.end(JSON.stringify(responses.get(path)))
      } else {
        next()
      }
    })
  },
}

const { chromium, webkit } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const useWebKit = process.env.OPSCAIRN_BROWSER === 'webkit'
const server = await createServer({ plugins: [fixture], optimizeDeps: { include: ['vue', 'vue-router', 'element-plus', 'axios', 'marked', 'dompurify'] }, server: { host: '127.0.0.1', port: 0, ws: false } })
const draftEvidenceDir = process.env.OPSCAIRN_MOBILE_DRAFT_EVIDENCE_DIR

async function captureDraft(page, composer, name) {
  if (!draftEvidenceDir) return
  await page.screenshot({ path: join(draftEvidenceDir, `draft-${name}.png`) })
  await composer.screenshot({ path: join(draftEvidenceDir, `draft-${name}-detail.png`) })
}

async function verifyDesktopDraft(page, composer) {
  const draft = composer.locator('textarea')
  const toolbar = composer.locator('.composer-toolbar')
  const empty = await draft.boundingBox()
  const base = await toolbar.boundingBox()
  const line = await draft.evaluate(node => parseFloat(getComputedStyle(node).lineHeight))
  assert.equal(await draft.getAttribute('rows'), '1')
  assert.ok(Math.abs(empty.height - line - 4) < 1)
  await draft.fill('请帮我检查最近的服务日志。')
  assert.equal((await draft.boundingBox()).height, empty.height)
  await captureDraft(page, composer, 'desktop-single')
  await draft.fill('请帮我检查最近的服务日志。\n整理异常原因，按影响范围排序。')
  assert.ok(Math.abs((await draft.boundingBox()).height - empty.height - line) < 1)
  await draft.press('End')
  await draft.press('Enter')
  assert.ok(Math.abs((await draft.boundingBox()).height - empty.height - 2 * line) < 1)
  await draft.fill('请帮我检查最近的服务日志。\n整理异常原因，按影响范围排序。\n最后给出修复建议。')
  const full = await draft.boundingBox()
  assert.ok(Math.abs(full.height - empty.height - 2 * line) < 1)
  assert.ok(Math.abs((await toolbar.boundingBox()).y - base.y) < 1)
  await captureDraft(page, composer, 'desktop-three')
  await draft.fill('这是一段很长的消息。'.repeat(50))
  assert.equal((await draft.boundingBox()).height, full.height)
  assert.ok(await draft.evaluate(node => node.scrollHeight > node.clientHeight))
  await draft.clear()
  assert.equal((await draft.boundingBox()).height, empty.height)
  await draft.fill('请检查服务状态。\n列出异常。\n给出建议。')
  const endpoint = '**/api/ai/conversations/1/messages'
  await page.route(endpoint, route => route.fulfill({ contentType: 'text/event-stream', body: 'data: {"type":"done"}\n\n' }))
  const sent = page.waitForResponse(endpoint)
  await draft.press('Control+Enter')
  await sent
  assert.equal(await draft.inputValue(), '')
  assert.equal((await draft.boundingBox()).height, empty.height)
  await draft.blur()
}

async function verifyInterruptedReply(page, composer, failures) {
  const path = '/api/ai/conversations/1'
  const draft = composer.locator('textarea')
  const banner = page.locator('.composer-area > .el-alert')
  const turn = { ...responses.get(path)[0], id: '3', status: 'running', input: '测试断线', output: '' }
  let sends = 0
  let reads = 0
  await page.route('**' + path + '/messages', route => {
    sends++
    return route.fulfill({ contentType: 'text/event-stream', body: 'data: ' + JSON.stringify({ type: 'start', turn }) + '\n\n' })
  })
  await page.route('**' + path, async route => {
    reads++
    if (reads <= failures) return route.fulfill({ status: 503, json: {} })
    return route.fulfill({ json: [...responses.get(path), { ...turn, status: 'completed', output: '恢复后的完整回复' }] })
  })
  await draft.fill(turn.input)
  const firstRead = page.waitForResponse('**' + path)
  await draft.press('Control+Enter')
  await firstRead
  assert.equal(await banner.count(), 0, 'first interruption should recover silently')
  if (failures === 2) await banner.filter({ hasText: '无法更新进度' }).waitFor()
  await page.getByText('恢复后的完整回复', { exact: true }).waitFor()
  await banner.waitFor({ state: 'hidden' })
  assert.equal(sends, 1)
  assert.equal(reads, failures + 1)
  await page.unroute('**' + path)
  await page.unroute('**' + path + '/messages')
}

async function verifyPendingImage(page, composer, mobile) {
  const preview = composer.locator('.pending-image')
  const { x, y, height } = await composer.boundingBox()
  const buffer = await page.screenshot({ clip: { x, y, width: height, height } })
  await composer.locator('input[type=file]').setInputFiles({ name: 'screen.png', mimeType: 'image/png', buffer })
  await preview.locator('img').evaluate(img => img.decode())
  const remove = preview.locator('button')
  const opacity = () => remove.evaluate(el => getComputedStyle(el).opacity)
  assert.equal(await preview.evaluate(el => getComputedStyle(el, '::after').borderTopWidth), '1px')
  if (!mobile) {
    await page.mouse.move(0, 0)
    assert.equal(await opacity(), '0')
    await captureDraft(page, composer, 'desktop-image')
    await preview.hover()
    assert.notEqual(await preview.evaluate(el => getComputedStyle(el, '::after').backgroundColor), 'rgba(0, 0, 0, 0)')
    await captureDraft(page, composer, 'desktop-hover')
  }
  assert.equal(await opacity(), '1')
  const svg = await remove.locator('svg').boundingBox()
  const box = await remove.boundingBox()
  for (const [pos, length] of [['x', 'width'], ['y', 'height']]) {
    assert.ok(Math.abs(svg[pos] + svg[length] / 2 - box[pos] - box[length] / 2) < 0.5)
  }
  if (mobile) await remove.tap()
  else {
    await page.mouse.move(0, 0)
    await remove.focus()
    assert.equal(await opacity(), '1')
    await remove.press('Enter')
  }
  await preview.waitFor({ state: 'detached' })
}

async function verifyMobileDraft(page, composer, verifyPosition) {
  const draft = composer.getByRole('textbox', { name: '消息内容' })
  const send = composer.locator('.send-control')
  const size = () => draft.evaluate(node => ({
    height: node.clientHeight,
    scrollHeight: node.scrollHeight,
    line: parseFloat(getComputedStyle(node).lineHeight),
  }))
  const empty = await size()
  assert.equal(await draft.getAttribute('rows'), '1')
  assert.ok(Math.abs(empty.height - empty.line - 4) <= 1, JSON.stringify(empty))
  await draft.fill('请检查服务状态。')
  assert.deepEqual(await size(), empty)
  await draft.press('End')
  await draft.press('Enter')
  assert.ok(Math.abs((await size()).height - empty.height - empty.line) <= 1)
  await draft.fill('请检查服务状态，并说明哪些服务正在运行。'.repeat(5))
  assert.ok((await size()).height > empty.height)
  await verifyPosition()

  const pasted = [
    '请检查当前服务状态，并整理以下信息。',
    '一、确认系统版本与最近一次启动时间。',
    '二、列出运行失败的服务和各自的状态。',
    '三、说明哪些服务会影响日常文件共享。',
    '四、记录相关日志的时间和对应单元。',
    '五、给出下一步核对建议。',
    '仅检查状态，先不要重启服务。',
  ].join('\n')
  await draft.clear()
  if (useWebKit) {
    await draft.fill(pasted)
  } else {
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write'])
    await page.evaluate(text => navigator.clipboard.writeText(text), pasted)
    await draft.press('ControlOrMeta+v')
  }
  await page.waitForFunction(text => document.querySelector('.composer textarea').value === text, pasted)
  const maximum = await size()
  assert.ok(Math.abs(maximum.height - 5 * maximum.line - 4) <= 1, JSON.stringify(maximum))
  assert.ok(maximum.scrollHeight > maximum.height)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  await verifyPosition()
  await draft.press('Control+Home')
  await captureDraft(page, composer, 'long')
  assert.ok(await draft.evaluate(node => {
    node.scrollTop = node.scrollHeight
    return node.scrollTop > 0
  }))
  await page.setViewportSize({ width: 390, height: 440 })
  await page.waitForFunction(height => document.querySelector('.composer textarea').clientHeight < height, maximum.height)
  await verifyPosition()
  const sendBox = await send.boundingBox()
  assert.ok(sendBox.y + sendBox.height <= 440)
  await page.setViewportSize({ width: 390, height: 844 })

  await draft.clear()
  assert.deepEqual(await size(), empty)
  await draft.fill(pasted)
  const messages = []
  await page.route('**/api/ai/conversations/1/messages', async route => {
    messages.push(route.request().postDataJSON().content)
    await route.fulfill({ contentType: 'text/event-stream', body: 'data: {"type":"done"}\n\n' })
  })
  await draft.dispatchEvent('keydown', { key: 'Enter', ctrlKey: true, isComposing: true })
  assert.equal(await draft.inputValue(), pasted)
  assert.deepEqual(messages, [])
  const sent = page.waitForResponse('**/api/ai/conversations/1/messages')
  await draft.press('Control+Enter')
  await sent
  assert.deepEqual(messages, [pasted])
  assert.equal(await draft.inputValue(), '')
  assert.deepEqual(await size(), empty)
  await draft.blur()
}

async function verifyJumpToEnd(page) {
  const chat = page.locator('.chat-scroll')
  const jump = page.getByRole('button', { name: '回到底部' })
  const distance = () => chat.evaluate(node => node.scrollHeight - node.scrollTop - node.clientHeight)
  await page.waitForFunction(() => document.querySelector('.chat-scroll').scrollTop > 300)
  await chat.evaluate(node => { node.scrollTop -= 300 })
  await jump.waitFor()
  assert.ok(await jump.evaluate(node => node.classList.contains('running')))
  // A late layout change must preserve the reading position.
  const top = await chat.evaluate(node => node.scrollTop)
  await chat.locator('.chat-thread').evaluate(node => { node.style.paddingBottom = '240px' })
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  assert.equal(await chat.evaluate(node => node.scrollTop), top)
  await jump.click()
  await jump.waitFor({ state: 'hidden' })
  assert.ok(await distance() <= 2)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await chat.evaluate(node => { node.scrollTop -= 300 })
  await jump.press('Enter')
  await jump.waitFor({ state: 'hidden' })
  assert.ok(await distance() <= 2)
  assert.ok(await chat.evaluate(node => node === document.activeElement))
  await chat.locator('.chat-thread').evaluate(node => node.style.removeProperty('padding-bottom'))
  await page.emulateMedia({ reducedMotion: 'no-preference' })
}

async function verifyBusyCompactCommand(page) {
  const path = '/api/ai/conversations/1'
  const preferencePath = '/api/account/ai-preferences'
  const prior = responses.get(path)
  const priorPreferences = responses.get(preferencePath)
  const running = { id: '3', input: '正在处理的请求', output: '正在检查服务。\n\n'.repeat(48), phase: 'waiting', status: 'running' }
  const draft = page.locator('.composer textarea')
  const send = page.locator('.send-control')
  const option = page.getByRole('option', { name: /压缩/ })
  const posts = []
  const endpoints = /\/api\/ai\/conversations\/1\/(inputs|messages|compact)(?:\?|$)/
  await page.route(endpoints, async route => {
    const request = route.request()
    if (request.method() !== 'POST') return route.fallback()
    const endpoint = new URL(request.url()).pathname.split('/').at(-1)
    const data = request.postDataJSON()
    posts.push({ endpoint, data })
    if (endpoint === 'compact') return route.fulfill({ json: { status: 'completed', compacted: false, through_turn_id: '3' } })
    if (endpoint === 'inputs') return route.fulfill({ json: { ...data, id: 'test-input', status: 'included' } })
    return route.fulfill({ contentType: 'text/event-stream', body: 'data: {"type":"done"}\n\n' })
  })
  try {
    responses.set(path, [...prior, running])
    await page.evaluate(() => window.dispatchEvent(new Event('focus')))
    await page.getByRole('button', { name: '停止回复', exact: true }).waitFor()
    await verifyJumpToEnd(page)
    for (const mode of ['steer', 'queue']) {
      if (mode === 'queue') {
        responses.set(preferencePath, { running_input_mode: 'queue', version: '2' })
        await page.evaluate(() => window.dispatchEvent(new Event('focus')))
        await page.getByRole('button', { name: '运行中消息发送方式：排队' }).waitFor()
      }
      const before = posts.length
      await draft.fill('/com')
      await option.waitFor()
      assert.ok(await option.isDisabled())
      assert.match(await option.innerText(), /当前轮次/)
      await option.click({ force: true })
      await draft.press('Enter')
      assert.equal(await draft.inputValue(), '/com')
      await draft.press('Escape')
      await draft.press('Control+Enter')
      assert.equal(await draft.inputValue(), '/com')
      await draft.fill('/com\n')
      await draft.press('Control+Enter')
      assert.equal(await draft.inputValue(), '/com\n')
      await draft.fill('/compact')
      assert.ok(await send.isDisabled())
      await send.click({ force: true })
      await draft.press('Meta+Enter')
      await draft.press('Escape')
      await draft.press('Control+Enter')
      assert.equal(await draft.inputValue(), '/compact')
      assert.equal(posts.length, before)

      // Ordinary text is still accepted in each running-input mode after IME commits.
      const content = '继续核对 ' + mode
      await draft.fill(content)
      assert.match(await send.getAttribute('aria-label'), mode === 'queue' ? /队列/ : /引导/)
      await draft.dispatchEvent('keydown', { key: 'Enter', ctrlKey: true, isComposing: true })
      assert.equal(await draft.inputValue(), content)
      assert.equal(posts.length, before)
      const accepted = page.waitForResponse(response => response.url().endsWith(path + '/inputs') && response.request().method() === 'POST')
      await draft.press('Control+Enter')
      await accepted
      await page.waitForFunction(() => document.querySelector('.composer textarea').value === '')
      assert.equal(posts.length, before + 1)
      assert.deepEqual([posts.at(-1).endpoint, posts.at(-1).data.mode, posts.at(-1).data.content], ['inputs', mode, content])
    }

    responses.set(path, [...prior, { ...running, status: 'completed', phase: 'completed', output: '原请求已完成' }])
    await page.evaluate(() => window.dispatchEvent(new Event('focus')))
    await page.getByText('原请求已完成', { exact: true }).waitFor()
    await draft.fill('/com')
    await option.waitFor()
    assert.ok(await option.isEnabled())
    const accepted = page.waitForResponse(response => new URL(response.url()).pathname.endsWith(path + '/compact'))
    await option.click()
    await accepted
    await page.getByText('没有需要压缩的上下文', { exact: true }).waitFor()
    assert.deepEqual(posts.map(post => post.endpoint), ['inputs', 'inputs', 'compact'])
  } finally {
    responses.set(path, prior)
    responses.set(preferencePath, priorPreferences)
    await page.unroute(endpoints)
  }
}

let browser
try {
  await server.listen()
  const origin = `http://127.0.0.1:${server.httpServer.address().port}`
  browser = useWebKit ? await webkit.launch({ executablePath: process.env.OPSCAIRN_WEBKIT }) : await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const evidenceDir = process.env.OPSCAIRN_RECONNECT_EVIDENCE_DIR
  function receive(stream, event) {
    stream.write('data: ' + JSON.stringify(event) + '\n\n')
  }
  async function streamAt(index) {
    for (let attempt = 0; attempt < 280 && !streams[index]; attempt++) await delay(25)
    assert.ok(streams[index], 'execution stream did not connect')
    return streams[index]
  }
  for (const view of checkBusyCommands ? ['desktop', 'copilot'] : ['mobile', 'desktop', 'copilot']) {
    const mobile = view === 'mobile'
    const copilot = view === 'copilot'
    const firstIndex = streams.length
    const page = await browser.newPage({
      locale: 'zh-CN',
      viewport: mobile ? { width: 390, height: 844 } : { width: 1280, height: 850 },
      isMobile: mobile,
      hasTouch: mobile,
      deviceScaleFactor: evidenceDir || draftEvidenceDir ? 2 : 1,
    })
    if (mobile && !useWebKit) {
      const session = await page.context().newCDPSession(page)
      await session.send('Emulation.setSafeAreaInsetsOverride', { insets: { bottom: 34 } })
    }
    await page.route(request => request.origin !== origin, route => route.abort())
    const url = origin + (copilot ? '/?copilot' : '/')
    await page.route(url, route => route.fulfill({
      contentType: 'text/html',
      body: `<!doctype html><html lang="zh-CN"><meta charset="utf-8">
        <meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
        <style>
          body { display: flex; flex-direction: column; height: 100dvh; margin: 0; }
          #ai-page-tools { background: var(--oc-surface); border-bottom: 1px solid var(--oc-border); }
          #ai-page-tools:empty { display: none; }
          #fixture { display: flex; justify-content: flex-end; flex: 1; min-height: 0; }
          #fixture > .ai-workbench { flex: 1; min-width: 0; }
        </style>
        <header id="ai-page-tools"></header>
        <main id="fixture"></main>
        <script type="module" src="${fixturePath}"></script>`,
    }))
    const pageErrors = []
    page.on('pageerror', error => pageErrors.push(error.message))
    // Hold the secondary read past the first visible thread. Its completion
    // must not resize the scrollport or shift the adjacent input-mode control.
    let releaseMode
    if (!copilot && !checkBusyCommands) {
      const ready = new Promise(resolve => { releaseMode = resolve })
      await page.route('**/api/ai/conversations/1/execution', async route => {
        await ready
        await route.fulfill({ json: { mode: 'full', mode_version: '1', operations: [] } })
      }, { times: 1 })
    }
    await page.goto(url)
    if (copilot) {
      await page.getByRole('button', { name: '打开会话列表' }).click()
      await page.locator('.history-item').filter({ hasText: title }).click()
    }
    await page.getByText(reply, { exact: true }).waitFor()
    await page.locator('.chat-scroll').locator('.el-loading-mask').waitFor({ state: 'hidden' })
    await page.evaluate(() => document.fonts.ready)
    if (releaseMode) {
      const layout = () => page.evaluate(() => {
        const box = selector => document.querySelector(selector).getBoundingClientRect()
        return [box('.chat-scroll').height, box('.turn').y, box('.composer').y, box('.input-mode-trigger').x]
      })
      await page.locator('.mode-status:disabled').waitFor()
      const pending = await layout()
      releaseMode()
      await page.locator('.execution-mode.full').waitFor()
      assert.deepEqual(await layout(), pending, view + ' approval mode shifted the chat')
    }
    const first = await streamAt(firstIndex)
    receive(first, { type: 'ready' })

    if (checkSpinner) {
      receive(first, { type: 'execution', execution: {
        execution_id: '14', status: 'running', tool_id: '23',
        background_task: { started_at: new Date().toISOString(), asset: 'test', summary: 'wait' },
      } })
      const trigger = page.locator('.task-trigger')
      const spinner = trigger.locator('.execution-spinner')
      const panel = page.locator('.background-task-card')
      await spinner.waitFor()
      async function verifyMotion(stage) {
        // Compare the painted ring itself. A running CSS timeline may still render a static image.
        await delay(350)
        const box = await spinner.boundingBox()
        const clip = { x: Math.round(box.x + box.width / 2) - 6, y: Math.round(box.y + box.height / 2) - 6, width: 12, height: 12 }
        const frame = await page.screenshot({ clip })
        for (const ms of [160, 220, 290]) {
          await delay(ms)
          if (!frame.equals(await page.screenshot({ clip }))) return
        }
        assert.fail(view + ' spinner frozen ' + stage)
      }
      await verifyMotion('before opening')
      for (const method of ['close button', 'outside', 'Escape']) {
        await trigger.click({ timeout: 3000 })
        await panel.waitFor()
        // Simulate an animation that stalled while the list covered the trigger.
        if (method === 'close button') await spinner.evaluate(el => el.getAnimations()[0].pause())
        if (method === 'Escape') await page.keyboard.press('Escape')
        else if (method === 'outside') await page.getByText(reply, { exact: true }).click({ timeout: 3000 })
        else await panel.locator('header button').click()
        await panel.waitFor({ state: 'hidden', timeout: 3000 })
        await verifyMotion('after ' + method)
      }
      assert.deepEqual(pageErrors, [])
      await page.emulateMedia({ reducedMotion: 'reduce' })
      assert.equal(await spinner.evaluate(el => el.getAnimations().length), 0)
      console.log(view + ' task spinner passed')
      await page.close()
      continue
    }
    if (checkBusyCommands) {
      await verifyBusyCompactCommand(page)
      assert.deepEqual(pageErrors, [])
      await page.close()
      continue
    }
    const composer = page.locator('.composer')
    const chat = page.locator('.chat-scroll')
    const status = composer.getByRole('status')
    const pill = status.getByText('重连中', { exact: true })
    const geometry = async () => [await composer.boundingBox(), await chat.boundingBox()]
    const before = await geometry()
    if (mobile) await captureDraft(page, composer, 'empty')
    first.end()
    await pill.waitFor()
    assert.deepEqual(await geometry(), before, view + ' layout changed')
    async function verifyPosition() {
      const input = await composer.boundingBox()
      const box = await pill.boundingBox()
      assert.ok(Math.abs(input.y - box.y - box.height - 8) <= 1, view + ' vertical gap')
      assert.ok(Math.abs(input.x + input.width / 2 - box.x - box.width / 2) <= 1, view + ' horizontal alignment')
    }
    await verifyPosition()
    assert.equal(await status.getByRole('button').count(), 0)
    const spinner = pill.locator('.execution-spinner')
    assert.match(await spinner.evaluate(node => getComputedStyle(node).animationName), /^execution-spin/)
    assert.match(await spinner.evaluate(node => getComputedStyle(node).borderInlineEndColor), /transparent|rgba\(0, 0, 0, 0\)/)
    if (evidenceDir) {
      const target = copilot ? page.locator('.workspace-copilot') : page
      await target.screenshot({ path: join(evidenceDir, `reconnect-${view}.png`) })
    }

    if (mobile) {
      if (!useWebKit) assert.equal(await page.locator('.composer-area').evaluate(node => getComputedStyle(node).paddingBottom), '42px')
      await verifyMobileDraft(page, composer, verifyPosition)
    } else if (copilot) {
      const draft = composer.getByRole('textbox', { name: '消息内容' })
      const empty = await draft.boundingBox()
      assert.equal(await draft.getAttribute('rows'), '3')
      await draft.fill('旧布局\n'.repeat(8))
      assert.equal((await draft.boundingBox()).height, empty.height)
      await draft.clear()
      await draft.blur()
    }
    const recovered = await streamAt(firstIndex + 1)
    receive(recovered, { type: 'ready' })
    await pill.waitFor({ state: 'hidden' })
    assert.deepEqual(await geometry(), before, view + ' recovered layout changed')
    if (!copilot) await verifyPendingImage(page, composer, mobile)
    if (!mobile && !copilot) await verifyDesktopDraft(page, composer)
    if (!copilot) await verifyInterruptedReply(page, composer, mobile ? 1 : 2)
    receive(recovered, { type: 'error', error: '执行状态读取失败', status: 422 })
    recovered.end()
    await page.getByRole('alert').filter({ hasText: '执行状态读取失败' }).waitFor()
    assert.equal(await pill.count(), 0)
    assert.deepEqual(pageErrors, [])
    await page.close()
  }
  if (!checkSpinner) console.log(checkBusyCommands ? 'Busy /compact commands passed on desktop and Copilot.'
    : 'Execution reconnect and draft sizing passed on mobile, desktop and Copilot.')
} finally {
  for (const stream of streams) stream.end()
  await browser?.close()
  await server.close()
}
