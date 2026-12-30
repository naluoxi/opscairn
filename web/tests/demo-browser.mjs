// Run with the built demo preview. No route interception supplies any API responses.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const demo = new URL(process.env.OPSCAIRN_DEMO_URL ?? 'http://127.0.0.1:4176')
const site = process.env.OPSCAIRN_DEMO_SKIP_WEBSITE === '1'
  ? undefined
  : new URL(process.env.OPSCAIRN_WEBSITE_URL ?? 'http://127.0.0.1:4326')
const screenshots = process.env.OPSCAIRN_DEMO_TEST_SCREENSHOTS
const browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })

const errors = []
const forbidden = []
const allowedOrigins = [demo.origin, site?.origin]
let requests = 0

async function context(options) {
  const ctx = await browser.newContext({ reducedMotion: 'reduce', ...options })
  ctx.on('request', request => {
    const url = new URL(request.url())
    requests++
    if (!allowedOrigins.includes(url.origin) || url.pathname.startsWith('/api/')) forbidden.push(request.url())
  })
  ctx.on('page', page => {
    page.setDefaultTimeout(25000)
    page.on('pageerror', error => errors.push(error.message))
    page.on('console', message => {
      if (message.type() === 'error' || message.type() === 'warning') errors.push(message.text())
    })
    page.on('response', response => {
      if (response.status() >= 400) errors.push(`${response.status()} ${response.url()}`)
    })
    page.on('websocket', socket => forbidden.push(socket.url()))
  })
  return ctx
}

async function shot(page, name, locator) {
  if (!screenshots) return
  await mkdir(screenshots, { recursive: true })
  if (locator) await locator.screenshot({ path: join(screenshots, name + '.png') })
  else await page.screenshot({ path: join(screenshots, name + '.png'), fullPage: true })
}

const button = (page, name) => page.getByRole('button', { name, exact: typeof name === 'string' })
const link = (page, name) => page.getByRole('link', { name, exact: typeof name === 'string' })
const text = (page, label) => page.getByText(label, { exact: typeof label === 'string' })

async function openDemo(ctx, language) {
  const page = await ctx.newPage()
  if (!site) {
    await page.goto(new URL('/?lang=' + language, demo).href)
    return page
  }
  const chinese = language === 'zh-CN'
  await page.goto(new URL(chinese ? '/zh-cn/' : '/', site).href)
  const cta = link(page, chinese ? '体验交互演示' : 'Try interactive demo')
  const [popup] = await Promise.all([
    page.waitForEvent('popup'),
    chinese ? cta.tap() : cta.click(),
  ])
  await page.close()
  return popup
}

async function explore(page, label) {
  const menu = page.locator('.demo-menu')
  await menu.locator('summary').click()
  await link(menu, label).click()
}

async function assertRegionTheme(page, workspace) {
  await page.locator(workspace ? '.standalone-workspace' : '.app-shell').waitFor()
  await page.locator('.demo-bar').waitFor()
  const applied = await page.locator('html').evaluate(root => ({
    scheme: getComputedStyle(root).colorScheme,
    dark: root.classList.contains('dark'),
    workspace: root.classList.contains('workspace-theme'),
  }))
  assert.deepEqual(applied, {
    scheme: workspace ? 'dark' : 'light', dark: workspace, workspace,
  })
  assert.equal(await button(page, /Use (?:dark|light) theme|切换[深浅]色主题/).count(), 0)
}

async function assertDarkSurface(page, selector) {
  const panel = page.locator(selector + ':visible')
  await panel.waitFor()
  const rgba = await panel.evaluate(element => {
    // Normalize the computed CSS color, including Copilot's relative RGB value.
    const canvas = document.createElement('canvas')
    canvas.width = canvas.height = 1
    const pixel = canvas.getContext('2d')
    pixel.fillStyle = getComputedStyle(element).backgroundColor
    pixel.fillRect(0, 0, 1, 1)
    return Array.from(pixel.getImageData(0, 0, 1, 1).data)
  })
  assert.ok(rgba[3] === 255 && rgba.slice(0, 3).every(channel => channel < 64),
    `${selector} must have an opaque dark background, received ${rgba.join(', ')}`)
}

