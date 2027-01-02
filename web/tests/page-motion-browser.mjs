// Exercise the console with synthetic responses. Keep the first response pending
// until the loading state has actually been rendered.
import assert from 'node:assert/strict'
import { createServer } from 'vite'
import { panelBootstrap } from '../fixtures/panel.mjs'

const playwright = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const engine = process.env.OPSCAIRN_BROWSER ?? 'chromium'
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
const host = { host_id: '1', group_id: '42', name: 'Demo host', agent_id: 'agent-1', online: true, smart_enabled: false }
const fixtures = {
  ...panelBootstrap,
  '/api/auth/me': { id: '1', username: 'tester', role: 'admin', enabled: true, locale: 'en-US' },
  '/api/asset-groups': [{ id: '42', parent_id: null, name: 'East' }],
  '/api/hosts': [host],
  '/api/hosts/1/metrics': { points: [] },
  '/api/users': [{ id: '1', username: 'tester', role: 'admin', enabled: true }],
  '/api/memories': { items: [], next_offset: null },
  '/api/databases': [{
    id: '3', name: 'Catalog', engine: 'postgres', address: '192.0.2.10',
    port: 5432, database: 'demo', username: 'demo', access: 'read_only',
  }],
  '/api/dashboard/storage': {
    database: { used_bytes: '12582912' },
    personal_space: { state: 'ready', used_bytes: '4096', capacity_bytes: '1048576' },
  },
  '/api/dashboard/traffic': {
    start: '2025-12-31T00:05:00Z', end: '2026-01-01T00:05:00Z',
    points: [{
      at: '2026-01-01T00:05:00Z', resolution: 300,
      values: { net_uplink_send: 10, net_uplink_recv: 20 },
      maximum: { net_uplink_send: 30, net_uplink_recv: 60 },
      network_bytes: { sent: '3000', received: '6000', complete: true, interval_start: '2026-01-01T00:00:00Z' },
    }],
    ranking: [{ host_id: '1', sent: '3000', received: '6000' }],
  },
  '/api/alerts/events': { items: [] },
}

