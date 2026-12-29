// Serve the production build and synthetic API responses inside Playwright.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const { firefox, chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const dist = process.env.OPSCAIRN_MONITOR_TEST_DIST ?? fileURLToPath(new URL('../dist', import.meta.url))
const screenshots = process.env.OPSCAIRN_MONITOR_TEST_SCREENSHOTS
const measureOnly = process.env.OPSCAIRN_MONITOR_TEST_MEASURE_ONLY === '1'
const name = ['Proxmox Lab', 'Storage Lab', '华东测试节点', '华南演示节点', '长名称资产用于验证窄卡的多行显示']
const icons = ['proxmox', 'dsm', 'alibaba-cloud', 'azure', 'debian']
const resources = [
  [8.2, 35.9, 9.5], [4.0, 39.4, 13.5], [2.3, 36.7, 22.8], [0.5, 43.2, 38.8], [72.6, 61.2, 44.3],
]
const hosts = name.map((name, index) => ({
  host_id: String(index + 1), name, address: 'demo-node-' + (index + 1) + '.example.test',
  icon_key: icons[index], agent_id: 'fixture-agent-' + index, online: true,
  latest_metric: {
    cpu_usage: resources[index][0], memory_usage: resources[index][1], disk_usage: resources[index][2],
    details: {
      system: {
        platform: ['Debian', 'Linux', 'Debian', 'Alpine', 'Synthetic Enterprise Linux Workstation'][index],
        platform_version: ['13.8', '', '12.14', '3.22', '2026'][index],
        architecture: 'amd64',
      },
      process_count: 54 + index * 17,
      network_uplinks: { recv_rate: 2500 + index * 3100, send_rate: 16000 + index * 4100 },
    },
  },
}))
const nodes = hosts.map((host, index) => ({
  key: 'fixture-node-' + index, name: host.name, icon: host.icon_key, online: true,
  cpu: resources[index][0], memory: resources[index][1], disk: resources[index][2],
  ...host.latest_metric.details.network_uplinks,
}))
const wallpaper = '<svg xmlns="http://www.w3.org/2000/svg" width="1440" height="820"><rect width="100%" height="100%" fill="#b8d8e3"/><circle cx="1120" cy="145" r="400" fill="#86c0c1"/><circle cx="520" cy="670" r="430" fill="#c4cbef"/></svg>'
const routes = {
  '/api/hosts': [{ ...hosts[3], online: false }, hosts[1], hosts[0], { ...hosts[4], online: false }, hosts[2]],
  '/api/alerts/active-hosts': ['1', '3', '5'],
  '/api/alerts/events': { items: [{ host_id: '1' }, { host_id: '3' }] },
  '/api/account/appearance': { version: '0', media: {} },
  '/api/settings/watermark': { value: { enabled: false } },
  '/api/public/monitor': {
    nodes, totals: { online: nodes.length, bytes_sent: '946700333056', bytes_recv: '658482126848',
      send_rate: 47394, recv_rate: 62116 },
    wallpapers: { desktop: 'fixture-desktop', mobile: 'fixture-mobile' },
  },
}
const privateRows = {
  heading: '.monitor-card-heading', name: '.monitor-name', address: '.monitor-card-heading .oc-cell-secondary',
  status: '.monitor-card-status', platform: '.monitor-platform', architecture: '.monitor-platform span:last-child',
  cpu: '.resource-row:first-child .el-progress-bar__outer',
  disk: '.resource-row:last-child .el-progress-bar__outer', tail: '.monitor-extra',
}
const publicRows = { label: 'span', value: 'strong', track: '.resource-track' }

async function readRows(locator, selectors) {
  return locator.evaluateAll((elements, selectors) => elements.map(element => {
    const box = (node) => {
      const { x, y, width, height } = node.getBoundingClientRect()
      const style = getComputedStyle(node)
      const range = document.createRange()
      range.selectNodeContents(node)
      const textRects = [...range.getClientRects()]
      const textHeight = textRects.length ? Math.max(...textRects.map(rect => rect.bottom)) -
        Math.min(...textRects.map(rect => rect.top)) : 0
      return { x, y, width, height, lineHeight: style.lineHeight, textHeight,
        scrollWidth: node.scrollWidth, clientWidth: node.clientWidth }
    }
    return { box: box(element), ...Object.fromEntries(Object.entries(selectors).map(([key, selector]) =>
      [key, box(element.querySelector(selector))])) }
  }), selectors)
}

