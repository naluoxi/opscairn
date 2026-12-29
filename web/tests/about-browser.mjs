import assert from 'node:assert/strict'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ reducedMotion: 'reduce' })
  const user = { id: '1', role: 'admin', username: 'tester', enabled: true, locale: 'zh-CN' }
  const stable = 'v1.0.0'
  const prerelease = 'v1.1.0-rc.2'
  const info = {
    current: 'v0.9.0', current_tag: 'v0.9.0', status: 'ready', stable, prerelease,
    stable_update: true, prerelease_update: true, notify_tags: [stable],
  }
  const fixtures = {
    '/api/auth/me': user,
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/account/appearance': { version: '1', media: {} },
    '/api/about': info,
  }
  let fail = false
  const external = []
  page.on('request', request => {
    if (request.url().startsWith('https:')) external.push(request.url())
  })
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (fail && path === '/api/about') return route.fulfill({ status: 503, json: {} })
    return route.fulfill({ json: fixtures[path] ?? [] })
  })

  const trigger = page.locator('.user-menu-trigger')
  const item = page.locator('[data-menu-command="about"]')
  const dots = page.locator('.user-update-dot:visible')
  const dialog = page.getByRole('dialog')
  async function menu(unread) {
    const ready = user.role === 'admin' ? page.waitForResponse('**/api/about') : Promise.resolve()
    await page.goto(new URL('/assets', server.resolvedUrls.local[0]).href)
    await ready
    await trigger.click()
    await item.waitFor()
    assert.equal(await dots.count(), unread ? 2 : 0)
  }
  async function open(updates) {
    const response = page.waitForResponse('**/api/about')
    await item.click()
    await response
    await dialog.waitFor()
    await page.locator('.user-menu-trigger .user-update-dot').waitFor({ state: 'hidden' })
    assert.equal(await dialog.locator('.version-update').count(), updates)
    assert.equal(await dialog.locator('a[target="_blank"][rel~="noopener"]').count(), 6)
    assert.equal(await dialog.getByRole('link', { name: 'LICENSE' }).getAttribute('href'),
      'https://github.com/naluoxi/opscairn/blob/main/LICENSE')
  }
  const seen = () => page.evaluate(() => Object.keys(localStorage).filter(k => k.startsWith('opscairn.about.seen.')).map(k => localStorage[k]).sort())

  await menu(true)
  assert.deepEqual(await seen(), [])
  await page.keyboard.press('Escape')
  await menu(true)
  await open(2)
  assert.deepEqual(await seen(), [stable, prerelease])
  await page.keyboard.press('Escape')
  await dialog.waitFor({ state: 'hidden' })
  await trigger.click()
  await item.waitFor()
  assert.equal(await dots.count(), 0)
  await menu(false)
  await open(2)
  info.prerelease = 'v1.1.0-rc.3'
  await menu(false) // A new RC does not notify a stable build.
  info.stable = 'v1.0.1'
  info.notify_tags = [info.stable]
  await menu(true)
  fail = true
  await item.click()
  await dialog.getByText('未知').first().waitFor()
  assert.deepEqual(await seen(), [stable, prerelease])
  fail = false
  await menu(true)
  await open(2)
  assert.deepEqual(await seen(), [info.stable, info.prerelease])
  user.id = '2'
  await menu(true)
  user.role = 'user'
  await menu(false)
  await open(0) // Even an admin-shaped fixture cannot surface member badges.
  assert.deepEqual(await seen(), [info.stable, info.prerelease])
  assert.deepEqual(external, [])
  console.log('About menu, local read state, refresh, failed lookup, account isolation, links and role checks passed.')
} finally {
  await browser?.close()
  await server.close()
}