async function typeCommand(page, command, expected) {
  const terminal = page.locator('.xterm:visible')
  await terminal.locator('.xterm-screen').click()
  await page.keyboard.type(command)
  await page.keyboard.press('Enter')
  await terminal.locator('.xterm-rows').getByText(expected, { exact: typeof expected === 'string' }).first().waitFor()
}

async function send(page, message) {
  if (message) {
    await button(page, 'Stop reply').waitFor({ state: 'hidden' })
    await page.getByRole('textbox', { name: 'Message content' }).fill(message)
  }
  await button(page, 'Send message').click()
}

function workerRow(page) {
  return page.getByRole('row').filter({ has: button(page, 'sales-report-worker') })
}

async function dockerAction(page, action, state) {
  const row = workerRow(page)
  await button(row, action).click()
  await button(page.getByRole('dialog'), action).click()
  await row.getByText(state, { exact: true }).waitFor()
}

async function checkAlertFilters(page) {
  await link(page, 'Monitoring alerts').click()
  const table = page.getByRole('table', { name: 'Alert history' })
  const dataTimeout = table.getByRole('cell', { name: 'Agent data timeout', exact: true })
  const rootDisk = table.getByRole('cell', { name: 'Root disk usage', exact: true })
  await dataTimeout.waitFor()
  await rootDisk.waitFor()
  const rule = page.getByRole('combobox', { name: 'Alert rule' })
  await rule.click()
  await page.getByRole('option', { name: 'Root disk usage', exact: true }).click()
  await dataTimeout.waitFor({ state: 'hidden' })
  await rootDisk.waitFor()
  assert.equal(await dataTimeout.count(), 0)
  await rule.click()
  await page.getByRole('option', { name: 'CPU usage', exact: true }).click()
  // The fixture has no CPU incident. Filtering by CPU must show the empty state.
  await text(page, 'No matching results').waitFor()
  await button(page, 'Clear filters').click()
  await dataTimeout.waitFor()
  await rootDisk.waitFor()
  console.log('PASS root disk alert filter, empty CPU filter and reset')
}

async function checkConversationHistory(page) {
  const historyToggle = page.locator('#ai-history-toggle')
  await historyToggle.waitFor()
  if (await historyToggle.getAttribute('aria-expanded') === 'false') await historyToggle.click()
  const history = page.locator('.chat-history')
  const archived = 'Phase 5 archive sample'
  const active = 'Phase 5 active sample'
  for (const title of [archived, active]) {
    await button(history, 'New chat').click()
    await send(page, title)
    await button(history, title).waitFor()
    await button(page, 'Stop reply').waitFor({ state: 'hidden' })
  }
  const openActions = async () => {
    await button(history, archived).hover()
    await button(history, 'Session actions: ' + archived).click()
  }
  await openActions()
  await page.getByRole('menuitem', { name: 'Archive', exact: true }).click()
  await button(history, archived).waitFor({ state: 'hidden' })
  await button(history, active).waitFor()
  await button(history, 'Archived').click()
  await button(history, archived).waitFor()
  assert.equal(await button(history, active).count(), 0)

  const search = history.getByRole('textbox', { name: 'Search sessions' })
  await search.fill('pHase 5 ARCHIVE')
  await button(history, archived).waitFor()
  await search.fill(active)
  await text(history, 'No matching sessions').waitFor()
  // The page filters titles locally too. Check the Mock response to the Axios query separately.
  const matches = await page.evaluate(async active => {
    return Promise.all(['  ARCHIVE sample  ', active].map(async search => {
      const params = new URLSearchParams({ archived: 'true', limit: '50', search })
      const response = await fetch('/api/ai/conversations?' + params)
      if (!response.ok) throw new Error('Failed to search the Demo archive')
      return (await response.json()).items.map(item => item.title)
    }))
  }, active)
  assert.deepEqual(matches, [[archived], []])

  await search.clear()
  await openActions()
  await page.getByRole('menuitem', { name: 'Restore', exact: true }).click()
  await text(history, 'No archived sessions').waitFor()
  await button(history, 'Back to session').click()
  await button(history, archived).waitFor()
  await button(history, active).waitFor()
  await search.fill('ACTIVE sample')
  await button(history, active).waitFor()
  assert.equal(await button(history, archived).count(), 0)
  console.log('PASS AI archive, search, restore and mutually exclusive lists')
}

