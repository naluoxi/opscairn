import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { createServer } from 'vite'
import { auditCodeOptions, auditLabelPack, auditLocales } from './audit-code-fixture.mjs'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
const evidence = process.env.OPSCAIRN_AUDIT_EVIDENCE
const actor = { id: '42', role: 'admin', username: 'audit-review', enabled: true }
const codes = await auditCodeOptions()
const unknownCode = 'fixture.future.operation'
const records = [
  ['docker.restart', 'unknown', 'asset', 'node-01', undefined],
  ['database.result.fetch_requested', 'requested', 'database_connection', 'inventory-db', undefined],
  ['execution.facts.failed', 'failed', undefined, undefined, 'connection_failed'],
  ['user.preferences.update', 'succeeded', 'user', actor.username, undefined],
  ['rdp.space.detach', 'succeeded', 'asset', 'desktop-01', undefined],
  ['terminal.open', 'unknown', 'asset', 'legacy-node', undefined],
  [unknownCode, 'unknown', undefined, undefined, undefined],
  ['docker.restart.completed', 'succeeded', 'asset', 'node-02', undefined],
  ['database.sql.cleanup', 'unknown', 'database_connection', 'reports-db', 'cleanup_pending'],
  ['authz.denied', 'unknown', 'credential', undefined, 'storage_error', 'credential_management'],
  ['ssh_gateway.key.add', 'succeeded', 'user', 'SSH user'],
].map(([action, outcome, resource_type, resource_name, reason_code, change_kind], i) => ({
  id: String(801 + i),
  actor: actor.username,
  action,
  target: `fixture-target-${i}`,
  created_at: `2026-11-28T02:${27 - i}:00Z`,
  started_at: `2026-11-28T02:${27 - i}:00Z`,
  event_count: 1,
  detail: {
    version: 1, outcome, resource_type, resource_name, reason_code, change_kind,
  },
}))
const sql = { ...records[1], id: '9123300400050006789', action: 'database.sql', event_count: 3,
  created_at: '2026-11-28T02:26:00.126Z', duration_ms: 126, status: 'succeeded',
  detail: { ...records[1].detail, outcome: 'succeeded', resource_name: 'operations-db' } }
records.splice(1, 0, sql)
const sqlEvents = ['prepared', 'dispatched', 'succeeded'].map((phase, i) => ({
  ...sql, id: String(900 + i), action: 'database.sql.' + phase,
  created_at: '2026-11-28T02:26:00.' + ['000', '016', '126'][i] + 'Z',
  detail: { ...sql.detail, execution_id: '4001', outcome: ['requested', 'dispatched', 'succeeded'][i] },
}))
const transfer = { ...records[0], id: '13001', action: 'files.transfer', event_count: 101, status: 'partial',
  detail: { ...records[0].detail, resource_name: 'archive', outcome: 'failed', change_kind: 'partial', context: 'completed=49 total=50 skipped=0' } }
records.push(transfer)
const tools = [
  ['ai.tool', 'asset', 'app-server', 'asset_execute_shell'],
  ['mcp.tool', 'mcp_grant', 'Example MCP client', 'asset_get_metrics'],
].map(([action, resource_type, resource_name, execution_label], i) => ({
  id: String(14001 + 2 * i), actor: actor.username, action, target: String(201 + i),
  started_at: `2026-11-28T02:${29 - i}:00.000Z`, created_at: `2026-11-28T02:${29 - i}:00.325Z`,
  event_count: 2, duration_ms: 325, status: 'succeeded',
  detail: { version: 1, outcome: 'succeeded', resource_type, resource_name, execution_label },
}))

