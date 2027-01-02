import assert from 'node:assert/strict'
import { join } from 'node:path'
import { setTimeout as pause } from 'node:timers/promises'
import { createServer } from 'vite'

const fixturePath = '/ai-reasoning-fixture.js'
const fixture = {
  name: 'ai-reasoning-fixture',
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
      import AIModelsView from '/src/views/AIModelsView.vue'
      import AIChatView from '/src/views/AIChatView.vue'
      import WorkspaceCopilot from '/src/components/WorkspaceCopilot.vue'
      import { useAuth } from '/src/stores/auth.ts'

      await useAuth().init()
      const management = new URL(location.href).searchParams.has('models')
      const copilot = new URL(location.href).searchParams.has('copilot')
      const app = createApp({
        render: () => management ? h(AIModelsView) : copilot
          ? h(WorkspaceCopilot, { visible: true, overlay: false, panel: { width: 390, min: 320, max: 800 } })
          : h(AIChatView),
      })
      app.use(ElementPlus)
      app.provide(routeLocationKey, { params: { conversationId: 'new' }, query: {} })
      app.mount('#fixture')
    `
  },
}

const models = ['甲', '乙'].map((name, index) => ({
  id: String(index + 10),
  name: '测试模型 ' + name,
  protocol: 'responses',
  max_output_tokens: 4096,
  reasoning_capabilities: { named_efforts: index === 0 ? ['high', 'low', 'medium'] : ['medium', 'high', 'low'] },
}))
models.push(
  { ...models[0], id: '12', name: '单档模型', protocol: 'anthropic',
    reasoning_capabilities: { named_efforts: ['high'], budget_range: { min: 1024, max: 3072 } } },
  { ...models[0], id: '13', name: '无档位模型', effort_format: 'numeric',
    reasoning_capabilities: { named_efforts: [], numeric_range: { min: 1, max: 100 } } },
  { ...models[0], id: '14', name: '一个需要截断但仍须与浮层中心对齐的超长模型配置名称' },
)
const historical = {
  id: '9', model_id: models[0].id, title: '既有会话', title_generated: true,
  updated_at: '2026-11-24T10:00:00Z', tool_version: 2, reasoning: 'medium', thinking_budget: 0,
}
const conversations = [historical]
const posted = []
const storageKey = (owner, model) => 'opscairn.ai.reasoning.' + JSON.stringify([owner, model.id])
const alphaKey = storageKey('41', models[0])
const betaKey = storageKey('41', models[1])
let actor = '41'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({
  plugins: [fixture],
  optimizeDeps: { include: ['vue', 'vue-router', 'element-plus', 'axios', 'marked', 'dompurify'] },
  server: { host: '127.0.0.1', port: 0, ws: false },
})
let browser
try {
  await server.listen()
  const origin = `http://127.0.0.1:${server.httpServer.address().port}`
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const evidence = process.env.OPSCAIRN_REASONING_EVIDENCE_DIR
  const page = await browser.newPage({ locale: 'zh-CN', viewport: { width: 1260, height: 840 }, deviceScaleFactor: evidence ? 2 : 1 })
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  await page.route(url => url.origin !== origin, route => route.abort())
  await page.route(url => url.pathname === '/', route => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><html lang="zh-CN"><meta charset="utf-8">
      <meta name="viewport" content="width=device-width, initial-scale=1">
      <style>
        body { display:flex; flex-direction:column; height:100dvh; margin:0; }
        #ai-page-tools { background:var(--oc-surface); border-bottom:1px solid var(--oc-border); }
        #ai-page-tools:empty { display:none; }
        #fixture { display:flex; justify-content:flex-end; flex:1; min-height:0; }
        #fixture > .ai-workbench { flex:1; min-width:0; }
      </style>
      <header id="ai-page-tools"></header><main id="fixture"></main>
      <script type="module" src="${fixturePath}"></script>`,
  }))
  await page.route(url => url.pathname.startsWith('/api/'), route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    const json = value => route.fulfill({ json: value })
    if (path === '/api/auth/me') return json({ id: actor, username: '验收账号' })
    if (path === '/api/account/ai-preferences') return json({ running_input_mode: 'steer', version: '1' })
    if (path === '/api/ai/models') return json(models)
    if (path === '/api/ai/conversations') {
      if (request.method() === 'GET') return json({ items: conversations })
      const item = {
        ...historical, id: String(10 + conversations.length),
        title: '新会话夹具', model_id: request.postDataJSON().model_id, reasoning: '',
      }
      conversations.unshift(item)
      return json(item)
    }
    const message = path.match(/^\/api\/ai\/conversations\/(\d+)\/messages$/)
    if (message) {
      posted.push({ id: message[1], ...request.postDataJSON() })
      return route.fulfill({ contentType: 'text/event-stream', body: 'data: {"type":"done"}\n\n' })
    }
    if (/^\/api\/ai\/conversations\/\d+(?:\/inputs)?$/.test(path)) return json([])
    return route.fulfill({ status: 404, json: { error: 'Unexpected fixture route' } })
  })

  const trigger = page.locator('.model-trigger')
  const panel = page.locator('.settings-content')
  const modelChooser = panel.locator('.choose-model')
  const modelList = panel.locator('.model-picker[data-active="true"]')
  const slider = panel.getByRole('slider', { name: '推理强度' })
  const thumb = panel.locator('.reasoning-thumb')
  const thumbFace = panel.locator('.reasoning-thumb-face')
  const fill = panel.locator('.reasoning-fill')
  const scale = panel.locator('.reasoning-scale')
  const thumbCenter = async () => {
    const box = await thumb.boundingBox()
    return box.x + box.width / 2
  }
  const chat = page.locator('.ai-workbench')
  const newChat = chat.locator('.new-chat-row')
  const check = (model, effort) => page.waitForFunction(
    ({ label }) => document.querySelector('.model-trigger')?.getAttribute('aria-label') === label,
    { label: `模型与思考设置：${model.name}，${effort}` },
  )
  async function openSettings() {
    if (!await panel.isVisible()) await trigger.click()
    await panel.waitFor()
    await page.locator('.oc-model-popover-enter-active').waitFor({ state: 'hidden' })
  }
  async function clickAt(locator) {
    const box = await locator.boundingBox()
    await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2)
  }
  async function openModels() {
    await openSettings()
    if (!(await modelList.count())) await modelChooser.click()
    await modelList.waitFor()
  }
  async function switchModel(model) {
    await openModels()
    await panel.getByRole('button', { name: model.name, exact: true }).click()
  }
  async function stop(effort) {
    const dot = await panel.locator(`[data-effort="${effort}"]`).boundingBox()
    return { x: dot.x + dot.width / 2, y: dot.y + dot.height / 2 }
  }
  async function chooseEffort(effort) {
    await openSettings()
    const { x, y } = await stop(effort)
    await page.mouse.click(x, y)
  }
  async function screenshot(name) {
    if (!evidence) return
    await openSettings()
    await page.mouse.move(5, 5)
    await page.evaluate(() => document.fonts.ready)
    const popover = page.locator('.oc-model-settings:visible')
    await popover.evaluate(node => Promise.all(node.getAnimations({ subtree: true }).map(a => a.finished.catch(() => {}))))
    if (page.viewportSize().width <= 390) await page.screenshot({ path: join(evidence, name) })
    else await popover.screenshot({ path: join(evidence, name) })
  }
  async function verifyCenter(truncated = false) {
    await panel.evaluate(node => Promise.all(node.getAnimations({ subtree: true }).map(a => a.finished.catch(() => {}))))
    const offsets = await modelChooser.evaluate(button => {
      const panel = button.closest('.settings-content').getBoundingClientRect()
      const text = button.querySelector('.centered-model-text')
      const bounds = text.getBoundingClientRect()
      const arrow = button.querySelector('svg').getBoundingClientRect()
      return {
        center: Math.abs(bounds.left + bounds.width / 2 - panel.left - panel.width / 2),
        spacing: arrow.left - bounds.right,
        truncated: text.scrollWidth > text.clientWidth,
        arrowInside: arrow.right < panel.right,
      }
    })
    assert.ok(offsets.center <= 1, JSON.stringify(offsets))
    assert.ok(Math.abs(offsets.spacing - 5) <= 1, JSON.stringify(offsets))
    assert.equal(offsets.truncated, truncated)
    assert.ok(offsets.arrowInside)
  }
  async function send(model, reasoning, id) {
    await panel.waitFor({ state: 'hidden' })
    await chat.getByRole('textbox', { name: '消息内容' }).fill('核对示例服务。')
    const response = page.waitForResponse('**/api/ai/conversations/*/messages')
    await chat.locator('.send-control').click()
    await response
    const { id: actualId, model_id, reasoning: actualReasoning, thinking_budget } = posted.at(-1)
    assert.deepEqual({ model_id, actualReasoning, thinking_budget }, {
      model_id: model.id, actualReasoning: reasoning, thinking_budget: 0,
    })
    if (id) assert.equal(actualId, id)
    else assert.equal(conversations.find(item => item.id === actualId).model_id, model.id)
  }

  const [alpha, beta] = models
  async function recordDemo(path) {
    await page.goto(origin)
    await check(alpha, '服务商默认')
    await chooseEffort('low')
    await clickAt(trigger)
    await panel.waitFor({ state: 'hidden' })
    await page.evaluate(() => {
      const cursor = document.createElement('div')
      cursor.setAttribute('aria-hidden', 'true')
      cursor.style.cssText = 'position:fixed;top:0;left:0;z-index:2147483647;pointer-events:none;filter:drop-shadow(0 0 1.5px #182132) drop-shadow(0 1px 1px #182132)'
      const arrow = document.createElement('div')
      arrow.style.cssText = 'width:15px;height:20px;background:#fff;clip-path:polygon(0 0,0 86%,31% 65%,56% 100%,69% 94%,48% 60%,98% 59%)'
      cursor.append(arrow)
      const layer = document.querySelector('.model-settings-layer')
      function placeCursor() {
        (layer.open ? layer : document.body).append(cursor)
      }
      placeCursor()
      new MutationObserver(placeCursor).observe(layer, { attributes: true, attributeFilter: ['open'] })
      document.addEventListener('pointermove', event => {
        cursor.style.transform = `translate(${event.clientX}px, ${event.clientY}px)`
      })
    })
    const click = async locator => {
      const box = await locator.boundingBox()
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 16 })
      await page.mouse.down()
      await page.mouse.up()
    }
    await page.mouse.move(1000, 785)
    await page.screencast.start({ path, size: { width: 1260, height: 840 } })
    await pause(1300)
    await click(trigger)
    await pause(2200)
    const middle = await stop('low')
    await page.mouse.move(middle.x, middle.y, { steps: 16 })
    await pause(1000)
    await page.mouse.move(middle.x + 30, middle.y, { steps: 12 })
    await pause(700)
    for (const effort of ['medium', 'high', 'low']) {
      const dot = await stop(effort)
      await page.mouse.move(dot.x, dot.y, { steps: 15 })
      await page.mouse.down()
      await page.mouse.up()
      await pause(1500)
    }
    const left = await stop('high')
    const right = await stop('medium')
    for (const [start, goal, offset] of [[middle, left, 8], [left, right, -33]]) {
      await page.mouse.move(start.x, start.y, { steps: 12 })
      await page.mouse.down()
      await page.mouse.move(goal.x + offset, goal.y, { steps: 55 })
      await pause(350)
      await page.mouse.up()
      await pause(2200)
    }
    await click(trigger)
    await panel.waitFor({ state: 'hidden' })
    await pause(1650)
    await page.screencast.stop()
  }

  await page.addInitScript(() => {
    window.popoverTransitions = []
    window.modelViewTransitions = []
    document.addEventListener('transitionrun', event => {
      if (event.target.classList.contains('settings-views')) window.modelViewTransitions.push(event.propertyName)
      if (!event.target.classList.contains('oc-model-settings') || event.propertyName !== 'transform') return
      const entering = event.target.classList.contains('oc-model-popover-enter-active')
      window.popoverTransitions.push(entering ? 'open' : 'close')
    })
  })
  await page.goto(origin)
  await check(alpha, '服务商默认')
  await openSettings()
  const chooserOutline = () => modelChooser.evaluate(button => {
    if (button !== document.activeElement) throw new Error('Model chooser lost focus')
    const style = getComputedStyle(button)
    return style.outlineStyle === 'none' ? null : [style.outlineWidth, style.outlineOffset]
  })
  assert.equal(await chooserOutline(), null)
  await page.keyboard.press('Tab')
  await page.keyboard.press('Shift+Tab')
  assert.deepEqual(await chooserOutline(), ['2px', '-2px'])
  await modelChooser.click()
  await modelList.getByRole('button', { name: '返回思考设置' }).click()
  assert.equal(await chooserOutline(), null)
  assert.equal(await page.getByRole('dialog', { name: '模型与思考设置' }).count(), 1)
  assert.equal(await page.locator('.el-popper.oc-model-settings, .oc-model-settings .el-popper__arrow').count(), 0)
  await verifyCenter()
  await clickAt(trigger)
  await panel.waitFor({ state: 'hidden' })
  assert.deepEqual(await page.evaluate(() => window.popoverTransitions), ['open', 'close'])
  await clickAt(trigger)
  await clickAt(trigger)
  await clickAt(trigger)
  await openSettings()
  assert.equal(await trigger.getAttribute('aria-expanded'), 'true')
  await page.keyboard.press('Escape')
  await panel.waitFor({ state: 'hidden' })
  assert.ok(await trigger.evaluate(button => document.activeElement === button))
  await page.evaluate(() => {
    const underneath = document.createElement('button')
    underneath.id = 'underneath'
    underneath.style.cssText = 'position:fixed;top:10px;right:10px;width:40px;height:36px'
    window.underneathClicks = 0
    underneath.addEventListener('click', () => window.underneathClicks++)
    document.body.append(underneath)
  })
  await openSettings()
  await clickAt(page.locator('#underneath'))
  await panel.waitFor({ state: 'hidden' })
  assert.equal(await page.evaluate(() => window.underneathClicks), 0)
  await page.locator('#underneath').evaluate(button => button.remove())
  await chooseEffort('high')
  await check(alpha, '高')
  assert.deepEqual(await panel.locator('[data-effort]').evaluateAll(stops => stops.map(dot => dot.dataset.effort)),
    ['high', 'low', 'medium'])
  const first = await stop('high')
  const second = await stop('low')
  const between = first.x + (second.x - first.x) * 0.62
  await page.evaluate(key => {
    let writes = 0
    const setItem = Storage.prototype.setItem
    Storage.prototype.setItem = function (name, value) {
      if (name === key) writes++
      return setItem.call(this, name, value)
    }
    window.settingWrites = () => writes
    document.addEventListener('pointerdown', event => { window.lastPointer = event.pointerId })
  }, alphaKey)
  const waitForCenter = (x, settled = false) => page.waitForFunction(({ target, settled }) => {
    const box = document.querySelector('.reasoning-thumb').getBoundingClientRect()
    return Math.abs(box.x + box.width / 2 - target) < 1 &&
      (!settled || !document.querySelector('.reasoning-scale').getAnimations().length)
  }, { target: x, settled })
  const waitForThumbScale = expected => page.waitForFunction(value =>
    Math.abs(Number(getComputedStyle(document.querySelector('.reasoning-thumb-face')).scale) - value) < .002, expected,
  { timeout: 4000 })
  async function traceRebound(action, start, target, maximum = 2.1, jump = false) {
    await page.evaluate(() => {
      const thumb = document.querySelector('.reasoning-thumb')
      const face = thumb.querySelector('.reasoning-thumb-face')
      const fill = document.querySelector('.reasoning-fill')
      const view = thumb.closest('.reasoning-settings')
      const frames = []
      let tick
      function sample() {
        const box = thumb.getBoundingClientRect()
        const visual = face.getBoundingClientRect()
        const bounds = view.getBoundingClientRect()
        frames.push({
          center: box.left + box.width / 2,
          fill: fill.getBoundingClientRect().right,
          visualCenter: visual.left + visual.width / 2,
          visualScale: visual.width / box.width,
          inside: visual.left >= bounds.left && visual.right <= bounds.right,
        })
        tick = requestAnimationFrame(sample)
      }
      sample()
      window.finishEffortTrace = () => {
        cancelAnimationFrame(tick)
        return frames
      }
    })
    await action()
    const { positions: keyframePositions, offsets, duration } = await scale.evaluate(node => {
      const effect = node.getAnimations()[0].effect
      const keyframes = effect.getKeyframes()
      return {
        positions: keyframes.map(frame => Number(frame['--oc-reasoning-progress'])),
        offsets: keyframes.map(frame => frame.computedOffset),
        duration: effect.getComputedTiming().duration,
      }
    })
    if (jump) {
      const pulse = await thumbFace.evaluate(node => {
        const effect = node.getAnimations()[0].effect
        return { scales: effect.getKeyframes().map(frame => Number(frame.scale)), duration: effect.getComputedTiming().duration }
      })
      assert.equal(pulse.duration, duration)
      assert.equal(pulse.scales.length, 3)
      assert.ok(pulse.scales[1] > pulse.scales[0] && pulse.scales[1] >= 1.06)
      assert.equal(pulse.scales[2], 1)
    }
    await waitForCenter(target, true)
    const frames = await page.evaluate(() => window.finishEffortTrace())
    const direction = Math.sign(target - start)
    const progress = frames.map(frame => (frame.center - start) * direction)
    const distance = Math.abs(target - start)
    const overshoot = Math.max(...progress) - distance
    const steps = keyframePositions.slice(1).map((value, index) => (value - keyframePositions[index]) * direction)
    const fastest = Math.max(...steps)
    const peak = steps.findIndex(delta => delta < 0)
    const originalStep = Math.min(450, 195 + Math.sqrt(distance) * 14) / steps.length
    const peakTime = offsets[peak] * duration
    const returnTime = duration - peakTime
    if (process.env.OPSCAIRN_REBOUND_TIMING) {
      console.log('Rebound timing', { distance, peakTime, returnTime, overshoot })
    }
    for (let step = 0; step <= peak; step++)
      assert.ok(Math.abs(offsets[step] * duration - step * originalStep) < 1, 'approach timing must stay unchanged')
    assert.ok(Math.abs(returnTime / ((steps.length - peak) * originalStep) - 2) < .01, 'only the return is slowed')
    assert.ok(steps[0] < fastest / 4 && peak > steps.length / 2)
    assert.ok(steps.slice(peak).every(delta => delta <= 0) && Math.abs(steps.at(-1)) < fastest / 20)
    assert.ok(progress.some(value => value > distance * .2 && value < distance * .8), 'must travel between stops')
    assert.ok(overshoot > .12 && overshoot <= maximum, JSON.stringify({ distance, overshoot }))
    assert.ok(frames.every(frame => frame.inside && Math.abs(frame.center - frame.fill) <= 1 &&
      Math.abs(frame.center - frame.visualCenter) < .1))
    if (jump) assert.ok(frames.some(frame => frame.visualScale >= 1.06))
    assert.ok(Math.abs(progress.at(-1) - distance) <= 1)
  }
  const writes = () => page.evaluate(() => window.settingWrites())
  await waitForCenter(first.x, true)
  const railHeight = (await panel.locator('.reasoning-track').boundingBox()).height
  const thumbHeight = (await thumb.boundingBox()).height
  assert.ok(Math.abs(railHeight - 31) < .1)
  assert.ok(Math.abs(thumbHeight / railHeight - 26 / 24) < .002)
  await page.mouse.move(first.x + 30, first.y)
  await page.mouse.move(first.x, first.y)
  await waitForThumbScale(1.075)
  assert.ok((await thumbFace.boundingBox()).height > thumbHeight)
  await page.mouse.move(first.x + thumbHeight / 2 + 1, first.y)
  await waitForThumbScale(1)
  await page.mouse.move(first.x, first.y)
  await page.mouse.down()
  await page.mouse.move(between, first.y, { steps: 8 })
  await waitForCenter(between)
  assert.ok(Math.abs((await fill.boundingBox()).x + (await fill.boundingBox()).width - between) < 1)
  assert.equal(await panel.locator('.reasoning-value').innerText(), '低')
  assert.equal(await writes(), 0)
  await traceRebound(() => page.mouse.up(), between, second.x)
  await check(alpha, '低')
  assert.equal(await writes(), 1)
  await screenshot('reasoning-rebound-rail.png')

  await page.mouse.move(second.x, second.y)
  await page.mouse.down()
  await page.mouse.move(between, second.y)
  assert.ok(Math.abs(await thumbCenter() - between) < 1)
  const pointerId = await page.evaluate(() => window.lastPointer)
  await scale.dispatchEvent('pointercancel', { pointerId })
  await page.mouse.up()
  await waitForCenter(second.x, true)
  assert.equal(await writes(), 1)
  await slider.press('ArrowRight')
  await check(alpha, '中')
  assert.equal(await slider.getAttribute('aria-valuetext'), '中')
  const third = await stop('medium')
  await waitForCenter(third.x, true)
  await page.mouse.move(first.x, first.y)
  await page.mouse.down()
  assert.ok(Math.abs(await thumbCenter() - third.x) < 1, 'track press should keep the previous position')
  await traceRebound(() => page.mouse.up(), third.x, first.x, 2.1, true)
  await check(alpha, '高')
  await traceRebound(() => page.mouse.click(third.x, third.y), first.x, third.x, 2.1, true)
  await check(alpha, '中')
  await page.mouse.click(third.x, third.y)
  assert.equal(await scale.evaluate(node => node.getAnimations().length), 0, 'same stop must not shake')
  await page.mouse.move(third.x, third.y)
  await page.mouse.down()
  await page.mouse.move(third.x - 6, third.y)
  await waitForCenter(third.x - 6)
  await waitForThumbScale(1.075)
  await traceRebound(() => page.mouse.up(), third.x - 6, third.x, .45)
  await waitForThumbScale(1)
  await page.waitForFunction(() => !document.querySelector('.reasoning-thumb-face').getAnimations().length)
  await page.mouse.move(third.x - 8, third.y)
  assert.equal(await thumbFace.evaluate(node => node.getAnimations().length), 0)
  await page.mouse.move(third.x - 25, third.y)
  await page.mouse.move(third.x, third.y)
  await waitForThumbScale(1.075)
  await page.evaluate(() => {
    document.addEventListener('pointerup', () => {
      const rail = document.querySelector('.reasoning-scale')
      window.effortAtRelease = Number(getComputedStyle(rail).getPropertyValue('--oc-reasoning-progress'))
      window.scaleAtRelease = Number(getComputedStyle(rail.querySelector('.reasoning-thumb-face')).scale)
    }, true)
  })
  await page.mouse.click(first.x, first.y)
  await page.waitForFunction(() => {
    const rail = document.querySelector('.reasoning-scale')
    const value = Number(getComputedStyle(rail).getPropertyValue('--oc-reasoning-progress'))
    return value > .18 && value < .85
  })
  await page.mouse.click(second.x, second.y)
  await check(alpha, '低')
  assert.ok(await scale.evaluate(node => {
    const first = node.getAnimations()[0]?.effect.getKeyframes()[0]
    return Math.abs(Number(first?.['--oc-reasoning-progress']) - window.effortAtRelease) < .001
  }), 'rapid clicks must start at the currently displayed position')
  assert.ok(await thumbFace.evaluate(node => {
    const first = node.getAnimations()[0]?.effect.getKeyframes()[0]
    return Math.abs(Number(first?.scale) - window.scaleAtRelease) < .002
  }), 'rapid clicks must continue from the currently displayed scale')
  await waitForCenter(second.x, true)
  await chooseEffort('high')
  await check(alpha, '高')
  await page.waitForFunction(() => {
    const rail = document.querySelector('.reasoning-scale')
    const value = Number(getComputedStyle(rail).getPropertyValue('--oc-reasoning-progress'))
    return value > .1 && value < .45
  })
  const regrab = await thumbCenter()
  await page.mouse.move(regrab, first.y)
  await page.mouse.down()
  await page.evaluate(() => {
    document.addEventListener('pointermove', () => {
      const box = document.querySelector('.reasoning-thumb').getBoundingClientRect()
      window.effortBeforeRegrab = box.left + box.width / 2
    }, { capture: true, once: true })
  })
  await page.mouse.move(regrab + 6, first.y)
  assert.ok(Math.abs(await thumbCenter() - await page.evaluate(() => window.effortBeforeRegrab) - 6) < 1)
  await page.mouse.up()
  await chooseEffort('high')
  await waitForCenter(first.x, true)
  await switchModel(beta)
  await check(beta, '服务商默认')
  await chooseEffort('low')
  await check(beta, '低')
  await switchModel(alpha)
  await check(alpha, '高')
  await page.reload()
  await check(alpha, '高')
  await switchModel(beta)
  await check(beta, '低')
  await screenshot('reasoning-slider-desktop.png')
  await openModels()
  assert.equal(await panel.locator('.model-option[aria-pressed="true"]').innerText(), beta.name + '\n✓')
  await page.waitForFunction(() => window.modelViewTransitions.includes('height'))
  assert.ok(await modelList.locator('.model-option[aria-pressed="true"]').evaluate(button => button === document.activeElement))
  await screenshot('reasoning-model-list.png')
  await page.keyboard.press('Escape')
  assert.ok(await modelChooser.evaluate(button => button === document.activeElement))
  await page.keyboard.press('Escape')

  await chat.locator('.history-item').filter({ hasText: historical.title }).click()
  await check(alpha, '中')
  await send(alpha, 'medium', historical.id)
  await newChat.click()
  await check(alpha, '高')

  await page.goto(origin + '/?copilot')
  await page.getByRole('complementary', { name: '工作区 Copilot' }).waitFor()
  await check(alpha, '高')
  await switchModel(beta)
  await check(beta, '低')
  await verifyCenter()
  assert.ok(await panel.evaluate(node => {
    const box = node.getBoundingClientRect()
    return box.left >= 12 && box.right <= window.innerWidth - 12 && box.top >= 12
  }))

  await page.goto(origin)
  await check(alpha, '高')
  await openSettings()
  const reset = panel.getByRole('button', { name: '恢复默认' })
  assert.equal((await reset.textContent()).trim(), '')
  assert.equal(await reset.locator('svg').count(), 1)
  await panel.locator('.choose-model').focus()
  await page.keyboard.press('Shift+Tab')
  assert.ok(await reset.evaluate(button => button === document.activeElement))
  const timeOrigin = await page.evaluate(() => performance.timeOrigin)
  await page.keyboard.press('Enter')
  await check(alpha, '服务商默认')
  assert.equal(await page.evaluate(() => performance.timeOrigin), timeOrigin)
  assert.ok(await reset.isDisabled())
  assert.deepEqual(await page.evaluate(key => JSON.parse(localStorage.getItem(key)), alphaKey),
    { reasoning: '', thinking_budget: 0 })
  await page.reload()
  await check(alpha, '服务商默认')
  await send(alpha, '')
  await newChat.click()
  await switchModel(beta)
  await check(beta, '低')
  await page.keyboard.press('Escape')
  await send(beta, 'low')

  await newChat.click()
  await switchModel(models[2])
  assert.equal(await slider.count(), 0)
  await panel.locator('.reasoning-modes').getByRole('radio', { name: '高', exact: true }).press('Space')
  await check(models[2], '高')
  const budget = panel.getByRole('spinbutton', { name: '思考预算 tokens' })
  await budget.fill('2048')
  await page.evaluate(() => window.dispatchEvent(new Event('resize')))
  assert.equal(await budget.inputValue(), '2048')
  await budget.press('Tab')
  await check(models[2], '思考预算 2,048 tokens')
  await switchModel(models[3])
  assert.equal(await slider.count(), 0)
  await check(models[3], '服务商默认')
  const numeric = panel.getByRole('spinbutton', { name: '数值强度' })
  await numeric.fill('42')
  await page.evaluate(() => window.dispatchEvent(new Event('resize')))
  assert.equal(await numeric.inputValue(), '42')
  await numeric.press('Tab')
  await check(models[3], '数值强度 42')
  await screenshot('reasoning-numeric-effort.png')

  const touch = await page.context().newCDPSession(page)
  await touch.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 })
  await page.setViewportSize({ width: 390, height: 780 })
  await switchModel(models[4])
  await verifyCenter(true)
  await chooseEffort('low')
  await check(models[4], '低')
  await screenshot('reasoning-long-model-mobile.png')
  await switchModel(beta)
  await check(beta, '低')
  await openSettings()
  await verifyCenter()
  const mobileBox = await page.locator('.oc-model-settings').boundingBox()
  assert.ok(mobileBox.x >= 11 && mobileBox.x + mobileBox.width <= 379, JSON.stringify(mobileBox))
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  const mobileFirst = await stop('medium')
  const mobileMiddle = await stop('high')
  const mobileLast = await stop('low')
  const mobileBetween = mobileFirst.x + (mobileLast.x - mobileFirst.x) * 0.64
  const touchEvent = (type, points) => touch.send('Input.dispatchTouchEvent', { type, touchPoints: points })
  await waitForCenter(mobileLast.x, true)
  await touchEvent('touchStart', [mobileLast])
  await touchEvent('touchMove', [{ x: mobileBetween, y: mobileLast.y }])
  await waitForCenter(mobileBetween)
  await traceRebound(() => touchEvent('touchEnd', []), mobileBetween, mobileMiddle.x)
  await check(beta, '高')
  await waitForThumbScale(1)
  assert.equal(await thumbFace.evaluate(node => node.getAnimations().length), 0)
  await chooseEffort('low')
  await waitForCenter(mobileLast.x, true)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  assert.equal(await thumb.evaluate(node => getComputedStyle(node).transitionDuration), '0s')
  await clickAt(trigger)
  await panel.waitFor({ state: 'hidden' })
  await trigger.click()
  await panel.waitFor()
  assert.equal(await page.locator('.oc-model-settings').evaluate(node => getComputedStyle(node).transitionDuration), '0s')
  await openModels()
  assert.equal(await panel.locator('.settings-views').evaluate(node => getComputedStyle(node).transitionDuration), '0s')
  await page.keyboard.press('Escape')
  await touchEvent('touchStart', [mobileLast])
  await touchEvent('touchMove', [{ x: mobileBetween, y: mobileLast.y }])
  await waitForCenter(mobileBetween)
  await touchEvent('touchEnd', [])
  await check(beta, '高')
  assert.equal(await scale.evaluate(node => node.getAnimations().length), 0)
  assert.equal(await thumbFace.evaluate(node => node.getAnimations().length), 0)
  await waitForCenter((await stop('high')).x, true)
  await screenshot('reasoning-slider-mobile.png')
  await touch.send('Emulation.setTouchEmulationEnabled', { enabled: false })
  await page.setViewportSize({ width: 1260, height: 840 })
  await page.emulateMedia({ reducedMotion: 'no-preference' })

  const recording = process.env.OPSCAIRN_REASONING_RECORDING
  if (recording) await recordDemo(recording)

  actor = '42'
  await page.reload()
  await check(alpha, '服务商默认')
  await switchModel(beta)
  await check(beta, '服务商默认')

  actor = '41'
  await page.evaluate(([alpha, beta]) => {
    localStorage.setItem(alpha, 'invalid JSON')
    localStorage.setItem(beta, JSON.stringify({ reasoning: 'ultra', thinking_budget: 0 }))
  }, [alphaKey, betaKey])
  await page.reload()
  await check(alpha, '服务商默认')
  await switchModel(beta)
  await check(beta, '服务商默认')
  await page.evaluate(key => {
    localStorage.setItem(key, JSON.stringify({ reasoning: 'high', thinking_budget: 0 }))
  }, alphaKey)
  await page.addInitScript(() => {
    const getItem = Storage.prototype.getItem
    const setItem = Storage.prototype.setItem
    Storage.prototype.getItem = function (key) {
      if (key.startsWith('opscairn.ai.reasoning.')) throw new DOMException('Storage unavailable', 'SecurityError')
      return getItem.call(this, key)
    }
    Storage.prototype.setItem = function (key, value) {
      if (key.startsWith('opscairn.ai.reasoning.')) throw new DOMException('Storage unavailable', 'SecurityError')
      return setItem.call(this, key, value)
    }
  })
  await page.reload()
  await check(alpha, '服务商默认')
  await chooseEffort('high')
  await check(alpha, '高')
  await page.reload()
  await check(alpha, '服务商默认')
  const configured = {
    ...models[0], model: 'example', base_url: 'https://example.org/v1', cache_mode: 'default', max_context_tokens: 128000,
  }
  await page.route('**/api/settings', route => route.fulfill({ json: [{ key: 'ai.approval_review_model_id' }] }))
  await page.route('**/api/settings/web-search', route => route.fulfill({ json: { configured: false, max_results: 10, version: '1' } }))
  await page.route('**/api/ai/models?manage=1', route => route.fulfill({ json: [configured] }))
  await page.route('**/api/ai/models/10', route => {
    Object.assign(configured, route.request().postDataJSON())
    return route.fulfill({ json: { id: configured.id } })
  })
  await page.goto(origin + '/?models')
  const dialog = page.getByRole('dialog')
  const cache = dialog.getByRole('switch', { name: '显式缓存断点' })
  const edit = page.locator('.model-edit-action').first()
  await edit.click()
  await cache.waitFor({ state: 'attached' })
  assert.equal(await cache.isChecked(), false)
  const cacheKey = dialog.getByRole('switch', { name: '会话缓存键' })
  const ttl = page.getByRole('combobox', { name: '缓存有效期' })
  assert.equal(await cacheKey.isChecked(), false)
  await dialog.getByText('prompt_cache_key', { exact: true }).click()
  const lifetime = dialog.locator('.el-select__wrapper').filter({ has: ttl })
  assert.match(await lifetime.innerText(), /供应商默认/)
  await lifetime.click()
  await page.getByRole('option', { name: '12h' }).click()
  const threshold = dialog.getByRole('spinbutton', { name: '自动压缩阈值' })
  assert.equal(await threshold.inputValue(), '90')
  await threshold.fill('65')
  await threshold.blur()
  await dialog.getByText('显式缓存断点', { exact: true }).click()
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await dialog.waitFor({ state: 'hidden' })
  assert.equal(configured.cache_mode, 'responses-explicit')
  await edit.click()
  await cache.waitFor({ state: 'attached' })
  assert.equal(await cache.isChecked(), true)
  assert.equal(configured.use_prompt_cache_key, true)
  assert.equal(configured.prompt_cache_ttl, '12h')
  assert.match(await lifetime.innerText(), /12h/)
  await lifetime.click()
  await page.getByRole('option', { name: '30m' }).click()
  assert.match(await lifetime.innerText(), /30m/)
  assert.equal(await cacheKey.isChecked(), true)
  assert.equal(configured.compaction_percent, 65)
  assert.equal(await threshold.inputValue(), '65')
  const protocol = dialog.locator('.el-select__wrapper').filter({ has: page.getByRole('combobox', { name: '调用格式' }) })
  await protocol.click()
  await page.getByRole('option', { name: 'Chat Completions' }).click()
  await cache.waitFor({ state: 'detached' })
  assert.equal(await ttl.count(), 0)
  assert.equal(await cacheKey.isChecked(), false)
  await protocol.click()
  await page.getByRole('option', { name: 'Anthropic' }).click()
  await cacheKey.waitFor({ state: 'detached' })
  assert.equal(await ttl.count(), 0)
  await protocol.click()
  await page.getByRole('option', { name: 'Responses' }).click()
  await cache.waitFor({ state: 'attached' })
  assert.equal(await cache.isChecked(), false)
  assert.deepEqual(errors, [])
  console.log('Per-account and per-model reasoning, reload, explicit default, history, Copilot, send and fallbacks passed.')
} finally {
  await browser?.close()
  await server.close()
}
