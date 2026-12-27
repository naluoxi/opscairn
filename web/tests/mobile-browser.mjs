// Opt-in mobile acceptance against an isolated, actual Panel/PostgreSQL/Vite.
// Main flows never mock API routes. The separately labelled boundary cases below
// replace only read responses for loading/empty/error presentation.
// Private runtime JSON: { origin, admin: { username, password },
//   user: { username, password }, agentWorkspacePath, sshWorkspacePath }.
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { dirname, isAbsolute, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { canvasFixture } from './appearance-media-fixtures.mjs'

assert.equal(process.env.OPSCAIRN_MOBILE_ACCEPTANCE, '1', 'explicit isolated acceptance opt-in required')
assert.ok(process.env.OPSCAIRN_MOBILE_RUNTIME, 'private runtime JSON required')
const runtime = JSON.parse(await readFile(process.env.OPSCAIRN_MOBILE_RUNTIME, 'utf8'))
const origin = new URL(runtime.origin)
assert.ok(['localhost', '127.0.0.1', '[::1]'].includes(origin.hostname), 'loopback instance required')
assert.equal(origin.pathname, '/')
assert.equal(origin.username + origin.password, '', 'credentials belong in private runtime JSON')
for (const role of ['admin', 'user']) {
  assert.ok(runtime[role]?.username && runtime[role]?.password, `separate ${role} credentials required`)
}
assert.notEqual(runtime.admin.username, runtime.user.username)
const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const evidence = resolve(process.env.OPSCAIRN_MOBILE_EVIDENCE ?? join(root, 'work/mobile-review'))
const evidenceRelative = relative(join(root, 'work'), evidence)
assert.ok(!evidenceRelative.startsWith('..') && !isAbsolute(evidenceRelative), 'evidence must stay in ignored work directory')
await mkdir(evidence, { recursive: true, mode: 0o700 })
const widths = (process.env.OPSCAIRN_MOBILE_WIDTHS ?? '360,390,430,768,1440').split(',').map(Number)
assert.ok(widths.every((width) => Number.isInteger(width) && width >= 320))
const routeFilter = process.env.OPSCAIRN_MOBILE_ROUTES?.split(',')
const suites = (process.env.OPSCAIRN_MOBILE_SUITES ?? 'routes,navigation,interactions,permissions,boundaries').split(',')
const caseFilter = process.env.OPSCAIRN_MOBILE_CASE
const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const browser = await chromium.launch({
  executablePath: process.env.OPSCAIRN_CHROMIUM ?? '/usr/bin/chromium',
  headless: true,
  args: ['--no-sandbox'],
})
const started = new Date().toISOString()
const report = { started, origin: origin.origin, widths, node: process.version, browser: browser.version(), cases: [], screenshots: [], browserErrors: [], routes: [] }
const contexts = []
const sessionStates = new Map()
const sources = [...new Set([
  'web/src/App.vue', 'web/src/styles/theme.css', 'web/src/router.ts',
  'web/src/views/HostsView.vue', 'web/src/views/DatabasesView.vue',
  'web/src/views/MonitoringView.vue', 'web/src/views/AlertsView.vue',
  'web/src/views/UsersView.vue', 'web/src/views/AuditLogView.vue',
  'web/src/views/TerminalView.vue', 'web/src/components/WorkspaceFiles.vue',
  'web/src/directives/responsiveTable.ts', 'web/src/styles/responsive.css',
  ...execFileSync('git', ['diff', '--name-only', '--', 'web/src'], { cwd: root, encoding: 'utf8' }).trim().split('\n').filter(Boolean),
])]
report.sourceHashes = Object.fromEntries(await Promise.all(sources.map(async (path) => [
  path, createHash('sha256').update(await readFile(join(root, path))).digest('hex'),
])))
function redacted(error) {
  let text = String(error.stack ?? error.message ?? error)
  for (const role of ['admin', 'user']) text = text.replaceAll(runtime[role].password, '[redacted]')
  return text
}
async function check(name, callback, kind = 'real') {
  if (caseFilter && !name.includes(caseFilter)) return
  try {
    const details = await callback()
    report.cases.push({ name, kind, status: 'passed', ...(details ? { details } : {}) })
    console.log(`PASS [${kind}] ${name}`)
  } catch (error) {
    report.cases.push({ name, kind, status: 'failed', error: redacted(error) })
    console.error(`FAIL [${kind}] ${name}: ${String(error.message ?? error).split('\n')[0]}`)
  }
  await writeFile(join(evidence, 'report.json'), JSON.stringify(report, null, 2), { mode: 0o600 })
}
async function api(page, path) {
  return page.evaluate(async (path) => {
    const response = await fetch(path)
    return { status: response.status, body: await response.json() }
  }, path)
}
async function authenticated(role, width = 390) {
  const statePath = process.env[`OPSCAIRN_MOBILE_${role.toUpperCase()}_STATE`]
  const cookiePath = process.env[`OPSCAIRN_MOBILE_${role.toUpperCase()}_COOKIES`]
  if (!sessionStates.has(role) && statePath) {
    sessionStates.set(role, JSON.parse(await readFile(statePath, 'utf8')))
  }
  if (!sessionStates.has(role) && cookiePath) {
    const cookies = JSON.parse(await readFile(cookiePath, 'utf8'))
    sessionStates.set(role, { cookies: cookies.map((cookie) => ({
      ...cookie,
      expires: cookie.expires ?? -1,
      httpOnly: cookie.httpOnly ?? true,
      secure: cookie.secure ?? false,
      sameSite: cookie.sameSite ?? 'Lax',
    })), origins: [] })
  }
  const context = await browser.newContext({
    viewport: { width, height: width >= 768 ? 1000 : 844 },
    hasTouch: width < 1024,
    deviceScaleFactor: 1,
    ignoreHTTPSErrors: true,
    ...(sessionStates.has(role) ? { storageState: sessionStates.get(role) } : {}),
  })
  contexts.push(context)
  const page = await context.newPage()
  page.setDefaultTimeout(7000)
  page.on('pageerror', (error) => report.browserErrors.push({ route: new URL(page.url()).pathname, message: redacted(error) }))
  if (sessionStates.has(role)) {
    await page.goto(new URL('/assets', origin).href)
    await page.locator('.app-shell').waitFor()
    const identity = await api(page, '/api/auth/me')
    assert.equal(identity.status, 200)
    assert.equal(identity.body.username, runtime[role].username, 'reused session belongs to the expected role account')
    return page
  }
  await page.goto(new URL('/login', origin).href)
  await page.getByRole('textbox', { name: '用户名', exact: true }).fill(runtime[role].username)
  await page.getByRole('textbox', { name: '密码', exact: true }).fill(runtime[role].password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.waitForURL((url) => url.pathname !== '/login')
  sessionStates.set(role, await context.storageState())
  if (process.env.OPSCAIRN_MOBILE_SESSION_DIR) {
    await mkdir(process.env.OPSCAIRN_MOBILE_SESSION_DIR, { recursive: true, mode: 0o700 })
    await writeFile(join(process.env.OPSCAIRN_MOBILE_SESSION_DIR, `${role}-browser-state.json`), JSON.stringify(sessionStates.get(role)), { mode: 0o600 })
  }
  return page
}
async function settle(page) {
  await page.locator('.app-shell, .standalone-workspace').waitFor()
  await page.locator('.app-main > *, .workspace-main').first().waitFor()
  await page.waitForFunction(() => !document.querySelector('.el-loading-mask:not([style*="display: none"]), [aria-busy="true"]'), null, { timeout: 15000 }).catch(() => {})
  await page.evaluate(() => document.fonts.ready)
  await page.waitForTimeout(180)
}
async function visit(page, path) {
  await page.goto(new URL(path, origin).href)
  await settle(page)
  assert.equal(new URL(page.url()).pathname, path.split('?')[0], 'requested route must remain accessible')
}
async function capture(page, name, component) {
  await page.screenshot({ path: join(evidence, `${name}-full.png`), fullPage: true, animations: 'disabled' })
  report.screenshots.push(`${name}-full.png`)
  if (component && await component.count() && await component.first().isVisible()) {
    await component.first().screenshot({ path: join(evidence, `${name}-detail.png`), animations: 'disabled' })
    report.screenshots.push(`${name}-detail.png`)
  }
}
async function layout(page) {
  return page.evaluate(() => {
    const visible = (element) => {
      const rect = element.getBoundingClientRect()
      const style = getComputedStyle(element)
      return rect.width > 0 && rect.height > 0 && style.visibility !== 'hidden' && style.display !== 'none'
    }
    const width = innerWidth
    const scopes = [...document.querySelectorAll('.app-content, .app-main, .oc-page, .workspace-main, .el-dialog, .el-drawer')]
      .filter(visible).map((element) => {
        const rect = element.getBoundingClientRect()
        return { className: element.className, x: Math.round(rect.x), right: Math.round(rect.right), width: Math.round(rect.width), client: element.clientWidth, scroll: element.scrollWidth }
      })
    const tables = [...document.querySelectorAll('.el-table')].filter(visible).map((table) => ({
      width: Math.round(table.getBoundingClientRect().width),
      bodyDisplay: table.querySelector('tbody') ? getComputedStyle(table.querySelector('tbody')).display : null,
      rows: table.querySelectorAll('tbody tr').length,
      headers: [...table.querySelectorAll('.el-table__header th:not(.gutter)')].map((cell) => cell.textContent.trim()),
      labels: [...table.querySelectorAll('tbody tr:first-child td')].map((cell) => ({
        label: getComputedStyle(cell, '::before').content,
        dataLabel: cell.getAttribute('data-label') ?? cell.getAttribute('data-mobile-label'),
        position: getComputedStyle(cell).position,
        width: Math.round(cell.getBoundingClientRect().width),
      })),
      scrollers: [...table.querySelectorAll('.el-scrollbar__wrap')].map((element) => ({ client: element.clientWidth, scroll: element.scrollWidth })),
    }))
    return { width, documentWidth: document.documentElement.scrollWidth, scopes, tables, dark: document.documentElement.classList.contains('dark') }
  })
}
function assertLayout(metrics) {
  assert.ok(metrics.documentWidth <= metrics.width + 1, `document width ${metrics.documentWidth} exceeds viewport ${metrics.width}`)
  for (const scope of metrics.scopes) {
    assert.ok(scope.x >= -1 && scope.right <= metrics.width + 1, `${scope.className} extends outside viewport: ${scope.x}..${scope.right}`)
    assert.ok(scope.scroll <= scope.client + 2, `${scope.className} has hidden horizontal overflow ${scope.scroll}/${scope.client}`)
  }
  if (metrics.width <= 1024) {
    for (const table of metrics.tables) {
      for (const scroller of table.scrollers) assert.ok(scroller.scroll <= scroller.client + 2, `table still needs sideways scrolling: ${scroller.scroll}/${scroller.client}`)
      for (const cell of table.labels) assert.notEqual(cell.position, 'sticky', 'mobile fixed table columns must be released')
      for (const [index, cell] of table.labels.entries()) {
        assert.equal(cell.dataLabel, table.headers[index] || '操作', 'async/conditional column keeps its correct field label')
      }
    }
  }
}
async function routeEvidence(page, route, width) {
  const name = `${width}-${route.key}`
  await visit(page, route.path)
  let component = page.locator('.el-table tbody tr:visible').first()
  if (!await component.count()) component = page.locator('.metric-chart, .settings-section, .memory-list, .chat-history, .resource-tree, .oc-page-header').filter({ visible: true }).first()
  await capture(page, name, component)
  const metrics = await layout(page)
  await writeFile(join(evidence, `${name}-layout.json`), JSON.stringify(metrics, null, 2))
  if (width === 390) {
    await writeFile(join(evidence, `${name}-accessibility.txt`), await page.locator('body').ariaSnapshot())
  }
  // The application scrolls inside app-main. Capture the lower content as well;
  // fullPage alone cannot expose below-the-fold inner scrolling sections.
  const scroller = page.locator('.app-main')
  if (await scroller.count()) {
    const height = await scroller.evaluate((element) => ({ visible: element.clientHeight, content: element.scrollHeight }))
    if (height.content > height.visible + 100) {
      await scroller.evaluate((element) => { element.scrollTop = element.scrollHeight })
      await page.waitForTimeout(100)
      await capture(page, `${name}-bottom`, page.locator('.el-table tbody tr:visible').last())
      await scroller.evaluate((element) => { element.scrollTop = 0 })
    }
  }
  if (width === 390) {
    const sections = page.locator('.settings-section:visible, .oc-page > section:visible')
    for (let index = 0; index < await sections.count(); index++) {
      const section = sections.nth(index)
      await section.scrollIntoViewIfNeeded()
      const box = await section.boundingBox()
      await capture(page, `${name}-section-${index + 1}`, box.height <= 1600 ? section : section.locator('h2, h3').first())
    }
  }
  assertLayout(metrics)
  return metrics
}
async function touch(locator, page) {
  if (page.viewportSize().width < 1024) await locator.tap()
  else await locator.click()
}
async function closeDialog(page) {
  const dialog = page.getByRole('dialog').last()
  const close = dialog.getByRole('button', { name: /^(关闭|取消|Close this dialog)$/ }).last()
  if (await close.count()) await close.click()
  else await page.keyboard.press('Escape')
  await dialog.waitFor({ state: 'hidden' })
}
async function dialogCase(page, path, name, open) {
  await visit(page, path)
  await open()
  const dialog = page.getByRole('dialog').last()
  await dialog.waitFor()
  await page.waitForTimeout(250)
  await capture(page, `390-${name}`, dialog)
  const metrics = await layout(page)
  assertLayout(metrics)
  await closeDialog(page)
  assert.equal(await page.getByRole('dialog').count(), 0, 'cancel closes without duplicate dialogs')
  return metrics
}
try {
  const admin = await authenticated('admin')
  const hostsResponse = await api(admin, '/api/hosts')
  assert.equal(hostsResponse.status, 200)
  const hosts = Array.isArray(hostsResponse.body) ? hostsResponse.body : hostsResponse.body.hosts ?? hostsResponse.body.items ?? []
  const hostID = runtime.hostID ?? runtime.agentWorkspacePath?.split('/')[2] ?? hosts.find((host) => host.agent_id)?.host_id ?? hosts[0]?.host_id
  const routes = [
    { key: 'dashboard', path: '/dashboard' },
    { key: 'assets', path: '/assets' },
    { key: 'monitoring', path: hostID ? `/monitoring/${hostID}` : null },
    { key: 'alerts', path: '/alerts' },
    { key: 'alert-settings', path: '/settings/alerts' },
    { key: 'users', path: '/users' },
    { key: 'audit', path: '/audit-logs' },
    { key: 'credentials', path: '/credentials' },
    { key: 'databases', path: '/databases' },
    { key: 'models', path: '/ai/models' },
    { key: 'settings', path: '/settings' },
    { key: 'security', path: '/account/security' },
    { key: 'personal-space', path: '/personal-space' },
    { key: 'machine-memories', path: hostID ? `/assets/${hostID}/memories` : null },
    { key: 'environment-memories', path: '/memories/environment' },
    { key: 'personal-memories', path: '/memories/personal' },
    { key: 'ai', path: '/ai' },
    { key: 'workspace', path: '/workspace' },
    { key: 'workspace-agent', path: runtime.agentWorkspacePath },
    { key: 'workspace-ssh', path: runtime.sshWorkspacePath },
  ]
  report.routes = routes
  report.scopeNotes = ['No independent task-management route exists; AI history is the existing task/conversation entry.', 'Management pages use the existing light theme; workspace uses the existing dark theme.', 'Terminal emulator and SQL editor internals are outside this mobile adaptation scope.']
  report.scopeNotes.push('The isolated fixture has one genuine local Agent host. Hosts and alert pagination rows labelled 样本 are seeded UI samples, not monitored production systems. Personal-space files use the real Owner/Samba path. Disabled model fixtures never call an upstream provider.')
  if (suites.includes('routes')) {
    for (const width of widths) {
      const matrixPage = await authenticated('admin', width)
      for (const route of routes.filter((route) => !routeFilter || routeFilter.includes(route.key))) {
        await check(`${width}px ${route.key}`, async () => {
          assert.ok(route.path, 'real route fixture is required')
          return routeEvidence(matrixPage, route, width)
        })
      }
      await matrixPage.context().close()
    }
  }
  await admin.setViewportSize({ width: 390, height: 844 })
  if (suites.includes('navigation')) {
    await check('mobile navigation initial, reload, overlay, focus, history and content width', async () => {
      await visit(admin, '/assets')
      const menu = admin.getByRole('button', { name: /^(打开导航|打开菜单|展开导航|展开菜单|菜单)$/ }).first()
      await menu.waitFor()
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      const sidebar = admin.locator('.app-sidebar')
      const contentBefore = await admin.locator('.app-content').boundingBox()
      await touch(menu, admin)
      assert.equal(await menu.getAttribute('aria-expanded'), 'true')
      assert.deepEqual(await admin.locator('.app-content').boundingBox(), contentBefore, 'drawer must overlay instead of squeezing content')
      await capture(admin, '390-navigation-open', sidebar)
      assert.ok(await sidebar.evaluate((element) => element.contains(document.activeElement)), 'opening moves focus into navigation')
      const lock = await admin.locator('.app-main').evaluate((element) => getComputedStyle(element).overflowY)
      assert.equal(lock, 'hidden', 'opening navigation locks background scroll')
      const controls = sidebar.locator('button:visible, a[href]:visible')
      await controls.first().focus()
      await admin.keyboard.press('Shift+Tab')
      assert.ok(await controls.last().evaluate((element) => element === document.activeElement), 'Shift+Tab wraps to last navigation control')
      await admin.keyboard.press('Tab')
      assert.ok(await controls.first().evaluate((element) => element === document.activeElement), 'Tab wraps to first navigation control')
      await admin.keyboard.press('Escape')
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      assert.ok(await menu.evaluate((element) => element === document.activeElement), 'Escape restores focus to menu')
      await touch(menu, admin)
      await sidebar.getByRole('link', { name: '数据库', exact: true }).tap()
      await admin.waitForURL('**/databases')
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      await touch(menu, admin)
      await admin.goBack()
      await admin.waitForURL('**/assets')
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      await touch(menu, admin)
      await admin.goForward()
      await admin.waitForURL('**/databases')
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      await touch(menu, admin)
      await admin.reload()
      await settle(admin)
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      await touch(menu, admin)
      const close = sidebar.getByRole('button', { name: /关闭(导航|菜单)/ }).first()
      await close.tap()
      assert.equal(await menu.getAttribute('aria-expanded'), 'false')
      await touch(menu, admin)
      const bounds = await sidebar.boundingBox()
      await admin.touchscreen.tap(Math.min(385, bounds.x + bounds.width + 15), 500)
      assert.equal(await menu.getAttribute('aria-expanded'), 'false', 'backdrop closes drawer')
      await touch(menu, admin)
      await sidebar.getByRole('link', { name: '数据库', exact: true }).tap()
      assert.equal(await menu.getAttribute('aria-expanded'), 'false', 'same-route link also closes drawer')
      await touch(menu, admin)
      await admin.setViewportSize({ width: 1440, height: 1000 })
      await admin.setViewportSize({ width: 390, height: 844 })
      await admin.waitForTimeout(100)
      assert.equal(await menu.getAttribute('aria-expanded'), 'false', 'returning from desktop starts closed')
    })
  }
  if (suites.includes('interactions')) {
    for (const [path, name, button] of [
      ['/assets', 'asset-create', '新建资产'],
      ['/assets', 'group-create', '新建分组'],
      ['/databases', 'database-create', '新建连接'],
      ['/users', 'user-create', '创建用户'],
      ['/credentials', 'credential-create', '新建凭据'],
      ['/ai/models', 'model-create', '添加模型'],
    ]) {
      await check(`${name} dialog and cancel`, () => dialogCase(admin, path, name, async () => {
        if (name === 'group-create') await admin.locator('.group-toggle').tap()
        await admin.getByRole('button', { name: button, exact: true }).tap()
      }))
    }
    await check('asset search empty state and clear preserve real records', async () => {
      await visit(admin, '/assets')
      const search = admin.getByPlaceholder('搜索资产名称、地址或备注')
      await search.fill('mobile-acceptance-no-such-record-20261030')
      await admin.getByText('没有匹配的结果', { exact: true }).waitFor()
      await capture(admin, '390-assets-search-empty', admin.locator('.oc-collection-state'))
      await admin.getByRole('button', { name: '清除搜索', exact: true }).tap()
      assert.equal(await search.inputValue(), '')
      assert.ok(await admin.locator('.el-table tbody tr').count())
    })
    await check('memory row click opens detail and history', async () => {
      await visit(admin, '/memories/environment')
      await admin.locator('.memory-summary').first().tap()
      const detail = admin.getByRole('dialog').last()
      await detail.waitFor()
      await capture(admin, '390-memory-detail', detail)
      assertLayout(await layout(admin))
      await detail.getByRole('tab', { name: /历史/ }).tap()
      await admin.waitForTimeout(300)
      await capture(admin, '390-memory-history', detail)
      assertLayout(await layout(admin))
      await admin.keyboard.press('Escape')
    })
    for (const [key, path] of [['alerts', '/alerts'], ['audit', '/audit-logs']]) {
      await check(`${key} touch filters and real forward/back pagination`, async () => {
        await visit(admin, path)
        if (key === 'alerts') {
          await admin.locator('.el-radio-button').filter({ hasText: '全部' }).tap()
          await settle(admin)
        } else {
          await admin.getByRole('button', { name: '刷新', exact: true }).tap()
          await settle(admin)
        }
        const row = admin.locator('.el-table tbody tr').first()
        const first = await row.innerText()
        const previous = admin.getByRole('button', { name: '上一页', exact: true })
        const next = admin.getByRole('button', { name: '下一页', exact: true })
        assert.equal(await previous.isDisabled(), true)
        assert.equal(await next.isEnabled(), true, 'real fixture must contain a second page')
        await next.tap()
        const pageControl = number => key === 'audit'
          ? admin.locator('.audit-pagination .el-pager .is-active').filter({ hasText: new RegExp(`^\\s*${number}\\s*$`) })
          : admin.getByText(`第 ${number} 页`, { exact: true })
        await pageControl(2).waitFor()
        await settle(admin)
        assert.notEqual(await row.innerText(), first)
        await capture(admin, `390-${key}-page-two`, row)
        await previous.tap()
        await pageControl(1).waitFor()
        await settle(admin)
        assert.equal(await previous.isDisabled(), true)
        assert.equal(await row.innerText(), first, 'previous returns to original record page')
      })
    }
    await check('memory touch load-more preserves existing rows', async () => {
      await visit(admin, '/memories/environment')
      const rows = admin.locator('.memory-summary')
      const initial = await rows.count()
      const first = await rows.first().innerText()
      await admin.getByRole('button', { name: '加载更多', exact: true }).tap()
      await admin.waitForFunction((count) => document.querySelectorAll('.memory-summary').length > count, initial)
      assert.equal(await rows.first().innerText(), first)
      await capture(admin, '390-memory-loaded-more', rows.last())
      assertLayout(await layout(admin))
      return { initial, loaded: await rows.count() }
    })
    for (const [key, path] of [['agent', runtime.agentWorkspacePath], ['ssh', runtime.sshWorkspacePath]]) {
      await check(`${key} real workspace file entry`, async () => {
        assert.ok(path, 'real workspace path required')
        await visit(admin, path)
        const files = admin.getByRole('button', { name: '文件', exact: true })
        await files.waitFor({ timeout: 15000 })
        await files.tap()
        await admin.getByRole('complementary', { name: '文件管理', exact: true }).waitFor()
        await admin.locator('.file-table').waitFor({ timeout: 15000 })
        await admin.waitForFunction(() => !document.querySelector('.file-table .el-loading-mask:not([style*="display: none"])'))
        const directory = runtime[`${key}FilesPath`]
        if (directory) {
          const input = admin.getByPlaceholder('输入目录路径')
          await input.fill(directory)
          await input.press('Enter')
          await admin.waitForFunction(() => !document.querySelector('.file-table .el-loading-mask:not([style*="display: none"])'))
        }
        await admin.waitForTimeout(250)
        const fileRow = admin.locator('.file-table tbody tr').filter({ hasText: /acceptance\.txt|mobile-long-filename/ }).first()
        await capture(admin, `390-${key}-files`, await fileRow.count() ? fileRow : admin.locator('.file-table tbody tr').first())
        assertLayout(await layout(admin))
        await admin.getByRole('button', { name: '关闭文件管理', exact: true }).tap()
      })
    }
  }
  if (suites.includes('permissions')) {
    const user = await authenticated('user')
    await check('ordinary user real resource visibility and admin route denial', async () => {
      await visit(user, '/assets')
      assert.equal(await user.getByRole('button', { name: '新建资产', exact: true }).count(), 0)
      const assets = await api(user, '/api/hosts')
      assert.equal(assets.status, 200)
      await capture(user, '390-user-assets', user.locator('.oc-collection'))
      for (const path of ['/users', '/credentials', '/audit-logs', '/settings/authentication', '/ai/models']) {
        await user.goto(new URL(path, origin).href)
        await user.waitForURL('**/forbidden')
      }
      await capture(user, '390-user-forbidden', user.locator('.app-main'))
      assertLayout(await layout(user))
    })
  }
  if (suites.includes('boundaries')) {
    const boundaries = [
      { key: 'dashboard', path: '/dashboard', endpoint: '/api/hosts', empty: [], text: '暂无可见资产' },
      { key: 'assets', path: '/assets', endpoint: '/api/hosts', empty: [], text: '当前分组暂无可见资产' },
      { key: 'alerts', path: '/alerts', endpoint: '/api/alerts/events', empty: { items: [], next_before_id: null }, text: '暂无进行中的告警' },
      { key: 'deliveries', path: '/settings/alerts', endpoint: '/api/alerts/deliveries', empty: { items: [] }, text: '暂无通知记录' },
      { key: 'users', path: '/users', endpoint: '/api/users', empty: [], text: '暂无用户' },
      { key: 'audit', path: '/audit-logs', endpoint: '/api/audit-logs', empty: { items: [], page: 1, total: 0, snapshot: 'empty' }, text: '暂无审计记录' },
      { key: 'credentials', path: '/credentials', endpoint: '/api/credentials', empty: { enabled: true, credentials: [] }, text: '暂无凭据，创建后可在 SSH 连接中选择' },
      { key: 'databases', path: '/databases', endpoint: '/api/databases', empty: [], text: '暂无可访问的数据库连接' },
      { key: 'models', path: '/ai/models', endpoint: '/api/ai/models', empty: [], text: '尚未配置模型' },
      { key: 'machine-memories', path: `/assets/${hostID}/memories`, endpoint: '/api/memories', empty: { items: [], next_offset: null }, text: '暂无记忆' },
      { key: 'environment-memories', path: '/memories/environment', endpoint: '/api/memories', empty: { items: [], next_offset: null }, text: '暂无记忆' },
      { key: 'personal-memories', path: '/memories/personal', endpoint: '/api/memories', empty: { items: [], next_offset: null }, text: '暂无记忆' },
      { key: 'personal-space', path: '/personal-space', endpoint: '/api/personal-space/files', empty: { path: '/', entries: [] }, text: '目录为空' },
    ]
    for (const boundary of boundaries.filter((item) => !routeFilter || routeFilter.includes(item.key))) {
      for (const state of ['empty', 'error', 'loading']) {
        await check(`${boundary.key} ${state} controlled read-response presentation`, async () => {
          const page = await authenticated('admin')
          let release
          let reads = 0
          const held = new Promise((resolve) => { release = resolve })
          await page.route((url) => url.pathname === boundary.endpoint, async (route) => {
            if (route.request().method() !== 'GET') return route.continue()
            reads++
            if (state === 'loading') await held
            await route.fulfill({
              status: state === 'error' ? 503 : 200,
              contentType: 'application/json',
              body: JSON.stringify(state === 'error' ? { error: '验收读取暂时不可用' } : boundary.empty),
            }).catch(() => {})
          })
          try {
            await page.goto(new URL(boundary.path, origin).href)
            if (state === 'empty') await page.getByText(boundary.text, { exact: true }).first().waitFor()
            if (state === 'error') await page.getByRole('button', { name: '重试', exact: true }).first().waitFor()
            if (state === 'loading') await page.locator('[aria-busy="true"]:visible, .el-button.is-loading:visible, .el-loading-mask:visible').first().waitFor()
            assert.ok(reads > 0, 'the intended read endpoint was exercised')
            await capture(page, `390-controlled-${boundary.key}-${state}`, page.locator('.oc-collection-state:visible, [aria-busy="true"]:visible, .el-button.is-loading:visible').first())
            assertLayout(await layout(page))
            return { endpoint: boundary.endpoint, reads, state }
          } finally {
            release()
            await page.context().close()
          }
        }, 'controlled-read-response')
      }
    }
  }
  // Explicitly selected because this temporarily changes isolated fixture settings.
  // Always restore both personal media and the global watermark, including failures.
  if (suites.includes('appearance')) {
    await check('actual saved backgrounds and watermark across navigation, dialog and dark files', async () => {
      const headers = { Origin: origin.origin }
      const currentAppearance = async () => {
        const response = await admin.request.get(new URL('/api/account/appearance', origin).href)
        assert.equal(response.status(), 200)
        return response.json()
      }
      const currentWatermark = async () => {
        const response = await admin.request.get(new URL('/api/settings/watermark', origin).href)
        assert.equal(response.status(), 200)
        return response.json()
      }
      const original = await currentAppearance()
      const originalWatermark = await currentWatermark()
      const backups = {}
      for (const slot of ['page', 'workspace']) {
        if (!original.media[slot]) continue
        const response = await admin.request.get(new URL(original.media[slot].url, origin).href)
        assert.equal(response.status(), 200)
        backups[slot] = { name: `${slot}-restore`, mimeType: original.media[slot].media_type, buffer: await response.body() }
      }
      const settings = (appearance, media) => ({
        version: appearance.version,
        primary_color: appearance.primary_color,
        page_mask_opacity: appearance.page_mask_opacity,
        workspace_mask_opacity: appearance.workspace_mask_opacity,
        terminal_mask_opacity: appearance.terminal_mask_opacity,
        page_text_opacity: appearance.page_text_opacity,
        workspace_text_opacity: appearance.workspace_text_opacity,
        terminal_text_opacity: appearance.terminal_text_opacity,
        media: { avatar: 'keep', page: 'keep', workspace: 'keep', terminal: 'keep', ...media },
      })
      let changedAppearance = false
      let changedWatermark = false
      try {
        const fixture = await canvasFixture(admin, { width: 256, height: 256 })
        const image = { name: fixture.name, mimeType: fixture.mimeType, buffer: fixture.buffer }
        const save = await admin.request.put(new URL('/api/account/appearance', origin).href, {
          headers,
          multipart: {
            settings: JSON.stringify(settings(original, { page: 'replace', workspace: 'replace' })),
            page: image,
            workspace: image,
          },
        })
        assert.equal(save.status(), 200)
        changedAppearance = true
        const watermark = await admin.request.put(new URL('/api/settings/ui.watermark', origin).href, {
          headers,
          data: { value: { ...originalWatermark.value, enabled: true, text: 'OpsCairn 移动验收' }, version: originalWatermark.version },
        })
        assert.equal(watermark.status(), 200)
        changedWatermark = true
        await visit(admin, '/assets')
        await admin.getByTestId('global-watermark').waitFor()
        assert.ok(await admin.locator('.app-shell').evaluate((element) => getComputedStyle(element).backgroundImage.includes('url(')))
        assert.equal(await admin.getByTestId('global-watermark').evaluate((element) => getComputedStyle(element).pointerEvents), 'none')
        await capture(admin, '390-background-assets-watermark', admin.locator('.el-table tbody tr').first())
        await admin.getByRole('button', { name: '打开导航', exact: true }).tap()
        const sidebar = admin.locator('.app-sidebar')
        const color = await sidebar.evaluate((element) => getComputedStyle(element).backgroundColor)
        assert.ok(color !== 'transparent' && color !== 'rgba(0, 0, 0, 0)', 'wallpaper navigation retains an opaque surface')
        await capture(admin, '390-background-navigation-watermark', sidebar)
        await admin.getByRole('button', { name: '关闭导航', exact: true }).tap()
        await admin.getByRole('button', { name: '新建资产', exact: true }).tap()
        await admin.getByRole('dialog').last().waitFor()
        await admin.waitForTimeout(300)
        await capture(admin, '390-background-dialog-watermark', admin.getByRole('dialog').last())
        assertLayout(await layout(admin))
        await closeDialog(admin)
        await visit(admin, runtime.agentWorkspacePath)
        await admin.getByTestId('global-watermark').waitFor()
        assert.ok(await admin.locator('.standalone-workspace').evaluate((element) => getComputedStyle(element).backgroundImage.includes('url(')))
        await admin.getByRole('button', { name: '文件', exact: true }).tap()
        await admin.locator('.file-table').waitFor()
        await admin.waitForFunction(() => !document.querySelector('.file-table .el-loading-mask:not([style*="display: none"])'))
        if (runtime.agentFilesPath) {
          await admin.getByPlaceholder('输入目录路径').fill(runtime.agentFilesPath)
          await admin.getByPlaceholder('输入目录路径').press('Enter')
          await admin.waitForFunction(() => !document.querySelector('.file-table .el-loading-mask:not([style*="display: none"])'))
        }
        await admin.waitForTimeout(300)
        await capture(admin, '390-background-workspace-files-watermark', admin.getByRole('complementary', { name: '文件管理', exact: true }))
        assertLayout(await layout(admin))
      } finally {
        if (changedAppearance) {
          const current = await currentAppearance()
          const restoring = settings({ ...original, version: current.version }, {
            page: backups.page ? 'replace' : 'remove',
            workspace: backups.workspace ? 'replace' : 'remove',
          })
          const response = await admin.request.put(new URL('/api/account/appearance', origin).href, {
            headers,
            multipart: { settings: JSON.stringify(restoring), ...backups },
          })
          assert.equal(response.status(), 200, 'original personal media/settings restored')
        }
        if (changedWatermark) {
          const current = await currentWatermark()
          const response = await admin.request.put(new URL('/api/settings/ui.watermark', origin).href, {
            headers,
            data: { value: originalWatermark.value, version: current.version },
          })
          assert.equal(response.status(), 200, 'original global watermark restored')
        }
      }
    })
  }
} catch (error) {
  report.cases.push({ name: 'suite setup', kind: 'real', status: 'failed', error: redacted(error) })
  console.error(redacted(error))
} finally {
  report.finished = new Date().toISOString()
  report.sourceHashesEnd = Object.fromEntries(await Promise.all(sources.map(async (path) => [
    path, createHash('sha256').update(await readFile(join(root, path))).digest('hex'),
  ])))
  report.sourceChangesDuringRun = sources.filter((path) => report.sourceHashes[path] !== report.sourceHashesEnd[path])
  report.summary = {
    passed: report.cases.filter((item) => item.status === 'passed').length,
    failed: report.cases.filter((item) => item.status === 'failed').length,
    screenshots: report.screenshots.length,
    browserErrors: report.browserErrors.length,
  }
  await writeFile(join(evidence, 'report.json'), JSON.stringify(report, null, 2), { mode: 0o600 })
  for (const context of contexts) await context.close().catch(() => {})
  await browser.close()
  console.log(JSON.stringify(report.summary))
  if (report.summary.failed || report.summary.browserErrors) process.exitCode = 1
}
