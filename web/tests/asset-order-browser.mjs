import assert from 'node:assert/strict'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ viewport: { width: 1440, height: 860 } })
  page.setDefaultTimeout(6500)
  const writes = []
  const fixtures = {
    '/api/auth/me': { id: '7', username: 'tester', role: 'user', enabled: true, locale: 'zh-CN' },
    '/api/account/appearance': { version: '0', media: {} },
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/asset-groups': [{ id: '1', name: 'North' }],
    '/api/hosts': ['A', 'B', 'C', 'D'].map((name, i) => ({
      host_id: String(i + 1), name, group_id: i === 1 ? null : '1', address: 'example.test',
      description: i === 1 ? '' : 'A longer row with a description',
    })),
    '/api/databases': ['Reports', 'Archive', 'Reports 2'].map((name, i) => ({
      id: String(i + 1), name, engine: 'postgres', database: 'sample', address: 'example.test', port: 5432, username: 'reader',
    })),
  }
  let status = 204
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const req = route.request()
    const path = new URL(req.url()).pathname
    if (req.method() === 'PUT' && path.startsWith('/api/account/preferences/asset-order/')) {
      writes.push({ kind: path.split('/').at(-1), ...req.postDataJSON() })
      return route.fulfill({ status })
    }
    return route.fulfill({ json: fixtures[path] ?? [] })
  })
  const handles = page.locator('.asset-order-handle')
  const hostNames = page.locator('.asset-name')
  const dbNames = page.locator('.database-row-name')
  const goto = path => page.goto(new URL(path, server.resolvedUrls.local[0]).href)
  async function drag(from, to) {
    await handles.nth(from).hover()
    const { x, width } = await handles.nth(from).boundingBox()
    const { y, height } = await handles.nth(to).boundingBox()
    await page.mouse.down()
    await page.mouse.move(x + width / 2, y + height / 2)
    await page.locator('.oc-lifted').waitFor()
  }

  await goto('/assets')
  await page.locator('.group-name', { hasText: 'North' }).click()
  await hostNames.nth(1).filter({ hasText: 'C' }).waitFor()
  assert.deepEqual(await hostNames.allTextContents(), ['A', 'C', 'D'])
  const neighbour = hostNames.nth(1)
  const start = (await neighbour.boundingBox()).y
  await drag(0, 2)
  await page.waitForFunction(y => document.querySelectorAll('.asset-name')[1].getBoundingClientRect().y < y - 10, start)
  assert.equal(writes.length, 0, 'other rows move before release, without saving')
  assert.deepEqual(await hostNames.allTextContents(), ['A', 'C', 'D'])
  await page.keyboard.press('Escape')
  await page.mouse.up()
  await page.locator('.oc-reordering').waitFor({ state: 'detached' })
  assert.equal(writes.length, 0)
  assert.ok(Math.abs((await neighbour.boundingBox()).y - start) < 1)
  await drag(0, 2)
  await page.mouse.up()
  await handles.nth(2).and(page.locator('.is-saved')).waitFor()
  assert.deepEqual(writes, [{ kind: 'hosts', account_id: '7', before: ['1', '2', '3', '4'], after: ['3', '2', '4', '1'] }])
  await page.locator('.group-link').first().click()
  await hostNames.nth(3).waitFor()
  assert.deepEqual(await hostNames.allTextContents(), ['C', 'B', 'D', 'A'])

  await page.emulateMedia({ reducedMotion: 'reduce' })
  await goto('/databases')
  await page.locator('.oc-search input').fill('Reports')
  await dbNames.nth(1).filter({ hasText: 'Reports 2' }).waitFor()
  await handles.nth(1).press('ArrowUp')
  await handles.first().and(page.locator('.is-saved')).waitFor()
  assert.deepEqual(writes[1], { kind: 'databases', account_id: '7', before: ['1', '2', '3'], after: ['3', '2', '1'] })
  assert.equal(await handles.first().evaluate(el => el === document.activeElement), true)
  await page.locator('.oc-search input').fill('')
  assert.deepEqual(await dbNames.allTextContents(), ['Reports 2', 'Archive', 'Reports'])

  status = 500
  await handles.first().press('ArrowDown')
  await page.getByText('无法保存顺序', { exact: true }).waitFor()
  assert.deepEqual(await dbNames.allTextContents(), ['Reports 2', 'Archive', 'Reports'], 'roll back a failed update')
  assert.equal(await handles.first().and(page.locator('.is-failed')).count(), 1)
  await goto('/databases')
  status = 409
  await handles.first().press('ArrowDown')
  await page.getByText(/列表已变化/).waitFor()
  await dbNames.first().filter({ hasText: /^Reports$/ }).waitFor()
  assert.equal(writes.length, 4, 'do not replay stale writes')
  await page.setViewportSize({ width: 390, height: 844 })
  fixtures['/api/hosts'][0].name = 'long-hostname-'.repeat(6)
  await goto('/assets')
  await hostNames.first().waitFor()
  assert.equal(await page.locator('.table-heading').isVisible(), false)
  assert.ok((await hostNames.first().boundingBox()).height > 44)
  assert.equal(await page.locator('.app-main').evaluate(el => el.scrollWidth <= el.clientWidth), true)
  for (const element of [handles.first(), page.locator('.asset-connection-action').first()]) {
    const box = await element.boundingBox()
    assert.ok(box.width >= 44 && box.height >= 44)
  }
  console.log('Asset order preview, cancellation, filtering, keyboard, rollback and conflict checks passed.')
} finally {
  await browser?.close()
  await server.close()
}