async function annotate(page, lines) {
  await page.evaluate((lines) => {
    for (const { x, y, width } of lines) {
      const line = document.createElement('div')
      line.setAttribute('aria-hidden', 'true')
      Object.assign(line.style, { position: 'fixed', pointerEvents: 'none', zIndex: 1000,
        left: x + 'px', top: y + 'px', width: width + 'px', borderTop: '1px dashed #cf3249' })
      document.body.append(line)
    }
  }, lines)
}

function aligned(rows, keys, prefix) {
  for (const key of keys) {
    const positions = rows.map(row => row[key].y)
    assert.ok(Math.max(...positions) - Math.min(...positions) <= 0.1, prefix + ' ' + key + ': ' + positions)
  }
}

async function verify(browser, locale, viewport) {
  const page = await browser.newPage({ locale, viewport, timezoneId: 'UTC', reducedMotion: 'reduce' })
  const desktop = viewport.width > 1000
  const engine = browser.browserType().name()
  try {
    await page.clock.setFixedTime(new Date('2026-12-05T12:00:00Z'))
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      if (url.origin !== 'http://monitor.test') return route.abort()
      const path = url.pathname
      if (path === '/api/auth/me') {
        return route.fulfill({ json: { id: '1', username: 'fixture', role: 'admin', enabled: true, locale } })
      }
      if (Object.hasOwn(routes, path)) return route.fulfill({ json: routes[path] })
      if (path.startsWith('/api/public/monitor/wallpaper/')) {
        return route.fulfill({ contentType: 'image/svg+xml', body: wallpaper })
      }
      if (path.startsWith('/assets/')) return route.fulfill({ path: join(dist, path) })
      if (path === '/api/hosts/2/metrics') {
        return route.fulfill({ json: { points: [{ at: '2026-12-05T11:45:00Z', resolution: 3, values: { cpu: 4 } }] } })
      }
      if (path === '/dashboard' || path === '/status' || path === '/monitoring/2') return route.fulfill({ path: join(dist, 'index.html') })
      return route.fulfill({ status: 404, json: {} })
    })

    await page.goto('http://monitor.test/dashboard')
    const dashboard = page.locator('.monitor-card')
    await dashboard.last().waitFor()
    await page.locator('.monitor-alert').first().waitFor()
    await page.evaluate(() => document.fonts.ready)
    const cards = await readRows(dashboard, privateRows)
    const firstRow = cards.filter(card => card.box.y === cards[0].box.y)
    if (screenshots || measureOnly) {
      console.log(JSON.stringify({ engine, locale, page: 'dashboard', firstRow, last: cards.at(-1) }))
    }
    if (screenshots && desktop && engine === 'firefox') {
      const x = firstRow[0].box.x + 7
      const width = firstRow.at(-1).box.x + firstRow.at(-1).box.width - x - 7
      await annotate(page, ['name', 'address', 'platform', 'cpu', 'disk', 'tail'].map(key =>
        ({ x, y: firstRow[0][key].y - 1, width })))
      await page.screenshot({ path: join(screenshots, 'dashboard.png'), animations: 'disabled' })
    }

    const cardIds = () => dashboard.evaluateAll(cards => cards.map(card => card.dataset.monitorId))
    assert.deepEqual(await cardIds(), ['2', '1', '3', '4', '5'], 'online first, preserving personal order regardless of alerts')
    const search = page.locator('.dashboard-toolbar input')
    await search.fill('Lab')
    assert.deepEqual(await cardIds(), ['2', '1'])
    await search.clear()
    await page.locator('.asset-status-offline').click()
    await dashboard.locator('.monitor-connection.online').first().waitFor({ state: 'detached' })
    assert.deepEqual(await cardIds(), ['4', '5'])
    const chip = page.locator('.status-chip')
    const main = page.locator('.app-main')
    const offset = () => main.evaluate(el => el.scrollTop)
    if (desktop) {
      assert.equal(await chip.count(), 0)
      assert.equal(await offset(), 0)
    } else {
      await chip.waitFor()
      const assets = page.locator('.dashboard-assets')
      await page.waitForFunction(() => document.activeElement === document.querySelector('.dashboard-assets'))
      const top = (await assets.boundingBox()).y - (await main.boundingBox()).y
      assert.ok(top >= 0 && top <= 20, 'show filtered assets below the header')
      const before = await offset()
      await chip.click()
      await dashboard.nth(4).waitFor()
      assert.equal(await offset(), before, 'clearing the status keeps the list in place')
      await search.fill('no-match')
      await page.locator('.asset-status-alerting').click()
      await chip.waitFor()
      await assets.locator('.oc-collection-state').waitFor()
      await chip.click()
      assert.equal(await search.inputValue(), 'no-match')
      await search.clear()
      await dashboard.nth(4).waitFor()
      assert.deepEqual(await cardIds(), ['2', '1', '3', '4', '5'])
    }

    await page.goto('http://monitor.test/monitoring/2')
    const trend = page.locator('.history-content .metric-chart').first()
    await trend.waitFor()
    const info = page.locator('.detail-grid')
    assert.equal(await page.locator('.metric-summary').isVisible(), !desktop)
    assert.equal((await trend.boundingBox()).y < (await info.boundingBox()).y, !desktop)
    assert.equal(await main.evaluate(el => el.scrollWidth <= el.clientWidth), true)
    await page.goto('http://monitor.test/status')
    const publicCards = page.locator('.public-card')
    await publicCards.last().waitFor()
    await page.evaluate(async () => {
      await document.fonts.ready
      await document.querySelector('.public-wallpaper img').decode()
    })
    const metrics = await Promise.all((await publicCards.all()).map(card =>
      readRows(card.locator('.node-resource'), publicRows)))
    if (screenshots || measureOnly) {
      console.log(JSON.stringify({ engine, locale, page: 'public', firstCard: metrics[0] }))
    }
    if (screenshots && desktop && engine === 'firefox') {
      await annotate(page, metrics.flatMap(columns => ['value', 'track'].map(key => ({
        x: columns[0][key].x - 4, y: columns[0][key].y - 1,
        width: columns.at(-1)[key].x + columns.at(-1)[key].width - columns[0][key].x + 8,
      }))))
      await page.screenshot({ path: join(screenshots, 'public-monitor.png'), animations: 'disabled' })
    }

    if (!measureOnly) {
      if (desktop) {
        assert.ok(firstRow.length >= 3, 'mixed-script assets load in a common row')
        for (const y of new Set(cards.map(card => card.box.y))) {
          aligned(cards.filter(card => card.box.y === y), Object.keys(privateRows), 'Dashboard same-row coordinates')
        }
      } else {
        const last = cards.at(-1)
        assert.ok(last.name.height > parseFloat(last.name.lineHeight), 'long asset names wrap on narrow cards')
        assert.ok(last.platform.height > last.architecture.height, 'long platform and architecture wrap on narrow cards')
        assert.ok(last.platform.y >= last.heading.y + last.heading.height, 'wrapped headings stay above platform')
        assert.ok(last.cpu.y >= last.platform.y + last.platform.height, 'wrapped platform stays above the bars')
      }
      for (const columns of metrics) {
        aligned(columns, Object.keys(publicRows), 'Public card resource coordinates')
        assert.ok(columns.every(({ label }) => label.scrollWidth <= label.clientWidth), 'resource labels fit their columns')
      }
      if (!desktop) {
        assert.ok(metrics[0][1].label.textHeight > metrics[0][0].label.textHeight, 'the long memory label can wrap')
      }
    }
  } finally {
    await page.close()
  }
}

if (screenshots) await mkdir(screenshots, { recursive: true })
for (const kind of [firefox, chromium]) {
  const browser = await kind.launch()
  try {
    await verify(browser, 'zh-CN', { width: 1440, height: 910 })
    await verify(browser, 'de-DE', { width: 300, height: 820 })
  } finally {
    await browser.close()
  }
}
console.log(measureOnly ? 'Recorded monitor card layout' : 'Passed monitor card layout in Firefox and Chromium')
