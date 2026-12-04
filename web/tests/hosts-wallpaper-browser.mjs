// At this width the host table scrolls horizontally but has not switched to cards.
import assert from 'node:assert/strict'
import { createServer } from 'vite'
import { canvasFixture } from './appearance-media-fixtures.mjs'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ viewport: { width: 1060, height: 900 }, reducedMotion: 'reduce' })
  const wallpaper = await canvasFixture(page)
  const id = '99b70218-eaf7-4556-a26f-16967bd1b363'
  const url = '/api/account/appearance/media/' + id
  const fixtures = {
    '/api/auth/me': { id: '1', role: 'admin', username: 'tester', enabled: true, locale: 'en-US' },
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/account/appearance': {
      version: '1', page_mask_opacity: 50, page_text_opacity: 100,
      media: { page: { id, url, media_type: 'image/png' } },
    },
    '/api/asset-groups': [],
    '/api/hosts': [{
      host_id: '1', name: 'Inspection host', address: '192.0.2.11',
      online: true, agent_id: 'agent-1', ssh_count: 1,
    }],
  }
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === url) return route.fulfill({ contentType: wallpaper.mimeType, body: wallpaper.buffer })
    return route.fulfill({ json: fixtures[path] ?? [] })
  })
  const assetsUrl = new URL('/assets', server.resolvedUrls.local[0]).href
  async function languageMenuInterior() {
    const trigger = page.getByTestId('language-trigger')
    await trigger.click()
    const menu = page.getByRole('menu').and(page.locator('#' + await trigger.getAttribute('aria-controls')))
    await menu.waitFor()
    await page.mouse.move(0, 0)
    await page.evaluate(() => document.fonts.ready)
    const { x, y, width, height } = await menu.boundingBox()
    // Leave the rounded corners and shadow out of the comparison.
    const image = await page.screenshot({
      clip: { x: x + 10, y: y + 8, width: width - 20, height: height - 16 },
      animations: 'disabled',
    })
    await page.keyboard.press('Escape')
    await menu.waitFor({ state: 'hidden' })
    return image
  }

  const appearance = fixtures['/api/account/appearance']
  const media = appearance.media
  appearance.media = {}
  await page.goto(assetsUrl)
  const themedMenu = await languageMenuInterior()
  appearance.media = media
  for (const mask of [0, 50, 100]) {
    appearance.page_mask_opacity = mask
    await page.goto(assetsUrl)
    const table = page.locator('html.personal-page-wallpaper .el-table')
    await table.getByRole('columnheader', { name: 'Actions' }).waitFor()
    assert.ok((await languageMenuInterior()).equals(themedMenu), 'floating menu should keep its no-wallpaper theme')
    const scroll = table.locator('.el-table__body-wrapper .el-scrollbar__wrap')
    const row = table.locator('tbody tr').first()
    const fixed = row.locator('.el-table-fixed-column--right')
    const bounds = await fixed.boundingBox()
    assert.ok(bounds)
    assert.ok(await scroll.evaluate(el => el.scrollWidth > el.clientWidth))
    await scroll.hover()
    await page.mouse.wheel(16, 0)
    await page.waitForFunction(el => el.scrollLeft > 0, await scroll.elementHandle())
    assert.equal((await fixed.boundingBox()).x, bounds.x)
    // Sample empty pixels on each side of the sticky seam over the same wallpaper quadrant.
    const sample = x => page.screenshot({ clip: { x: Math.round(x), y: Math.round(bounds.y) + 2, width: 4, height: 2 } })
    await page.mouse.move(0, 0)
    const actions = await sample(bounds.x + 18)
    const data = await sample(bounds.x - 18)
    assert.ok(actions.equals(data), 'fixed and scrolling cells should paint the same tint')
    if (mask === 0) {
      await table.evaluate(el => { el.style.visibility = 'hidden' })
      const canvas = await sample(bounds.x + 18)
      await table.evaluate(el => { el.style.removeProperty('visibility') })
      assert.ok(actions.equals(canvas), 'minimum mask should reveal the actual wallpaper inside Actions')
    }
    for (const hover of [false, true]) {
      if (hover) await fixed.hover()
      else await page.mouse.move(0, 0)
      await page.evaluate(() => document.fonts.ready)
      const actual = await fixed.screenshot({ animations: 'disabled' })
      // The covered connection-method cell must contribute no pixels to Actions.
      const behind = row.locator('td').nth(-2)
      const coveredBounds = await behind.boundingBox()
      assert.ok(coveredBounds && coveredBounds.x + coveredBounds.width > bounds.x)
      await behind.evaluate(el => { el.style.visibility = 'hidden' })
      const uncovered = await fixed.screenshot({ animations: 'disabled' })
      await behind.evaluate(el => { el.style.removeProperty('visibility') })
      assert.ok(actual.equals(uncovered), 'scrolling cell shows through fixed actions')
    }
  }
  console.log('Passed 1060px English wallpaper host table scrolling and hovered fixed actions, plus solid language menu at all three masks')
} finally {
  await browser?.close()
  await server.close()
}