async function executeSQL(page, sql) {
  const editor = page.getByRole('textbox', { name: 'Editor content' })
  await editor.focus()
  await editor.press('ControlOrMeta+A')
  await page.keyboard.insertText(sql)
  await button(page, 'Execute SQL').click()
}

async function checkNullOrdering(page) {
  await button(page, 'Edit result').click()
  await button(page, 'Edit row 3 note').click()
  await page.locator('.grid-input textarea:visible').fill('')
  await button(page, 'Save changes').click()
  await button(page, 'Exit editing').click()

  const empty = ['1003', '']
  const plain = ['1001', 'Early access']
  const missing = ['1002', 'NULL']
  for (const [order, expected] of [
    ['note', [empty, plain, missing]],
    ['note DESC', [missing, plain, empty]],
    ['note ASC LIMIT 2', [empty, plain]],
    ['note DESC LIMIT 2', [missing, plain]],
  ]) {
    await executeSQL(page, "SELECT order_id, note FROM public.orders WHERE order_date <= '2026-11-26' ORDER BY " + order + ';')
    await page.waitForFunction(expected => {
      const rows = Array.from(document.querySelectorAll('.result-grid tbody tr'), row =>
        Array.from(row.cells).slice(1).map(cell => cell.textContent.trim()),
      )
      return JSON.stringify(rows) === JSON.stringify(expected)
    }, expected)
  }
  await executeSQL(page, 'SELECT * FROM public.orders ORDER BY order_id;')
  await page.getByRole('cell', { name: '1008', exact: true }).waitFor()
  console.log('PASS PostgreSQL default NULL ordering for ASC, DESC and LIMIT')
}

async function checkWorkspace(page) {
  const dialog = page.getByRole('dialog')
  await button(page, 'Connect Trailhead Books').click()
  await button(page, 'Execute SQL').waitFor()
  await assertRegionTheme(page, true)
  await page.locator('.monaco-editor.vs-dark:visible').waitFor()
  await assertDarkSurface(page, '.resource-panel')
  await assertDarkSurface(page, '.schema-sidebar')
  await page.getByTitle('public.orders', { exact: true }).click()
  await text(page, 'order_date').waitFor()
  await button(page, 'Orders').click()
  await button(page, 'Execute SQL').click()
  await text(page, 'Early access').waitFor()
  await checkNullOrdering(page)
  await button(page, 'Edit result').click()
  await button(page, 'Edit row 1 note').click()
  await button(page, 'Set to NULL').click()
  await button(page, 'Save changes').click()
  await page.getByRole('row').filter({ hasText: '1001' }).getByText('NULL', { exact: true }).waitFor()
  await button(page, 'Exit editing').click()
  await text(page, 'Manual commit').click()
  await button(page, 'Execute SQL').click()
  await text(page, '1001').waitFor()

  const editQuantity = async value => {
    await button(page, 'Edit result').click()
    await button(page, 'Edit row 1 quantity').click()
    await page.locator('.grid-input textarea:visible').fill(String(value))
    await button(page, 'Save changes').click()
    await page.getByRole('row').filter({ hasText: '1001' }).getByText(String(value), { exact: true }).first().waitFor()
    await button(page, 'Exit editing').click()
  }
  await editQuantity(22)
  await button(page, 'Roll back transaction').click()
  await button(dialog, 'Roll back').click()
  await button(page, 'Execute SQL').click()
  await page.getByRole('row').filter({ hasText: '1001' }).getByText('16', { exact: true }).waitFor()
  await editQuantity(21)
  await button(page, 'Commit transaction').click()
  await button(dialog, 'Commit').click()
  await text(page, 'Auto-commit').click()
  await button(page, 'Sales total').click()
  await button(page, 'Execute SQL').click()
  await page.getByRole('cell', { name: '61', exact: true }).waitFor()
  await button(page, 'Report snapshot').click()
  await button(page, 'Execute SQL').click()
  await page.getByRole('cell', { name: '43', exact: true }).waitFor()
  await button(page, 'Export result').click()
  const [csv] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('menuitem', { name: /^CSV/ }).click(),
  ])
  assert.match(csv.suggestedFilename(), /\.csv$/)
  await executeSQL(page, 'SELECT random();')
  await text(page, /The demo supports SELECT on orders and sales_report/).waitFor()
  await page.keyboard.press('Escape')
  await executeSQL(page, 'SELECT * FROM reporting.sales_report;')
  await page.getByRole('cell', { name: '43', exact: true }).waitFor()
  await button(page, 'Copilot').click()
  await assertDarkSurface(page, '.workspace-copilot')
  await button(page, 'Compare report and orders').click()
  await send(page)
  await text(page, '61 books').waitFor()
  await text(page, /differ within the reporting period/).waitFor()
  await button(page, 'Stop reply').waitFor({ state: 'hidden' })
  await shot(page, 'database-copilot')
}

