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
  ['docker.restart.outcome_unknown', 'unknown', 'asset', 'node-01', undefined],
  ['database.result.fetch_requested', 'requested', 'database_connection', 'inventory-db', undefined],
  ['execution.facts.failed', 'failed', undefined, undefined, 'connection_failed'],
  ['user.preferences.update', 'succeeded', 'user', actor.username, undefined],
  ['rdp.space.detach', 'succeeded', 'asset', 'desktop-01', undefined],
  ['terminal.open', 'unknown', 'asset', 'legacy-node', undefined],
  [unknownCode, 'unknown', undefined, undefined, undefined],
  ['docker.restart.completed', 'succeeded', 'asset', 'node-02', undefined],
  ['database.sql.cleanup', 'unknown', 'database_connection', 'reports-db', 'cleanup_pending'],
  ['authz.denied', 'unknown', 'credential', undefined, 'storage_error', 'credential_management'],
  ['mcp.tool.finish', 'succeeded', 'mcp_grant', 'Example MCP client'],
  ['ssh_gateway.key.add', 'succeeded', 'user', 'SSH user'],
].map(([action, outcome, resource_type, resource_name, reason_code, change_kind], i) => ({
  id: String(801 + i),
  actor: actor.username,
  action,
  target: `fixture-target-${i}`,
  created_at: `2026-11-28T02:${27 - i}:00Z`,
  detail: {
    version: 1, outcome, resource_type, resource_name, reason_code, change_kind,
    execution_label: action === 'mcp.tool.finish' ? 'asset_get_metrics' : undefined,
  },
}))

async function checkAuditPage(browser, viewport, locale, pack, tr) {
  const ui = key => tr(`audit.auditLogView.${key}`)
  const touch = viewport.width < 900
  const page = await browser.newPage({ viewport, isMobile: touch, hasTouch: touch, reducedMotion: 'reduce', timezoneId: 'Asia/Shanghai' })
  let releaseSlow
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
      if (url.pathname === '/api/audit-logs/options') return route.fulfill({ json: codes })
      if (url.pathname === '/api/audit-logs') {
        const params = url.searchParams
        const action = params.get('action')
        const source = params.get('source')
        const resourceType = params.get('resource_type')
        filters.push(params)
        if (params.get('actor') === 'slow') {
          return new Promise(resolve => { releaseSlow = resolve })
            .then(() => route.fulfill({ json: { items: [records[6]], next_cursor: '' } }))
            .catch(() => {})
        }
        if (params.get('actor') === 'typed') {
          const secondPage = params.get('cursor') === 'page-two'
          return route.fulfill({ json: {
            items: [records[secondPage ? 1 : 0]], next_cursor: secondPage ? '' : 'page-two',
          } })
        }
        const items = records.filter(record => (!action || action === record.action)
          && (!source || record.action.startsWith(source + '.'))
          && (!resourceType || resourceType === (record.detail.resource_type ?? 'unknown')))
        return route.fulfill({ json: { items, next_cursor: '' } })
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
    await capture('list')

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
    await rowWith('Example MCP client').getByText('asset_get_metrics', { exact: true }).waitFor()
    await capture('mcp-source')
    if (!touch && locale === 'zh-CN') {
      await page.reload()
      await table.getByText('asset_get_metrics', { exact: true }).waitFor()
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
    const details = page.getByRole('dialog', { name: ui('shenJiXiangQing') })
    await details.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor()
    assert.equal(await details.getByText(unknownCode, { exact: true }).isVisible(), false)
    await details.getByText(ui('jiShuXiangQing'), { exact: true }).click()
    await details.getByText(unknownCode, { exact: true }).waitFor()
    await capture('unknown-detail')
    await page.keyboard.press('Escape')
    await details.waitFor({ state: 'hidden' })

    const restartUnknown = pack.actions['docker.restart.outcome_unknown']
    const actionRequest = page.waitForRequest(req => new URL(req.url()).pathname === '/api/audit-logs' && new URL(req.url()).searchParams.has('action'))
    await select(ui('actions'), restartUnknown, true)
    assert.equal(new URL((await actionRequest).url()).searchParams.get('action'), 'docker.restart.outcome_unknown')
    const resourceRequest = page.waitForRequest(req => new URL(req.url()).pathname === '/api/audit-logs' && new URL(req.url()).searchParams.has('resource_type'))
    await select(ui('ziYuanType'), pack.resources.asset)
    const params = new URL((await resourceRequest).url()).searchParams
    assert.equal(params.get('action'), 'docker.restart.outcome_unknown')
    assert.equal(params.get('resource_type'), 'asset')
    await table.getByText(restart, { exact: true }).waitFor()
    await table.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor({ state: 'detached' })
    assert.equal(filters.at(-1).get('resource_type'), 'asset')
    const options = page.getByTestId('language-trigger')
    await options.click()
    assert.equal(await page.getByRole('menuitemradio').count(), auditLocales.length)
    if (locale === 'en-US' && !touch) {
      const traditional = await auditLabelPack('zh-TW')
      await page.getByRole('menuitemradio', { name: '繁體中文', exact: true }).click()
      await page.waitForFunction(() => document.documentElement.lang === 'zh-TW')
      await table.getByText(traditional.operations['docker.restart'], { exact: true }).waitFor()
      await table.getByText(restart, { exact: true }).waitFor({ state: 'detached' })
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
      await page.getByText(tr('audit.auditLogView.diYe', { pageIndex: 2 }), { exact: true }).waitFor()
      assert.equal(filters.at(-1).get('cursor'), 'page-two')
      assert.equal(await page.locator('.audit-filter-chips').count(), 0)

      const removal = actorRequest('typed')
      const actionFilter = page.locator('.oc-resource-select').filter({
        has: page.getByRole('combobox', { name: ui('actions'), exact: true }),
      })
      await actionFilter.hover()
      await actionFilter.locator('.el-select__clear').click()
      const removed = new URL((await removal).url()).searchParams
      assert.equal(removed.has('cursor'), false)
      assert.equal(removed.has('action'), false)
      await page.getByText(tr('audit.auditLogView.diYe', { pageIndex: 1 }), { exact: true }).waitFor()
      const beforeClear = filters.length
      const clear = actorRequest(null)
      await page.getByRole('button', { name: ui('reset'), exact: true }).click()
      const cleared = new URL((await clear).url()).searchParams
      assert.deepEqual([...cleared.keys()], ['limit'])
      await table.getByText(pack.messages.unidentifiedAction, { exact: true }).waitFor()
      await page.waitForTimeout(350)
      assert.equal(filters.length, beforeClear + 1)
      assert.equal(await input.inputValue(), '')
    }
    assert.deepEqual(errors, [])
    console.log(`Audit page ${locale} ${viewport.width}×${viewport.height}: localized rows, history, unknown details, and raw filter query.`)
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