function observeMotion() {
  const seen = new WeakSet()
  window.motions = []
  window.overlaps = []
  window.shared = []
  window.publicLayers = []
  // Read both snapshots while marked. The outgoing node is gone by animation start.
  new MutationObserver(() => {
    const node = document.querySelector('[data-public-node][data-oc-shared]')
    if (!node) return
    const card = node.matches('.public-card')
    const panel = card ? node : node.querySelector('.detail-metrics')
    const name = el => getComputedStyle(el).viewTransitionName
    const metrics = [...node.querySelectorAll('[data-public-metric]')].map(name)
    window.publicLayers.push([
      card ? 'overview' : name(node.querySelector('.detail-hero')),
      name(panel), name(node.querySelector('h1, h3')), ...metrics,
    ])
  }).observe(document, { subtree: true, attributeFilter: ['data-oc-shared'] })
  window.userWidths = []
  function sample() {
    if (location.pathname === '/users') {
      const row = document.querySelector('.app-main .el-table__row')
      if (row) window.userWidths.push(Array.from(row.cells, cell => cell.offsetWidth))
    }
    for (const animation of document.getAnimations()) {
      if (seen.has(animation)) continue
      seen.add(animation)
      const effect = animation.effect
      if (/^::view-transition-group\(oc-(monitor|public)-/.test(effect.pseudoElement)) {
        const easing = getComputedStyle(document.documentElement, effect.pseudoElement).animationTimingFunction
        window.shared.push([effect.pseudoElement, effect.getTiming().duration, easing])
      }
      if (animation.animationName === 'oc-crossfade') {
        const { duration, direction } = effect.getTiming()
        const easing = getComputedStyle(document.documentElement, effect.pseudoElement).animationTimingFunction
        const scrollport = !!document.querySelector('.app-main[data-oc-snapshot="incoming"]')
        window.overlaps.push([effect.pseudoElement, duration, easing, direction, scrollport])
      }
      if (!/^oc-(leave|reveal)-/.test(animation.id)) continue
      window.motions.push({
        id: animation.id,
        view: effect.target.parentElement.matches('.app-main'),
        target: effect.target.classList[0],
        board: document.querySelector('.public-card') ? 'overview' : document.querySelector('.detail-hero') ? 'detail' : '',
        surfaceOpacity: getComputedStyle(effect.target.closest('.app-main, .standalone-workspace, .public-monitor')).opacity,
        duration: effect.getTiming().duration,
        easing: effect.getTiming().easing,
        opacity: effect.getKeyframes().map(frame => Number(frame.opacity)),
        transform: getComputedStyle(effect.target).transform,
      })
    }
    requestAnimationFrame(sample)
  }
  requestAnimationFrame(sample)
}

async function expectMotion(page, { reduced, initial, target, boards, shared } = {}) {
  if (!reduced) await page.waitForFunction(() => window.motions.some(event => event.id.startsWith('oc-reveal-')))
  await page.waitForFunction(() => !document.getAnimations().some(a => /^oc-(leave|reveal)-/.test(a.id)))
  await page.waitForFunction(() => !document.documentElement.classList.contains('oc-crossfade'))
  const { events, overlaps, panels, publicLayers, supported } = await page.evaluate(() => ({
    events: window.motions.splice(0),
    overlaps: window.overlaps.splice(0),
    panels: window.shared.splice(0),
    publicLayers: window.publicLayers.splice(0),
    supported: !!document.startViewTransition,
  }))
  const smoothstep = 'cubic-bezier(0.333, 0, 0.667, 1)'
  const crossfade = 'cubic-bezier(0.2, 0, 0.8, 1)'
  const scrollport = !target && !boards
  assert.deepEqual(overlaps.sort(), supported && !initial && !reduced ? [
    ['::view-transition-new(oc-incoming)', 120, crossfade, 'normal', scrollport],
    ['::view-transition-old(oc-outgoing)', 120, crossfade, 'reverse', scrollport],
  ] : [])
  const parts = boards ? ['cpu', 'disk', 'icon', 'memory', 'name', 'panel', 'state'] : ['icon', 'name', 'panel']
  const prefix = boards ? 'oc-public' : 'oc-monitor'
  assert.deepEqual(panels.sort(), supported && shared && !reduced
    ? parts.map(part => [`::view-transition-group(${prefix}-${part})`, 380, 'cubic-bezier(0.2, 0, 0, 1)'])
    : [])
  assert.deepEqual(publicLayers, supported && boards && shared && !reduced
    ? boards.map(board => [
      board === 'overview' ? 'overview' : 'oc-public-hero',
      'oc-public-panel', 'oc-public-name', 'oc-public-cpu', 'oc-public-memory', 'oc-public-disk',
    ])
    : [])
  assert.equal(await page.locator('.oc-crossfade, [data-oc-snapshot], [data-oc-shared]').count(), 0)
  if (reduced) return assert.deepEqual(events, [])
  const kind = target ? 'content' : 'page'
  const expected = [
    ['oc-leave-' + kind, 150, [1, 0.65]],
    ['oc-reveal-' + kind, 200, [0.65, 1]],
  ]
  assert.deepEqual(events.map(e => [e.id, e.duration, e.opacity]), initial ? expected.slice(1) : expected)
  if (boards) assert.deepEqual(events.map(event => event.board), boards)
  for (const event of events) {
    assert.equal(event.easing, smoothstep, event.id)
    assert.equal(event.surfaceOpacity, '1', 'page background must remain opaque')
    if (target) assert.equal(event.target, target)
    else if (!boards) assert.ok(event.view, 'only the view inside the scrollport should fade')
    assert.equal(event.transform, 'none')
  }
}

async function verify(browser, width, reduced) {
  const page = await browser.newPage({
    viewport: { width, height: 850 }, reducedMotion: reduced ? 'reduce' : 'no-preference',
  })
  page.setDefaultTimeout(12000)
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  await page.addInitScript(observeMotion)
  const dashboard = Promise.withResolvers()
  let hosts = Promise.withResolvers()
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path.startsWith('/api/dashboard/')) await dashboard.promise
    if (path === '/api/hosts' && hosts) await hosts.promise
    if (page.url().includes('/settings/') && !(path in fixtures)) {
      return route.fulfill({ status: 503, json: { message: 'Unavailable' } })
    }
    return route.fulfill({ json: fixtures[path] ?? [] })
  })

  async function navigate(path) {
    if (width === 390) await page.locator('button[aria-controls="app-navigation"]').click()
    await page.locator(`.sidebar-link[href="${path}"]`).click()
  }

  try {
    const origin = server.resolvedUrls.local[0]
    await page.goto(new URL('/dashboard', origin).href)
    const card = page.locator('.monitor-card')
    await page.locator('.asset-status-message').waitFor()
    const positions = () => page.evaluate(() => {
      const top = selector => document.querySelector(selector).getBoundingClientRect().top
      return {
        network: top('#dashboard-network-title'),
        ranking: top('#dashboard-ranking-title'),
        alerts: top('#dashboard-alerts-title'),
        assets: top('.dashboard-toolbar'),
      }
    })
    const beforeData = await positions()
    hosts.resolve()
    await card.waitFor()
    await expectMotion(page, { reduced, initial: true })
    assert.deepEqual(await positions(), beforeData, 'asset status labels must have room before counts arrive')
    dashboard.resolve()
    await page.locator('.storage-row').nth(1).waitFor()
    await page.locator('.dashboard-network .network-mode').waitFor()
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
    assert.deepEqual(await positions(), beforeData, 'dashboard titles and lower panels must stay in place')
    hosts = Promise.withResolvers()
    await card.click()
    const mask = page.locator('.monitor-detail > .el-loading-mask')
    await mask.waitFor()
    if (reduced) {
      assert.equal(await mask.evaluate(el => getComputedStyle(el).transitionDuration), '0s')
      assert.equal(await mask.locator('.circular').evaluate(el => getComputedStyle(el).animationName), 'none')
    }
    // The page enters while the API is still pending. The result must not replay it.
    await expectMotion(page, { reduced })
    hosts.resolve()
    await page.locator('.monitor-host-title').waitFor()
    await mask.waitFor({ state: 'detached' })
    assert.deepEqual(await page.evaluate(() => window.motions), [])
    await page.locator('.history-range .el-radio-button').nth(1).click()
    await expectMotion(page, { reduced, target: 'history-content' })
    await page.goBack()
    await card.waitFor()
    await expectMotion(page, { reduced, shared: true })

    // A fresh match animates both ways, keeping the selected card in view.
    const search = page.locator('.dashboard-toolbar input')
    await search.fill('Demo')
    await card.evaluate(el => el.scrollIntoView({ block: 'center' }))
    const originY = (await card.boundingBox()).y
    await card.click()
    await page.locator('.monitor-heading .host-icon').waitFor()
    await expectMotion(page, { reduced, shared: true })
    await navigate('/dashboard')
    await card.waitFor()
    await expectMotion(page, { reduced, shared: true })
    assert.equal(await search.inputValue(), 'Demo')
    assert.ok(Math.abs((await card.boundingBox()).y - originY) <= 1)

    // A ranking link to the very same host must use the ordinary route fade.
    await page.locator('.ranking-link').first().click()
    await page.locator('.monitor-host-title').waitFor()
    await expectMotion(page, { reduced })

    await navigate('/assets')
    await page.locator('.asset-layout .el-table__row').first().waitFor()
    await expectMotion(page, { reduced })
    if (width === 390) await page.locator('.group-toggle').click()
    await page.locator('.group-name').click()
    await expectMotion(page, { reduced, target: 'asset-content' })
    await page.locator('.group-name').click()
    await page.locator('.group-link').last().click()
    await expectMotion(page, { reduced, target: 'asset-content' })
    await page.locator('.group-link').first().click()
    await expectMotion(page, { reduced, target: 'asset-content' })
    await page.locator('.resource-tabs a[href="/databases"]').click()
    const row = page.locator('.database-row-name')
    await row.waitFor()
    await expectMotion(page, { reduced })
    const input = page.locator('.oc-search input')
    await input.fill('empty search')
    await page.locator('.oc-collection-state').waitFor()
    await input.clear()
    await row.waitFor()
    await Promise.all([
      page.waitForResponse(response => new URL(response.url()).pathname === '/api/databases'),
      page.locator('.oc-list-toolbar button').first().click(),
    ])
    await page.locator('[aria-busy="false"] .database-row-name').waitFor()
    await page.evaluate(() => new Promise(requestAnimationFrame))
    assert.deepEqual(await page.evaluate(() => window.motions), [], 'filter and refresh must not replay')
    if (width === 1440 && !reduced) {
      await navigate('/users')
      await page.waitForFunction(() => window.userWidths.length >= 3)
      await expectMotion(page)
      const widths = await page.evaluate(() => window.userWidths)
      for (const frame of widths) assert.deepEqual(frame, widths.at(-1), 'user columns must fit from the first frame')

      hosts = Promise.withResolvers()
      await navigate('/memories')
      await expectMotion(page)
      const search = page.locator('.oc-list-toolbar .oc-search')
      assert.ok(await search.isVisible(), 'memory toolbar must be visible while loading hosts')
      const beforeHosts = await search.boundingBox()
      hosts.resolve()
      await page.locator('[aria-busy="false"] > .oc-collection-state[role="status"]').waitFor()
      assert.equal((await search.boundingBox()).y, beforeHosts.y, 'loading hosts must not move memory search')
    }
    await navigate('/settings')
    await page.locator('#settings-security').waitFor()
    await expectMotion(page, { reduced })
    if (width === 390) {
      await page.locator('.settings-compact-navigation select').selectOption('terminal-settings')
    } else {
      await page.locator('[data-settings-link="terminal-settings"]').click()
    }
    await page.waitForURL('**/settings/terminal')
    await page.waitForFunction(() => {
      const chapter = document.querySelector('#settings-terminal')
      return Math.abs(chapter.parentElement.scrollTop - chapter.offsetTop) < 2
    })
    assert.deepEqual(await page.evaluate(() => window.motions), [], 'settings keeps the scrolling document')
    // Engines without native snapshots must still finish the original two fades.
    if (width === 390) await page.evaluate(() => Object.defineProperty(document, 'startViewTransition', { value: undefined }))
    await navigate('/dashboard')
    await card.waitFor()
    await expectMotion(page, { reduced })

    await page.goto(new URL('/workspace', origin).href)
    await page.locator('.terminal-workspace').waitFor()
    await page.evaluate(() => new Promise(requestAnimationFrame))
    assert.deepEqual(await page.evaluate(() => window.motions), [], 'workspace must not fade')
    assert.deepEqual(errors, [])
  } finally {
    dashboard.resolve()
    hosts?.resolve()
    await page.close()
  }
}