async function checkHostOrder(page) {
  await page.locator('.group-name', { hasText: 'App & reporting' }).click()
  const rows = page.locator('.asset-name')
  await rows.nth(1).filter({ hasText: 'bookshop-reports' }).waitFor()
  const handles = page.locator('.asset-order-handle')
  await handles.nth(1).hover()
  const target = await handles.first().boundingBox()
  await page.mouse.down()
  await page.mouse.move(target.x + target.width / 2, target.y + target.height / 2)
  await page.locator('.oc-lifted').waitFor()
  await page.mouse.up()
  await page.locator('.asset-order-handle.is-saved').waitFor()
  await page.locator('.group-link').first().click()
  await rows.nth(5).waitFor()
  assert.deepEqual(await rows.allTextContents(), [
    'bookshop-reports', 'bookshop-db', 'bookshop-web', 'bookshop-storage', 'bookshop-staging', 'bookshop-index',
  ])
  await shot(page, 'demo-assets-reordered')

  const attempts = await page.evaluate(async () => {
    const { id } = await (await fetch('/api/auth/me')).json()
    const before = ['1', '2', '3', '4', '5', '6']
    const after = ['3', '2', '1', '4', '5', '6']
    const save = async (account_id, before, after, extra = {}) => {
      const response = await fetch('/api/account/preferences/asset-order/hosts', {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ account_id, before, after, ...extra }),
      })
      return [response.status, (await response.json()).code]
    }
    return [
      await save('1', after, before),
      await save(id, after, [...after.slice(1), '2']),
      await save(id, after, before, { user_id: '1' }),
      await save(id, before, after),
    ]
  })
  assert.deepEqual(attempts, [
    [403, 'access_denied'], [400, 'invalid_preferences'], [400, 'invalid_preferences'], [409, 'preferences_changed'],
  ])

  await explore(page, 'Dashboard')
  const cards = page.locator('.monitor-card .monitor-name')
  await cards.nth(5).waitFor()
  assert.deepEqual(await cards.allTextContents(), [
    'bookshop-reports', 'bookshop-db', 'bookshop-web', 'bookshop-storage', 'bookshop-index', 'bookshop-staging',
  ])
  await link(page, 'Assets').click()
  await rows.nth(5).waitFor()
}

