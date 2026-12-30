// Exercise the actual settings route with isolated CA responses. No keys are rotated.
import assert from 'node:assert/strict'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ reducedMotion: 'reduce', viewport: { width: 1280, height: 860 } })
  page.setDefaultTimeout(12000)
  const user = { id: '1', role: 'admin', username: 'tester', enabled: true, locale: 'zh-CN' }
  const fixtures = {
    '/api/auth/me': user,
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/account/appearance': { version: '1', media: {} },
  }
  const offline = { identity: 'workspace:test', can_skip: true, online: false, trusted: false, certificate_updated: false, not_after: '2035-05-16T00:00:00Z' }
  const agent = { agent_id: 'agent:test', host_name: 'edge-01', trusted: true, certificate_updated: true }
  const status = {
    revision: '9007199254740993', phase: 'preparing', expiry_warning: false,
    authorities: [{ id: '1', role: '在役 CA', role_code: 'active', not_after: '2036-01-01T00:00:00Z', serial: '1', fingerprint: 'abc' }],
    workspace: offline, agents: [agent],
  }
  const writes = []
  const errors = []
  let conflict = false
  page.on('pageerror', error => errors.push(error.message))
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path === '/api/agent/ca') return route.fulfill({ json: status })
    if (fixtures[path]) return route.fulfill({ json: fixtures[path] })
    if (!path.startsWith('/api/agent/ca/')) return route.fulfill({ status: 404, json: {} })
    writes.push([path, request.postDataJSON()])
    if (conflict) {
      status.workspace.online = true
      return route.fulfill({ status: 409, json: { code: 'conflict' } })
    }
    return route.fulfill({ status: 204 })
  })
  const panel = page.locator('.agent-certificates')
  const normal = panel.locator('.certificate-actions .oc-stable-loading')
  const skip = panel.locator('.certificate-actions .is-link')
  const dialog = page.locator('.oc-confirm-dialog:visible')
  const confirm = dialog.locator('.confirm-submit')
  const checkbox = dialog.locator('.skip-confirmation')
  const reload = async () => {
    await page.goto(new URL('/settings/agents', server.resolvedUrls.local[0]).href)
    await normal.waitFor()
  }
  const checkWidth = async () => {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), true)
    for (const element of [dialog, checkbox, panel.locator('.certificate-actions')]) {
      assert.ok(await element.evaluate(el => el.scrollWidth <= el.clientWidth + 1))
    }
  }

  const [active] = status.authorities
  const soon = new Date(Date.now() + 7 * 86400000).toISOString()
  const expired = new Date(Date.now() - 86400000).toISOString()
  status.workspace = { ...offline, online: true, trusted: true, certificate_updated: true }
  for (const [notAfter, rootExpiry, warning] of [
    [soon, active.not_after, /保持节点在线/],
    [soon, soon, /到期前切换 CA/],
    [expired, active.not_after, /已过期.*原密钥/],
  ]) {
    status.workspace.not_after = notAfter
    status.authorities = [{ ...active, not_after: rootExpiry }]
    await reload()
    await panel.getByText(warning).waitFor()
  }
  user.locale = 'en-US'
  status.authorities = [active, { ...active, id: '2', role: '待启用 CA', role_code: 'next' }]
  status.workspace = { ...offline }
  await reload()
  assert.equal(await panel.locator('.el-alert').count(), 0)
  assert.equal(await panel.getAttribute('aria-label'), 'Certificate management')
  assert.equal(await page.locator('#settings-agents h2').innerText(), 'Certificate management')
  assert.equal(await page.locator('.settings-navigation a[href="/settings/agents"]').innerText(), 'Certificate management')
  await panel.getByText('Active CA', { exact: true }).waitFor()
  await panel.getByText('Next CA', { exact: true }).waitFor()
  await panel.locator('.el-collapse-item__header').click()
  await panel.locator('dt').filter({ hasText: 'Next CA' }).waitFor()
  assert.doesNotMatch(await panel.innerText(), /在役|待启用/)
  user.locale = 'zh-CN'
  status.authorities = [active]

  status.phase = 'transition'
  status.workspace = { ...offline, online: true, can_skip: false, trusted: true }
  await reload()
  assert.ok(await normal.isDisabled())
  assert.equal(await panel.locator('.el-alert').count(), 0)
  await panel.getByText('等待换证', { exact: true }).waitFor()
  // Returning from AI Workspace must pick up revocation even while settings stays mounted.
  await page.locator('[data-settings-link="ai-workspace-settings"]').click()
  await page.waitForURL('**/settings/ai-workspace')
  delete status.workspace
  await page.locator('[data-settings-link="agent-settings"]').click()
  await page.waitForURL('**/settings/agents')
  await panel.getByText(/Sandbox Connector/).waitFor({ state: 'hidden' })
  assert.ok(await normal.isEnabled())

  for (const { phase = 'preparing', workspace, agents = [agent], ready = false } of [
    { phase: 'stable', ready: true },
    { workspace: { online: true } },
    { workspace: { online: true, not_after: undefined } },
    { workspace: { can_skip: false } },
    { agents: [{ ...agent, trusted: false }] },
    { phase: 'transition', agents: [{ ...agent, certificate_updated: false }] },
    { workspace: { trusted: true }, ready: true },
  ]) {
    status.phase = phase
    status.workspace = { ...offline, ...workspace }
    status.agents = agents
    await reload()
    assert.equal(await panel.locator('.el-alert').count(), 0)
    assert.equal(await skip.count(), 0)
    assert.equal(await normal.isEnabled(), ready)
  }
  await normal.click()
  await confirm.click()
  await dialog.waitFor({ state: 'hidden' })
  assert.deepEqual(writes.shift(), ['/api/agent/ca/cutover', { revision: status.revision }])

  status.workspace = { ...offline }
  await reload()
  await panel.locator('.agent-progress').getByText('等待确认', { exact: true }).waitFor()
  assert.ok(await normal.isDisabled())
  await skip.click()
  await checkbox.waitFor()
  assert.match(await dialog.innerText(), /切换 CA 签发.*原密钥绑定和所有卷/)
  assert.ok(await confirm.isDisabled())
  await checkWidth()
  await checkbox.click()
  await dialog.locator('.confirm-cancel').click()
  await dialog.waitFor({ state: 'hidden' })
  await skip.click()
  assert.ok(await confirm.isDisabled())
  await checkbox.click()
  // A poll detecting a reconnect must invalidate the open confirmation.
  status.workspace.online = true
  await dialog.waitFor({ state: 'hidden' })
  await panel.getByText(/状态已变化/).waitFor()
  assert.equal(writes.length, 0)

  await page.setViewportSize({ width: 360, height: 740 })
  for (const [phase, action] of [['preparing', 'cutover'], ['transition', 'retire'], ['retiring', 'finalize']]) {
    user.locale = action === 'finalize' ? 'de-DE' : 'zh-CN'
    status.phase = phase
    status.workspace = { ...offline, trusted: phase === 'transition' }
    await reload()
    assert.equal(await panel.locator('.el-alert').count(), 0)
    await skip.click()
    await checkbox.waitFor()
    assert.ok(await confirm.isDisabled())
    await checkWidth()
    await checkbox.click()
    conflict = action === 'retire'
    await confirm.click()
    await dialog.waitFor({ state: 'hidden' })
    if (conflict) {
      await panel.getByText(/状态已变化/).waitFor()
      await skip.waitFor({ state: 'hidden' })
    }
    assert.deepEqual(writes.shift(), ['/api/agent/ca/' + action, { revision: status.revision, skip_offline_workspace: offline.identity }])
  }
  assert.deepEqual(writes, [])
  assert.deepEqual(errors, [])
  console.log('Certificate management passed: localization, expiry warnings, offline-only skip, explicit confirmation, stale state, conflict, ordinary requests and narrow layouts.')
} finally {
  await browser?.close()
  await server.close()
}