async function checkAuditPage(browser, viewport, locale, pack, tr) {
  const ui = key => tr(`audit.auditLogView.${key}`)
  const touch = viewport.width < 900
  const page = await browser.newPage({ viewport, isMobile: touch, hasTouch: touch, reducedMotion: 'reduce', timezoneId: 'Asia/Shanghai' })
  let releaseSlow
  let failMore = true
  try {
    page.setDefaultTimeout(10000)
    const errors = []
    const filters = []
    const failedRequests = []
    page.on('pageerror', error => errors.push(error.message))
    page.on('requestfailed', request => failedRequests.push(request.url()))
    await page.routeWebSocket('**/api/**', () => {})
    await page.route('**/api/**', route => {
      const url = new URL(route.request().url())
      if (url.pathname === '/api/audit-logs/options') {
        assert.equal(url.searchParams.get('view'), 'operations')
        return route.fulfill({ json: { ...codes, actions: [
          ...codes.actions.filter(item => !item.value.startsWith('docker.restart.')),
          { value: 'docker.restart' }, { value: 'database.sql' }, { value: 'ai.tool' }, { value: 'mcp.tool' },
        ] } })
      }
      if (url.pathname.endsWith('/events')) {
        assert.equal(url.searchParams.get('snapshot'), 'audit-snapshot')
        const id = url.pathname.split('/').at(-2)
        if (id === transfer.id) {
          const current = +url.searchParams.get('page')
          if (current === 2 && failMore) {
            failMore = false
            return route.fulfill({ status: 503 })
          }
          const items = current === 1
            ? Array.from({ length: 100 }, (_, i) => ({ ...records[0], id: String(i + 1), action: 'files.asset_copy_read.completed' }))
            : [{ ...transfer, action: 'files.transfer.result' }]
          return route.fulfill({ json: { page: current, total: 101, items } })
        }
        const tool = tools.find(item => item.id === id)
        if (tool) {
          const items = [
            { ...tool, id: String(Number(tool.id) - 1), action: tool.action + '.start', created_at: tool.started_at,
              detail: { ...tool.detail, outcome: tool.action === 'ai.tool' ? 'dispatched' : 'requested' } },
            { ...tool, action: tool.action + '.finish' },
          ]
          return route.fulfill({ json: { page: 1, total: items.length, items } })
        }
        const items = id === sql.id ? sqlEvents : records.filter(item => item.id === id)
        return route.fulfill({ json: { items, total: items.length, page: 1 } })
      }
      if (url.pathname === '/api/audit-logs') {
        const params = url.searchParams
        const action = params.get('action')
        const source = params.get('source')
        const resourceType = params.get('resource_type')
        const current = +params.get('page')
        const reply = (items, total = items.length) => route.fulfill({
          json: { items, total, page: current, snapshot: 'audit-snapshot' },
        })
        filters.push(params)
        if (params.get('actor') === 'slow') {
          return new Promise(resolve => { releaseSlow = resolve })
            .then(() => reply([records[7]]))
            .catch(() => {})
        }
        if (params.get('actor') === 'typed') {
          return reply([records[current === 2 ? 2 : 0]], 1286)
        }
        const items = [...tools, ...records].filter(record => (!action || action === record.action)
          && (!source || record.action.startsWith(source + '.'))
          && (!resourceType || resourceType === (record.detail.resource_type ?? 'unknown')))
        return reply(items, !action && !source && !resourceType ? 1286 : items.length)
      }
      if (url.pathname === '/api/auth/me') return route.fulfill({ json: { ...actor, locale } })
      if (url.pathname === '/api/account/preferences/locale') {
        const preference = route.request().postDataJSON()
        assert.equal(preference.account_id, actor.id)
        return route.fulfill({ json: { locale: preference.locale } })
      }
      if (url.pathname === '/api/account/appearance') return route.fulfill({ json: { version: '1', media: {} } })
      if (url.pathname === '/api/settings/watermark') return route.fulfill({ json: { value: { enabled: false } } })
      return route.fulfill({ json: [] })
    })
    await page.goto(new URL('/audit-logs', server.resolvedUrls.local[0]).href)
    assert.equal(new URL(page.url()).pathname, '/audit-logs')
    await page.waitForFunction(value => document.documentElement.lang === value, locale)
    const table = page.locator('.el-table__body')
    const rowWith = name => table.getByRole('row').filter({ hasText: name })
    const toolLabels = {
      asset_execute_shell: tr('settings.mcp.shell'),
      asset_get_metrics: tr('ai.aiActivity.readZuiXinZhiBiao'),
    }
    const checkToolRows = async labels => {
      for (const { detail } of tools) {
        const row = rowWith(detail.resource_name)
        await row.getByText(labels[detail.execution_label], { exact: true }).waitFor()
        assert.equal((await row.innerText()).includes(detail.execution_label), false)
      }
    }
    const restart = pack.operations['docker.restart']
    const fetch = pack.actions['database.result.fetch']
    for (const label of [fetch, pack.operations['execution.facts'], pack.actions['user.preferences.update'],
      pack.actions['rdp.space.detach'], pack.actions['terminal.open'], pack.messages.unidentifiedAction]) {
      await table.getByText(label, { exact: true }).waitFor()
    }
    for (const [host, key] of [['node-01', 'common.status.unknown'], ['node-02', 'audit.auditPresentation.success']]) {
      const row = rowWith(host)
      await row.getByText(restart, { exact: true }).waitFor()
      await row.getByText(tr(key), { exact: true }).waitFor()
    }
    await rowWith('reports-db').getByText(pack.actions['database.sql.cleanup'], { exact: true }).waitFor()
    await rowWith(pack.operations['authz.credential_management']).getByText(tr('common.status.unknown'), { exact: true }).waitFor()
    assert.equal(await rowWith('legacy-node').locator('.audit-outcome').innerText(), '—')
    assert.equal(await table.getByText(unknownCode, { exact: true }).count(), 0)
    assert.equal(await table.getByText('保存终端设置', { exact: true }).count(), 0)
    await rowWith(pack.operations['execution.facts']).getByText(pack.reasons.connection_failed, { exact: true }).waitFor()
    const splitResultWords = await table.locator('.audit-outcome').evaluateAll(states => states.flatMap(state => {
      const range = document.createRange()
      return [...state.textContent.matchAll(/\p{Script=Latin}+/gu)].filter(word => {
        range.setStart(state.firstChild, word.index)
        range.setEnd(state.firstChild, word.index + word[0].length)
        return range.getClientRects().length > 1
      }).map(word => word[0])
    }))
    assert.deepEqual(splitResultWords, [], 'avoid breaking individual words in localized results')
    const capture = async name => {
      if (!evidence) return
      await page.evaluate(() => document.fonts.ready)
      await page.screenshot({ path: join(evidence, `${locale}-${viewport.width}-${name}.png`), animations: 'disabled' })
    }
    await checkToolRows(toolLabels)
    await capture('list')
    const pagination = page.locator('.audit-pagination')
    const checkPagination = async () => {
      const overflow = await pagination.evaluate(el => el.scrollWidth - el.clientWidth)
      assert.ok(overflow <= 1, `${locale} ${viewport.width}: pagination overflow ${overflow}px`)
    }
    await checkPagination()
    if (touch) {
      await pagination.scrollIntoViewIfNeeded()
      await capture('pagination')
    }
    assert.equal(filters.at(-1).get('page'), '1')
    assert.equal(filters.at(-1).get('limit'), '50')
    assert.equal(filters.at(-1).has('snapshot'), false)
    const details = page.getByRole('dialog', { name: ui('shenJiXiangQing') })
    const sqlRow = rowWith('operations-db')
    await sqlRow.getByText('126 ms', { exact: true }).waitFor()
    if (locale === 'zh-CN' && !touch) {
      await page.setViewportSize({ width: 1025, height: viewport.height })
      await sqlRow.locator('.audit-secondary.audit-duration').waitFor()
      await page.waitForFunction(() => {
        const table = document.querySelector('.audit-table')
        return table.querySelector('.el-table__body').clientWidth <= table.clientWidth
      })
      await checkPagination()
      await checkToolRows(toolLabels)
      await capture('compact-table')
      await page.setViewportSize(viewport)
      await sqlRow.locator('.audit-secondary.audit-duration').waitFor({ state: 'detached' })
      await sqlRow.getByText('126 ms', { exact: true }).waitFor()
    }
    const timeline = details.locator('.audit-timeline')
    for (const { action, detail } of tools) {
      const label = toolLabels[detail.execution_label]
      await rowWith(detail.resource_name).getByRole('button', { name: ui('xiangQing'), exact: true }).click()
      await timeline.getByText(pack.actions[action + '.finish'], { exact: true }).waitFor()
      await details.locator('.audit-detail-fields').getByText(label, { exact: true }).waitFor()
      assert.equal(await details.getByText(label, { exact: true }).count(), 1)
      assert.equal((await details.innerText()).includes(detail.execution_label), false)
      await capture(action + '-details')
      await timeline.locator('summary').first().click()
      const raw = timeline.locator('pre')
      assert.equal(JSON.parse(await raw.innerText()).execution_label, detail.execution_label)
      await raw.scrollIntoViewIfNeeded()
      await capture(action + '-technical')
      await timeline.locator('summary').first().click()
      await raw.waitFor({ state: 'detached' })
      assert.equal((await details.innerText()).includes(detail.execution_label), false)
      await page.keyboard.press('Escape')
      await details.waitFor({ state: 'hidden' })
    }
    await sqlRow.getByRole('button', { name: ui('xiangQing'), exact: true }).click()
    await timeline.getByText(pack.actions['database.sql.dispatched'], { exact: true }).waitFor()
    assert.equal(await timeline.locator('li').count(), 3)
    assert.match(await timeline.locator('time').nth(1).innerText(), /016/)
    assert.equal(await timeline.getByText(actor.username, { exact: true }).count(), 0)
    const geometry = await timeline.locator('summary').evaluateAll(rows => rows.map(row => {
      const column = name => Math.round(row.querySelector(name).getBoundingClientRect().right)
      return [column('.technical'), column('.audit-state')]
    }))
    assert.deepEqual(geometry[0], geometry[1])
    assert.deepEqual(geometry[1], geometry[2])
    await capture('sql-collapsed')
    await timeline.locator('summary').nth(1).click()
    await timeline.getByText('database.sql.dispatched', { exact: true }).waitFor()
    await capture('sql-timeline')
    await page.keyboard.press('Escape')
    await details.waitFor({ state: 'hidden' })
    if (locale === 'zh-CN' && !touch) {
      const row = rowWith('archive')
      await row.getByText(ui('partial'), { exact: true }).waitFor()
      await row.getByRole('button', { name: ui('xiangQing'), exact: true }).click()
      await timeline.getByRole('button', { name: ui('loadMore') }).click()
      await timeline.getByRole('alert').waitFor()
      assert.equal(await timeline.locator('li').count(), 100)
      await timeline.getByRole('button', { name: ui('retry') }).click()
      await timeline.getByText(pack.actions['files.transfer.result'], { exact: true }).waitFor()
      assert.equal(await timeline.locator('li').count(), 101)
      assert.equal(await timeline.getByRole('button', { name: ui('loadMore') }).count(), 0)
      await page.keyboard.press('Escape')
      await details.waitFor({ state: 'hidden' })
    }

    const select = async (name, label, captureOptions = false) => {
      const box = page.getByRole('combobox', { name, exact: true })
      await page.locator('.audit-filters .el-select__wrapper').filter({ has: box }).click()
      if (await box.isEditable()) await box.fill(label)
      const option = page.getByRole('option', { name: label, exact: true })
      await option.waitFor()
      if (captureOptions) await capture('action-filter')
      await option.click()
    }
    assert.equal(filters.at(-1).has('source'), false)
    await select(ui('source'), 'MCP')
    await table.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor({ state: 'detached' })
    assert.equal(filters.at(-1).get('source'), 'mcp')
    await rowWith('Example MCP client').getByText(toolLabels.asset_get_metrics, { exact: true }).waitFor()
    await capture('mcp-source')
    if (!touch && locale === 'zh-CN') {
      await page.reload()
      await table.getByText(toolLabels.asset_get_metrics, { exact: true }).waitFor()
      await page.locator('.audit-filters').getByText('MCP', { exact: true }).waitFor()
      assert.equal(filters.at(-1).get('source'), 'mcp')
    }
    await select(ui('source'), tr('settings.sshGateway.server'))
    await table.getByText(pack.actions['ssh_gateway.key.add'], { exact: true }).waitFor()
    assert.equal(filters.at(-1).get('source'), 'ssh_gateway')
    await select(ui('source'), ui('source'))
    await table.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor()
    assert.equal(filters.at(-1).has('source'), false)

    const unknownRow = rowWith(pack.messages.unidentifiedAction)
    await unknownRow.getByRole('button', { name: ui('xiangQing'), exact: true }).click()
    await details.locator('.audit-detail-fields').getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor()
    assert.equal(await details.getByText(unknownCode, { exact: true }).isVisible(), false)
    await details.getByText(ui('jiShuXiangQing'), { exact: true }).click()
    await details.getByText(unknownCode, { exact: true }).waitFor()
    await capture('unknown-detail')
    await page.keyboard.press('Escape')
    await details.waitFor({ state: 'hidden' })

    const actionRequest = page.waitForRequest(req => new URL(req.url()).pathname === '/api/audit-logs' && new URL(req.url()).searchParams.has('action'))
    await select(ui('actions'), restart, true)
    assert.equal(new URL((await actionRequest).url()).searchParams.get('action'), 'docker.restart')
    const resourceRequest = page.waitForRequest(req => new URL(req.url()).pathname === '/api/audit-logs' && new URL(req.url()).searchParams.has('resource_type'))
    await select(ui('ziYuanType'), pack.resources.asset)
    const params = new URL((await resourceRequest).url()).searchParams
    assert.equal(params.get('action'), 'docker.restart')
    assert.equal(params.get('resource_type'), 'asset')
    await table.getByText(restart, { exact: true }).waitFor()
    await table.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor({ state: 'detached' })
    assert.equal(filters.at(-1).get('resource_type'), 'asset')
    if (locale === 'en-US' && !touch) {
      await page.getByRole('button', { name: ui('reset'), exact: true }).click()
      await checkToolRows(toolLabels)
    }
    const options = page.getByTestId('language-trigger')
    await options.click()
    assert.equal(await page.getByRole('menuitemradio').count(), auditLocales.length)
    if (locale === 'en-US' && !touch) {
      const traditional = await auditLabelPack('zh-TW')
      await page.getByRole('menuitemradio', { name: '繁體中文', exact: true }).click()
      await page.waitForFunction(() => document.documentElement.lang === 'zh-TW')
      await rowWith('node-01').getByText(traditional.operations['docker.restart'], { exact: true }).waitFor()
      await table.getByText(restart, { exact: true }).waitFor({ state: 'detached' })
      const { default: messages } = await server.ssrLoadModule('/src/i18n/zh-TW/index.ts')
      await checkToolRows({
        asset_execute_shell: messages['settings.mcp.shell'],
        asset_get_metrics: messages['ai.aiActivity.readZuiXinZhiBiao'],
      })
    } else {
      await page.keyboard.press('Escape')
    }
    if (locale === 'zh-CN' && !touch) {
      const input = page.getByRole('textbox', { name: ui('actionZhe'), exact: true })
      const actorRequest = actor => page.waitForRequest(req => {
        const url = new URL(req.url())
        return url.pathname === '/api/audit-logs' && url.searchParams.get('actor') === actor
      })
      await capture('active-filters')
      const slow = actorRequest('slow')
      await input.fill('slow')
      await slow
      await table.getByText(restart, { exact: true }).waitFor()
      assert.equal(await page.locator('.audit-table .el-loading-mask').count(), 0)
      await capture('pending-filters')

      const fast = actorRequest('typed')
      await input.fill('ty')
      await input.fill('typed')
      await input.press('Enter')
      await fast
      await table.getByText(restart, { exact: true }).waitFor()
      releaseSlow()
      await page.waitForTimeout(350)
      assert.equal(filters.filter(params => params.get('actor') === 'typed').length, 1)
      assert.equal(filters.some(params => params.get('actor') === 'ty'), false)
      assert.ok(failedRequests.some(url => new URL(url).searchParams.get('actor') === 'slow'))
      assert.equal(await table.getByText(pack.messages.unidentifiedAction, { exact: true }).count(), 0)

      await page.getByRole('button', { name: ui('xiaYiYe'), exact: true }).click()
      const secondRow = fetch
      await table.getByText(secondRow, { exact: true }).waitFor()
      await page.reload()
      await table.getByText(secondRow, { exact: true }).waitFor()
      assert.equal(await input.inputValue(), 'typed')
      await pagination.locator('.el-pager .is-active').filter({ hasText: /^2$/ }).waitFor()
      assert.equal(filters.at(-1).get('page'), '2')
      assert.equal(filters.at(-1).get('snapshot'), 'audit-snapshot')
      assert.equal(await page.locator('.audit-filter-chips').count(), 0)

      const jump = actorRequest('typed')
      await pagination.locator('.el-pagination__jump input').fill('18')
      await pagination.locator('.el-pagination__jump input').press('Enter')
      const jumped = new URL((await jump).url()).searchParams
      assert.equal(jumped.get('page'), '18')
      assert.equal(jumped.get('snapshot'), 'audit-snapshot')
      await pagination.locator('.el-pager .is-active:not(.is-disabled)').filter({ hasText: /^18$/ }).waitFor()
      await capture('pagination')
      const resize = actorRequest('typed')
      await pagination.locator('.el-select__wrapper').click()
      await page.getByRole('option', { name: /^20\s*条/ }).click()
      const resized = new URL((await resize).url()).searchParams
      assert.equal(resized.get('page'), '1')
      assert.equal(resized.get('limit'), '20')
      assert.equal(resized.has('snapshot'), false)
      const selectThree = actorRequest('typed')
      await pagination.locator('.el-pager').getByText('3', { exact: true }).click()
      assert.equal(new URL((await selectThree).url()).searchParams.get('page'), '3')

      const removal = actorRequest('typed')
      const actionFilter = page.locator('.oc-resource-select').filter({
        has: page.getByRole('combobox', { name: ui('actions'), exact: true }),
      })
      await actionFilter.hover()
      await actionFilter.locator('.el-select__clear').click()
      const removed = new URL((await removal).url()).searchParams
      assert.equal(removed.has('snapshot'), false)
      assert.equal(removed.has('action'), false)
      assert.equal(removed.get('page'), '1')
      await pagination.locator('.el-pager .is-active').filter({ hasText: /^\s*1\s*$/ }).waitFor()
      const beforeClear = filters.length
      const clear = actorRequest(null)
      await page.getByRole('button', { name: ui('reset'), exact: true }).click()
      const cleared = new URL((await clear).url()).searchParams
      assert.deepEqual([...cleared.keys()], ['page', 'limit'])
      await table.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor()
      await page.waitForTimeout(350)
      assert.equal(filters.length, beforeClear + 1)
      assert.equal(await input.inputValue(), '')
    }
    assert.deepEqual(errors, [])
    console.log(`Audit page ${locale} ${viewport.width}×${viewport.height}: localized operations, timeline, paging, and filters.`)
  } finally {
    releaseSlow?.()
    await page.close()
  }
}

let browser
try {
  if (evidence) await mkdir(evidence, { recursive: true })
  await server.listen()
  const { applyAccountLocale, tr } = await server.ssrLoadModule('/src/i18n/index.ts')
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM, args: ['--no-sandbox'] })
  for (const locale of auditLocales) {
    const pack = await auditLabelPack(locale)
    applyAccountLocale(locale)
    await Promise.all([
      checkAuditPage(browser, { width: 1440, height: 900 }, locale, pack, tr),
      checkAuditPage(browser, { width: 390, height: 844 }, locale, pack, tr),
    ])
  }
} finally {
  await browser?.close()
  await server.close()
}