async function desktop() {
  const ctx = await context({ viewport: { width: 1440, height: 930 }, colorScheme: 'light' })
  await ctx.addInitScript(origin => {
    if (location.origin === origin) localStorage.setItem('opscairn-demo.theme', 'light')
  }, demo.origin)
  try {
    const page = await openDemo(ctx, 'en-US')
    await page.waitForURL(demo.origin + '/dashboard')
    await page.locator('.breadcrumb').getByRole('heading', { name: 'Dashboard', exact: true }).waitFor()
    await page.locator('.dashboard > .overview-stats:first-child').waitFor()
    const assetStatus = page.locator('.overview-stats > .dashboard-asset-status:first-child')
    await assetStatus.locator('.asset-status-ring').waitFor()
    assert.deepEqual(await assetStatus.locator('.asset-status-counts button strong').allTextContents(), ['4', '1', '1'])
    assert.equal(await page.locator('.dashboard-alerts .asset-status-ring').count(), 0)
    await page.locator('.dashboard-asset-title [aria-label="6 visible assets"]').waitFor()
    await page.locator('.dashboard-network .chart-byte-tick').first().waitFor()
    assert.equal(await page.locator('.dashboard-network svg[role="img"] > path[stroke-dasharray]').count(), 2)
    assert.equal(await page.locator('.ranking-list li').count(), 5)
    assert.equal(await page.locator('.alert-preview li').count(), 2)
    assert.match(await page.locator('.dashboard-storage').innerText(), /Panel database\s+162\.0 MiB/)
    assert.match(await page.locator('.dashboard-storage').innerText(), /Personal space\s+268\.0 MiB \/ 1\.0 GiB/)
    assert.match(await page.locator('.monitor-card.no-sample').innerText(), /bookshop-index/)
    const offline = assetStatus.getByRole('button', { name: /^Offline/ })
    await offline.click()
    await page.locator('.monitor-card').filter({ hasText: 'bookshop-staging' }).waitFor()
    await page.locator('.monitor-card').nth(1).waitFor({ state: 'detached' })
    assert.equal(await offline.getAttribute('aria-pressed'), 'true')
    assert.equal(await page.locator('.monitor-card').count(), 1)
    assert.match(await page.locator('.monitor-card').innerText(), /bookshop-staging/)
    const alerting = assetStatus.getByRole('button', { name: /^Alerting/ })
    await alerting.click()
    await page.locator('.monitor-card').filter({ hasText: 'bookshop-reports' }).waitFor()
    assert.equal(await offline.getAttribute('aria-pressed'), 'false')
    assert.equal(await page.locator('.monitor-card').count(), 1)
    assert.match(await page.locator('.monitor-card').innerText(), /bookshop-reports/)
    await alerting.click()
    await page.locator('.monitor-card').nth(5).waitFor()
    assert.equal(await alerting.getAttribute('aria-pressed'), 'false')
    assert.equal(await page.locator('.monitor-card').count(), 6)
    assert.equal(await page.locator('html').getAttribute('lang'), 'en-US')
    const revision = page.locator('.demo-version')
    const commit = await revision.getAttribute('title')
    if (process.env.GITHUB_SHA) assert.equal(commit, process.env.GITHUB_SHA)
    if (commit) assert.match(commit, /^[a-f0-9]{40}$/)
    assert.equal(await revision.innerText(), commit ? commit.slice(0, 8) : 'local')
    await assertRegionTheme(page, false)
    await shot(page, 'demo-dashboard')
    await link(page, /bookshop-reports, Online, view monitoring details/).click()
    await page.waitForURL(demo.origin + '/monitoring/3')
    await text(page, 'TCP / UDP connection count').waitFor()
    assert.equal(await page.locator('.info-panel').getByText('29 / 5', { exact: true }).count(), 1)
    await text(page, 'Historical trends').waitFor()
    await assertRegionTheme(page, false)
    const network = page.locator('.history-content .metric-chart-dual-axis')
    await network.waitFor()
    assert.equal(await network.locator('.network-mode').count(), 0)
    await text(page, '6 hours').click()
    assert.equal(await page.getByRole('radio', { name: '6 hours' }).isChecked(), true)
    const mode = network.locator('.network-mode')
    await mode.waitFor()
    const paths = () => network.locator('svg[role="img"] > path').evaluateAll(lines => lines.map(line => line.getAttribute('d')))
    const mean = await paths()
    assert.equal(mean.length, 4)
    await mode.getByText('Peak', { exact: true }).click()
    const peak = await paths()
    assert.notDeepEqual(peak.slice(0, 2), mean.slice(0, 2))
    assert.deepEqual(peak.slice(2), mean.slice(2))
    await mode.getByText('Average', { exact: true }).click()
    assert.deepEqual(await paths(), mean)
    const monitoringActions = page.locator('.monitor-demo-actions')
    await monitoringActions.locator('a[href="/workspace/3"]').waitFor()
    const dockerForHost = monitoringActions.locator('a[href="/docker?host=3"]')
    await dockerForHost.waitFor()
    await shot(page, 'host-monitoring')
    await dockerForHost.click()
    await page.waitForURL(demo.origin + '/docker?host=3')
    await checkAlertFilters(page)
    await explore(page, 'AI assistant')
    await checkConversationHistory(page)
    await link(page, 'Assets').click()
    await text(page, 'App & reporting').first().waitFor()
    await text(page, 'bookshop-staging').waitFor()
    await checkHostOrder(page)
    await text(page, 'Data & storage').first().click()
    await button(page, 'bookshop-db').waitFor()
    assert.equal(await button(page, 'bookshop-web').isVisible(), false)

    const databaseHost = page.getByRole('row').filter({ has: button(page, 'bookshop-db') })
    await button(databaseHost, 'Connect').click()
    await page.waitForURL(demo.origin + '/workspace/2')
    await typeCommand(page, 'uname -a', /Linux bookshop-db/)
    const appHosts = page.locator('.resource-host .host-label').filter({ hasText: /^bookshop-(reports|web)$/ })
    assert.deepEqual(await appHosts.allTextContents(), ['bookshop-reports', 'bookshop-web'])
    await explore(page, 'Web terminal')
    await page.waitForURL(demo.origin + '/workspace/3')
    await typeCommand(page, 'pwd', '/home/demo')
    await typeCommand(page, 'whoami', 'demo')
    await typeCommand(page, 'ls', 'reports/  README.txt')
    await typeCommand(page, 'uname -a', /Linux bookshop-reports/)
    await typeCommand(page, 'uptime', /up 9 days/)
    await typeCommand(page, 'free -h', /Mem:/)
    await typeCommand(page, 'df -h', /Mounted on/)
    await typeCommand(page, 'not-a-demo-command', /This command is unavailable/)
    await page.keyboard.press('ArrowUp')
    await page.keyboard.press('Enter')
    await typeCommand(page, 'docker ps', /sales-report-worker/)
    await assertRegionTheme(page, true)
    await assertDarkSurface(page, '.resource-panel')
    await button(page, 'Status').click()
    await assertDarkSurface(page, '.status-panel')
    const diagnosticNetworks = page.locator('.status-panel .network-toggle')
    assert.equal(await diagnosticNetworks.getAttribute('aria-expanded'), 'false')
    await diagnosticNetworks.click()
    await page.locator('.status-panel .network-name').filter({ hasText: /^docker0\b/ }).waitFor()
    await button(page, 'Copilot').click()
    await assertDarkSurface(page, '.status-panel')
    await assertDarkSurface(page, '.workspace-copilot')
    await shot(page, 'terminal')

    await explore(page, 'Docker containers')
    await assertRegionTheme(page, false)
    let row = workerRow(page)
    await button(row, 'sales-report-worker').click()
    const dialog = page.getByRole('dialog')
    await text(dialog, /^a4c2e689d0f1[a-f0-9]{52}$/).waitFor()
    await page.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
    await button(row, 'Logs').click()
    await button(dialog, 'Read logs').click()
    await text(dialog, /Health check timed out/).waitFor()
    await page.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
    await dockerAction(page, 'Stop', 'Stopped')
    await explore(page, 'Web terminal')
    await typeCommand(page, 'docker ps', /report-api/)
    assert.equal(await page.locator('.xterm-rows').getByText(/sales-report-worker/).count(), 0)

    await explore(page, 'AI assistant')
    await button(page, 'Diagnose the report worker').click()
    await send(page)
    await text(page, /locate the report worker/).waitFor()
    assert.equal(await text(page, /is stopped, so it is not refreshing the report/).count(), 0)
    await button(page, /Query container status/).waitFor()
    await text(page, /is stopped, so it is not refreshing the report/).waitFor()
    await send(page, 'Check CPU and memory on bookshop-db')
    await text(page, /CPU .* memory .* disk/).waitFor()
    await send(page, 'Please request approval to restart the sales-report-worker container.')
    await button(page, 'Allow once').waitFor()
    await shot(page, 'approval-pending', page.locator('.pending-decisions'))
    await button(page, 'Deny').click()
    await text(page, /The restart did not run/).waitFor()
    await explore(page, 'Docker containers')
    row = workerRow(page)
    await row.getByText('Stopped', { exact: true }).waitFor()
    await dockerAction(page, 'Start', 'Running')
    await dockerAction(page, 'Stop', 'Stopped')
    await dockerAction(page, 'Restart', 'Running')
    await dockerAction(page, 'Stop', 'Stopped')
    await explore(page, 'AI assistant')
    await button(page, 'Request a container restart').click()
    await send(page)
    await button(page, 'Allow once').click()
    await text(page, 'running and healthy').waitFor()
    await explore(page, 'Docker containers')
    await workerRow(page).getByText('Running', { exact: true }).waitFor()
    await workerRow(page).getByText('Healthy', { exact: true }).waitFor()

    await link(page, 'Assets').click()
    await page.locator('a[href="/databases"]').click()
    const openDatabase = page.locator('.open-workspace[href="/workspace/database/21"]')
    await openDatabase.waitFor()
    assert.equal(await openDatabase.getAttribute('target'), null)
    await openDatabase.click()
    await page.waitForURL(demo.origin + '/workspace/database/21')
    await checkWorkspace(page)

    await button(page, 'Reset demo data').click()
    await page.waitForURL(demo.origin + '/dashboard')
    await page.locator('.monitor-card .monitor-name').first().filter({ hasText: 'bookshop-web' }).waitFor()
    await explore(page, 'Docker containers')
    await workerRow(page).getByText('Unhealthy', { exact: true }).waitFor()
    await page.reload()
    await workerRow(page).getByText('Unhealthy', { exact: true }).waitFor()
    await explore(page, 'Database workspace')
    await button(page, 'Connect Trailhead Books').click()
    await button(page, 'Sales total').click()
    await button(page, 'Execute SQL').click()
    await page.getByRole('cell', { name: '56', exact: true }).waitFor()
    await page.goto(new URL('/settings/security', demo).href)
    await text(page, 'This feature is unavailable in the interactive demo.').waitFor()
    assert.deepEqual(await page.evaluate(async () => {
      const authPaths = [
        '/api/auth/passkeys/login/begin', '/api/auth/totp/login', '/api/auth/security/step-up/verify',
        '/api/auth/security/step-up/passkey/begin', '/api/auth/security/step-up/passkey/finish',
      ]
      return Promise.all(authPaths.map(async endpoint => {
        const response = await fetch(endpoint, { method: 'POST' })
        return [response.status, (await response.json()).code]
      }))
    }), Array(5).fill([403, 'demo_unavailable']))
    assert.equal(await page.evaluate(() => new Promise(resolve => {
      const socket = new WebSocket(location.origin.replace(/^http/, 'ws') + '/api/ws/terminal?agent=demo-agent-4')
      socket.onclose = event => resolve(event.code)
    })), 1008)
    const history = await page.evaluate(async () => {
      const results = await Promise.all(['4', '5', '3'].map(async host => {
        const response = await fetch('/api/hosts/' + host + '/metrics')
        return response.json()
      }))
      const invalid = await fetch('/api/hosts/4/metrics?start=invalid')
      return { storage: results[0], staging: results[1], reports: results[2], invalid: invalid.status }
    })
    const reports = history.reports.points.map(point => point.values)
    for (const key of ['cpu', 'memory', 'disk', 'swap']) {
      assert.ok(reports.every(point => point[key] >= 0 && point[key] <= 100))
    }
    for (const key of ['load1', 'load5', 'load15']) {
      assert.ok(new Set(reports.map(point => point[key])).size > 1)
    }
    assert.ok(reports.some(point => point.disk < 80))
    assert.ok(reports.at(-1).disk >= 80)
    assert.equal(history.invalid, 400)
    assert.equal(history.storage.max_retention_hours, 720)
    assert.ok(history.storage.points.length > 100 && history.storage.points.length <= 601)
    assert.ok(history.storage.points.every(point =>
      point.resolution === 6 && Date.parse(point.at) % 6000 === 0 &&
      point.samples.cpu > 0 && point.minimum.cpu <= point.values.cpu && point.values.cpu <= point.maximum.cpu &&
      Object.hasOwn(point.samples, 'processes') && !Object.hasOwn(point.samples, 'connections') &&
      point.samples.tcp_connections === point.samples.cpu && point.values.tcp_connections === 35 &&
      point.samples.udp_connections === point.samples.cpu && point.values.udp_connections === 6,
    ))
    assert.ok(history.storage.points.some(point => !Object.hasOwn(point.values, 'net_uplink_recv')))
    assert.ok(history.storage.points.every(point =>
      Object.hasOwn(point.values, 'net_uplink_send') === Object.hasOwn(point.values, 'net_uplink_recv'),
    ))
    const traffic = history.storage.points.filter(point => point.network_bytes)
    assert.ok(traffic.some(point => point.maximum.net_uplink_recv > point.values.net_uplink_recv))
    assert.ok(traffic.some(point => Number(point.network_bytes.sent) > 0 && Number(point.network_bytes.received) > 0))
    assert.ok(traffic.every(point =>
      Date.parse(point.network_bytes.interval_start) >= Date.parse(history.storage.start) &&
      Date.parse(point.network_bytes.interval_start) < Date.parse(point.bucket_end),
    ))
    assert.ok(history.storage.points.some(point => !point.network_bytes && !Object.hasOwn(point.values, 'net_uplink_recv')))
    assert.deepEqual(history.staging.points, [])
    assert.equal(await page.evaluate(async () => {
      const response = await fetch('https://example.test/api/healthz')
      return response.status
    }), 403)
    assert.equal(await page.evaluate(() => new Promise(resolve => {
      const socket = new WebSocket('wss://example.test/api/ws/terminal')
      socket.onclose = event => resolve(event.code)
    })), 1008)
    assert.equal(await page.evaluate(() => navigator.serviceWorker?.controller ?? null), null)
  } finally {
    await ctx.close()
  }
}

