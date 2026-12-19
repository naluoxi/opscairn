import assert from 'node:assert/strict'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, reducedMotion: 'reduce' })
  const reporting = { id: '1', name: '报表库', database: 'reports' }
  const archive = { id: '2', name: '归档库', database: 'archive' }
  let connections = [reporting, archive]
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', (route) => {
    const path = new URL(route.request().url()).pathname
    const fixtures = {
      '/api/gateways': [],
      '/api/auth/me': { id: '1', username: 'tester', role: 'admin', enabled: true, locale: 'zh-CN' },
      '/api/account/appearance': { version: '0', media: {} },
      '/api/settings/watermark': { value: { enabled: false } },
      '/api/databases': connections.map((item) => ({
        ...item, engine: 'postgres', address: 'example.test', port: 5432, username: 'reader', version: 'configuration-revision',
      })),
    }
    if (Object.hasOwn(fixtures, path)) return route.fulfill({ json: fixtures[path] })
    return route.fulfill({ status: 404, json: {} })
  })
  await page.goto(new URL('/databases', server.resolvedUrls.local[0]).href)
  const trigger = (item) => page.getByRole('button', { name: item.name + ' 更多操作', exact: true })
  const details = page.locator('#database-test-details')
  async function start(item, keyboard = false) {
    let capture
    const request = new Promise((resolve) => { capture = resolve })
    await page.route(`**/api/databases/${item.id}/test`, (route) => capture(route), { times: 1 })
    const button = trigger(item)
    if (keyboard) await button.press('Enter')
    else await button.click()
    const menu = page.locator('#' + await button.getAttribute('aria-controls'))
    const test = menu.getByRole('menuitem', { name: '测试连接' })
    if (keyboard) await test.press('Enter')
    else await test.click()
    await menu.waitFor({ state: 'hidden' })
    return request
  }

  const first = await start(reporting)
  const second = await start(archive)
  await page.getByRole('button', { name: '正在测试 归档库' }).click({ force: true })
  await second.fulfill({ json: { ok: true, server_version: '17.3' } })
  await details.getByText('17.3', { exact: true }).waitFor()
  await first.fulfill({ json: { ok: true, server_version: '15.2' } })
  await trigger(reporting).locator('.connection-success').waitFor()
  assert.equal(await details.getByText('archive', { exact: true }).isVisible(), true)
  assert.equal(await details.getByText('15.2', { exact: true }).count(), 0)
  await page.keyboard.press('Escape')
  await details.waitFor({ state: 'hidden' })

  const legacy = await start(reporting, true)
  await legacy.fulfill({ json: { ok: true } })
  await details.getByText('reports', { exact: true }).waitFor()
  assert.equal(await details.getByText('版本', { exact: true }).count(), 0)
  assert.equal(await trigger(reporting).evaluate((element) => element === document.activeElement), true)
  await page.keyboard.press('Tab')
  await details.waitFor({ state: 'hidden' })

  const oldArchive = await start(archive)
  const renamed = { ...archive, name: '新归档库', database: 'new_archive' }
  connections = [renamed]
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await trigger(renamed).waitFor()
  assert.equal(await trigger(renamed).locator('.connection-success').count(), 0)
  const newArchive = await start(renamed)
  const complete = page.waitForResponse((response) => response.url().endsWith('/api/databases/2/test'))
  await oldArchive.fulfill({ json: { ok: true, server_version: '13.9' } })
  await complete
  await page.getByRole('button', { name: '正在测试 新归档库' }).waitFor()
  assert.equal(await details.count(), 0)
  await newArchive.fulfill({ json: { ok: true, server_version: '16.4' } })
  await details.getByText('16.4', { exact: true }).waitFor()
  assert.equal(await details.getByText('new_archive', { exact: true }).isVisible(), true)
  await page.keyboard.press('Escape')
  await details.waitFor({ state: 'hidden' })
  const driver = { engine: 'postgres', licenses: [], executable: false, can_download: true }
  await page.route('**/api/database-drivers', route => route.fulfill({ json: [
    { ...driver, id: 'pg1', version: '1', status: 'missing', can_download: false },
    { ...driver, id: 'pg2', version: '2', status: 'missing' },
    { ...driver, id: 'pg3', version: '3', status: 'installed' },
  ] }))
  await trigger(renamed).click()
  await page.getByRole('menuitem', { name: '编辑连接' }).click()
  const form = page.getByRole('dialog', { name: '编辑数据库连接' })
  const feedback = form.locator('.driver-feedback')
  async function chooseDriver(label) {
    await form.locator('.driver-selection .el-select').click()
    await page.getByRole('option', { name: label }).click()
  }
  await chooseDriver('JDBC 1')
  assert.deepEqual(await feedback.allTextContents(), ['管理端尚未配置驱动保存目录。'])
  await chooseDriver('JDBC 2')
  assert.equal(await feedback.count(), 0)
  await chooseDriver('JDBC 3')
  assert.deepEqual(await feedback.allTextContents(), ['此连接暂时无法执行 SQL。'])
  await chooseDriver('内置驱动')
  await form.getByRole('button', { name: '关闭', exact: true }).last().click()
  await form.waitFor({ state: 'hidden' })

  const updating = await start(renamed)
  await updating.fulfill({ status: 503, json: { code: 'agent_updating' } })
  await page.getByRole('dialog').getByText(/Agent 正在升级/).waitFor()
  console.log('Passed database connection result visibility, targeting, keyboard and refresh regressions')
} finally {
  await browser?.close()
  await server.close()
}