async function verifyPublicMonitor(browser) {
  const page = await browser.newPage({ viewport: { width: 390, height: 620 }, reducedMotion: 'no-preference' })
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  const gate = Promise.withResolvers()
  const history = Promise.withResolvers()
  await page.addInitScript(observeMotion)
  const wallpapers = { mobile: 'wall' }
  const node = { key: 'east', name: 'East', online: true, icon: 'linux', cpu: 12, memory: 25, disk: 75 }
  let nodes = [node]
  const detail = {
    ...node, load: [0.3, 0.4, 0.5],
    memory_capacity: { used: '2147483648', total: '8589934592' },
    disk_capacity: { used: '32212254720', total: '42949672960' },
  }
  let revoked = false
  let historyRequests = 0
  await page.route('**/api/public/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/wallpaper/wall')) {
      return route.fulfill({ contentType: 'image/svg+xml', body: '<svg xmlns="http://www.w3.org/2000/svg" width="300" height="500"/>' })
    }
    if (path.endsWith('/history')) {
      historyRequests++
      if (new URL(route.request().url()).searchParams.get('hours') === '6') await history.promise
      return route.fulfill({ json: { points: [], start: new Date(0), end: new Date(3600000) } })
    }
    if (path.endsWith('/nodes/east')) {
      await gate.promise
      if (revoked) return route.fulfill({ status: 404, json: {} })
      return route.fulfill({ json: { node: detail, wallpapers } })
    }
    return route.fulfill({ json: { nodes, totals: { online: nodes.length }, wallpapers } })
  })
  try {
    await page.goto(new URL('/status', server.resolvedUrls.local[0]).href)
    const card = page.locator('.public-card[data-public-node="east"]')
    const wallpaper = await page.locator('.public-wallpaper img').elementHandle()
    await wallpaper.evaluate(image => image.decode())
    await expectMotion(page, { initial: true, boards: ['overview'] })
    await card.click()
    await page.locator('.public-body[aria-busy="true"]').waitFor()
    assert.ok(await card.isVisible(), 'retain the current view while loading the destination')
    assert.deepEqual(await page.evaluate(() => window.motions), [], 'wait for data at full opacity')
    await page.locator('.public-brand').click()
    await page.locator('.public-body[aria-busy="false"]').waitFor()
    assert.ok(await card.isVisible(), 'returning to the current URL cancels the pending destination')
    const origin = await card.boundingBox()
    await card.click()
    await page.locator('.public-body[aria-busy="true"]').waitFor()
    gate.resolve()
    await page.locator('.detail-hero').waitFor()
    await expectMotion(page, { boards: ['overview', 'detail'], shared: true })
    // Load is inserted after CPU on the detail page. Match by metric, not position.
    const metric = key => page.locator(`[data-public-node="east"] [data-public-metric="${key}"]`).innerText()
    assert.match(await metric('cpu'), /12\.0%/)
    assert.match(await metric('memory'), /2\.0 GiB/)
    assert.match(await metric('disk'), /30\.0 GiB/)
    assert.ok(await wallpaper.evaluate(image => image.isConnected))
    const grid = page.locator('.trend-grid[aria-busy="false"]')
    await grid.waitFor()
    await page.locator('.metric-tabs button').nth(1).click()
    await expectMotion(page, { target: 'trend-grid' })
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
    const position = await page.evaluate(() => scrollY)
    assert.ok(position > 0)
    await page.locator('.public-range').selectOption('6')
    await page.locator('.trend-grid[aria-busy="true"]').waitFor()
    assert.equal(await page.evaluate(() => scrollY), position, 'loading another range should not collapse the chart')
    assert.deepEqual(await page.evaluate(() => window.motions), [])
    history.resolve()
    await grid.waitFor()
    await expectMotion(page, { target: 'trend-grid' })
    // New nodes arrived ahead of East while its detail was open.
    nodes = Array.from({ length: 7 }, (_, i) => i === 5 ? node : { ...node, key: 'other-' + i, name: 'Other' })
    await page.locator('.public-back').click()
    await card.waitFor()
    await expectMotion(page, { boards: ['detail', 'overview'], shared: true })
    assert.ok(Math.abs((await card.boundingBox()).y - origin.y) <= 1, 'restore the selected card after reordering')
    assert.match(await metric('memory'), /25\.0%/)
    assert.match(await metric('disk'), /75\.0%/)
    assert.ok(await wallpaper.evaluate(image => image.isConnected))
    await card.click()
    await page.locator('.detail-hero').waitFor()
    await expectMotion(page, { boards: ['overview', 'detail'], shared: true })
    await page.setViewportSize({ width: 390, height: 330 })
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
    assert.ok(await page.locator('.public-node-detail').evaluate(panel => panel.getBoundingClientRect().bottom <= 0))
    await page.goBack()
    await card.waitFor()
    await expectMotion(page, { boards: ['detail', 'overview'] })
    assert.ok((await card.boundingBox()).y < 330, 'keep the returning card visible after a resize')
    const previousRequests = historyRequests
    revoked = true
    await card.click()
    await page.locator('.board-message[role="alert"]').waitFor()
    assert.equal(await page.locator('.public-wallpaper, .public-card, .detail-hero').count(), 0)
    await page.evaluate(() => {
      window.dispatchEvent(new PageTransitionEvent('pagehide'))
      return new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))
    })
    assert.equal(historyRequests, previousRequests, 'hiding a revoked node must not restart its history request')
    assert.deepEqual(await page.evaluate(() => window.overlaps), [], 'never retain snapshots of unavailable content')
    assert.deepEqual(await page.evaluate(() => window.shared), [], 'never animate a revoked node')
    assert.deepEqual(errors, [])
  } finally {
    gate.resolve()
    history.resolve()
    await page.close()
  }
}

let browser
try {
  await server.listen()
  browser = await playwright[engine].launch({ executablePath: process.env['OPSCAIRN_' + engine.toUpperCase()] })
  for (const width of [1440, 390]) {
    await verify(browser, width, false)
    await verify(browser, width, true)
  }
  await verifyPublicMonitor(browser)
  console.log(engine, 'page motion passed: slow navigation, layout stability, history, groups, settings, workspace, public monitoring, refresh and reduced motion.')
} finally {
  await browser?.close()
  await server.close()
}