async function mobile() {
  const ctx = await context({
    viewport: { width: 390, height: 844 }, isMobile: true,
    deviceScaleFactor: 2, hasTouch: true, colorScheme: 'dark',
  })
  await ctx.addInitScript(origin => {
    if (location.origin === origin) localStorage.setItem('opscairn-demo.theme', 'dark')
  }, demo.origin)
  try {
    const page = await openDemo(ctx, 'zh-CN')
    await text(page, '交互演示').waitFor()
    assert.equal(await page.locator('html').getAttribute('lang'), 'zh-CN')
    await assertRegionTheme(page, false)
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
    await shot(page, 'demo-zh-light-mobile')
    await page.reload()
    await text(page, '交互演示').waitFor()
    assert.equal(await page.locator('html').getAttribute('lang'), 'zh-CN')
    await button(page, '切换到英文').tap()
    await button(page, 'Switch to Simplified Chinese').waitFor()
    await page.setViewportSize({ width: 320, height: 730 })
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 320)
    await shot(page, 'demo-en-compact-toolbar', page.locator('.demo-bar'))
    await page.setViewportSize({ width: 390, height: 844 })
    await button(page, 'Open navigation').tap()
    await link(page, 'Assets').tap()
    await page.waitForURL(demo.origin + '/assets')
    await text(page, 'bookshop-web').first().waitFor()
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
    await explore(page, 'Web terminal')
    await page.locator('.xterm-screen:visible').waitFor()
    await assertRegionTheme(page, true)
    await shot(page, 'terminal-en-dark-mobile')
    await button(page, 'Status').tap()
    await assertDarkSurface(page, '.status-panel')
    await explore(page, 'Dashboard')
    await assertRegionTheme(page, false)
    if (site) {
      await link(page, 'Website').tap()
      await page.waitForURL(site.href)
    }
  } finally {
    await ctx.close()
  }
}

