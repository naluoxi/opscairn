// Run with TestExecutionBrowserFixture and its OPSCAIRN_EXECUTION_BROWSER_FILE.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const { username, password } = JSON.parse(await readFile(process.env.OPSCAIRN_EXECUTION_BROWSER_FILE))
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  const origin = server.resolvedUrls.local[0].slice(0, -1)
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const headers = { Origin: origin }
  const pages = []
  const errors = []
  let id
  for (const mobile of [false, true]) {
    const context = await browser.newContext({
      baseURL: origin,
      viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 920 },
      isMobile: mobile, hasTouch: mobile,
    })
    const page = await context.newPage()
    pages.push(page)
    page.setDefaultTimeout(12000)
    page.on('pageerror', error => errors.push(error.message))
    const login = await context.request.post('/api/auth/login', { headers, data: { username, password } })
    assert.equal(login.status(), 200)
    if (!id) {
      const models = await (await context.request.get('/api/ai/models')).json()
      const response = await context.request.post('/api/ai/conversations', { headers, data: { model_id: models[0].id } })
      assert.equal(response.status(), 201)
      id = (await response.json()).id
    }
    await page.goto('/ai/' + id)
    await page.locator('.composer textarea').waitFor()
  }

  const [desktop, phone] = pages
  const send = async (page, text) => {
    const input = page.locator('.composer textarea')
    await input.fill(text)
    await input.press('Control+Enter')
  }
  const both = check => Promise.all(pages.map(check))
  const reply = (page, text) => page.locator('.assistant-content').getByText(text).first()
  await desktop.locator('.composer textarea').fill('保留本地草稿')
  await send(phone, '跨端等待')
  await both(page => page.locator('.pending-decisions .approve').waitFor())
  await both(page => page.getByText('跨端等待', { exact: true }).first().waitFor())
  await desktop.locator('.pending-decisions .approve').click()
  await both(page => page.locator('.task-trigger').waitFor())
  await both(page => reply(page, '跨端任务已启动').waitFor())
  assert.equal(await desktop.locator('.composer textarea').inputValue(), '保留本地草稿')
  console.log('Phone to desktop: message, approval, background task, answer and local draft passed.')

  await desktop.locator('.task-trigger').click()
  await desktop.locator('.background-task-card li button').click()
  await both(page => page.locator('.execution-pill .execution-spinner').waitFor({ state: 'hidden' }))
  await desktop.keyboard.press('Escape')
  console.log('Desktop stop updated both browsers.')

  await send(desktop, '跨端回复')
  await both(page => reply(page, '正在跨端同步').waitFor())
  assert.equal(await reply(phone, '跨端同步成功').isVisible(), false)
  await both(page => reply(page, '跨端同步成功').waitFor())
  assert.deepEqual(errors, [])
  console.log('Desktop to phone: partial stream and completed answer passed.')
} finally {
  await browser?.close()
  await server.close()
}