async function checkBrowserCSP() {
  const page = await browser.newPage()
  try {
    await page.goto(demo.href)
    const probePath = '/api/csp-probe'
    const responses = []
    page.on('response', response => {
      if (new URL(response.url()).pathname === probePath) responses.push(response.status())
    })
    const directive = await page.evaluate(path => new Promise(resolve => {
      document.addEventListener('securitypolicyviolation', event => {
        if (event.blockedURI.includes(path)) resolve(event.effectiveDirective)
      })
      const xhr = new XMLHttpRequest()
      xhr.open('GET', path)
      xhr.send()
      setTimeout(() => resolve(''), 2000)
    }), probePath)
    assert.equal(directive, 'connect-src')
    assert.deepEqual(responses, [])
  } finally {
    await page.close()
  }
}

try {
  await desktop()
  console.log('PASS desktop core flows, route-based themes, reset, deep links and network rejection')
  await mobile()
  console.log('PASS mobile entry, language, route-based themes, drawer and workspace' + (site ? ', including return link' : ''))
  await checkBrowserCSP()
  console.log('PASS browser CSP blocks native XHR')
  assert.deepEqual(errors, [], 'unexpected console and page errors')
  assert.deepEqual(forbidden, [], 'unexpected business or external requests')
  console.log(`PASS ${requests} document/static-resource requests; no real business or external requests`)
} finally {
  await browser.close()
}
