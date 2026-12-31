// Exercise the real settings route without enrolling a node or changing a user's policy.
import assert from 'node:assert/strict'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ reducedMotion: 'reduce', viewport: { width: 1440, height: 940 } })
  const user = { id: '1', role: 'admin', username: 'tester', enabled: true, locale: 'zh-CN' }
  const fixtures = {
    '/api/auth/me': user,
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/account/appearance': { version: '1', media: {} },
  }
  const node = {
    registered: false, online: false, compatible: false, protocol: 0, version: '',
    config_revision: '1',
    config: {
      cpu: 1, memory_mib: 2048, disk_gib: 5, task_timeout_seconds: 1800, idle_minutes: 15,
      max_concurrent: 4, total_disk_gib: 50, retention_days: 0,
    },
    resources: {
      ready: true, backend: 'docker', cpu_percent: 20, memory_used_mib: 2048, memory_total_mib: 8192,
      disk_used_mib: 10240, disk_total_mib: 65536, running: 1, volumes: 2, reserved_gib: 10, active_tasks: 1,
    },
  }
  const requests = []
  let advertised = 'agent.example.com:19091'
  const updates = []
  const revocations = []
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (!path.startsWith('/api/settings/ai-workspace')) return route.fulfill({ json: fixtures[path] ?? [] })
    requests.push(request.method())
    if (path === '/api/settings/ai-workspace/revoke') {
      assert.equal(request.method(), 'POST')
      revocations.push(request.postDataJSON())
      Object.assign(node, { registered: false, online: false, identity: undefined })
      return route.fulfill({ status: 204 })
    }
    if (request.method() === 'POST') {
      assert.equal(path, '/api/settings/ai-workspace/registration')
      return route.fulfill({ json: {
        panel_tag: 'v1.0.0', token: 'fixture_only', grpc_port: 7443, grpc_endpoint: advertised,
        expires_at: new Date(Date.now() + 60000).toISOString(),
      } })
    }
    if (request.method() === 'PUT') {
      const { config_revision, ...config } = request.postDataJSON()
      if (config_revision !== node.config_revision)
        return route.fulfill({ status: 409, json: { code: 'setting_changed' } })
      updates.push(config)
      node.config = config
      node.config_revision = String(Number(config_revision) + 1)
    }
    return route.fulfill({ json: node })
  })
  const address = new URL('/settings/ai-workspace', server.resolvedUrls.local[0]).href
  const panel = page.locator('#settings-ai-workspace')
  const fields = panel.locator('.fields input')
  const save = panel.locator('button[type="submit"]')
  const register = panel.getByRole('button', { name: '注册 Sandbox 节点' })
  await page.goto(address)
  await register.waitFor()
  assert.equal(await fields.count(), 0)
  assert.deepEqual(requests, ['GET'])
  await register.click()
  const command = await panel.locator('pre').textContent()
  assert.ok(command.includes('/releases/download/v1.0.0/install-sandbox.sh'))
  assert.ok(command.includes("--grpc 'agent.example.com:19091' --prompt-token"))
  assert.doesNotMatch(command, /fixture_only|--token/)
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'])
  await panel.getByRole('button', { name: '复制注册令牌' }).click()
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), 'fixture_only')
  const endpoint = panel.locator('.endpoint input')
  await endpoint.fill("bad'endpoint:9091")
  assert.equal(await panel.locator('pre').count(), 0)
  await endpoint.fill('[2001:db8::10]:9091')
  assert.match(await panel.locator('pre').textContent(), /--grpc '\[2001:db8::10\]:9091'/)
  advertised = ''
  await register.click()
  await panel.locator('pre').filter({ hasText: "--grpc '127.0.0.1:7443'" }).waitFor()
  const reenroll = panel.getByRole('button', { name: '重新注册已有节点' })
  await reenroll.click()
  await panel.locator('pre').filter({ hasText: '--upgrade' }).waitFor()
  assert.doesNotMatch(await panel.locator('pre').textContent(), /--panel|--grpc|fixture_only/)
  assert.equal(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]).includes('fixture_only')), false)

  const identity = 'sandbox:' + '1'.repeat(32)
  Object.assign(node, { registered: true, identity, online: true, compatible: true, version: 'v1.0.0', protocol: 5,
    applied_config: node.config, applied_revision: '1' })
  await fields.first().waitFor()
  assert.equal(await fields.count(), 8)
  assert.equal(await panel.locator('pre').count(), 0)
  assert.deepEqual(await panel.locator('.metrics dt').allTextContents(), ['CPU', '内存', '磁盘', '节点可用空间', '已分配磁盘', '并发任务', '运行中的容器', '持久化卷'])
  assert.match(await panel.innerText(), /2.0 GiB \/ 8.0 GiB/)
  assert.equal(await save.isDisabled(), true)
  const fill = async (index, amount) => {
    await fields.nth(index).fill(String(amount))
    await fields.nth(index).blur()
  }
  await panel.getByText('稀疏文件', { exact: true }).click()
  await fill(5, 4)
  await panel.getByRole('alert').waitFor()
  assert.equal(await save.isDisabled(), true)
  await fill(5, 20)
  assert.equal(await save.isEnabled(), true)
  const refresh = panel.getByRole('button', { name: '刷新状态' })
  node.resources.ready = false
  await refresh.click()
  await panel.getByText('执行服务不可用').waitFor()
  assert.equal(await fields.nth(5).inputValue(), '20', 'refresh preserves edits')
  node.online = false
  await refresh.click()
  await panel.getByText('离线', { exact: true }).waitFor()
  await reenroll.click()
  const upgrade = await panel.locator('pre').textContent()
  assert.ok(upgrade.includes('--upgrade --prompt-token'))
  assert.doesNotMatch(upgrade, /--panel|--grpc/)
  await endpoint.fill('new.example.com:19091')
  assert.match(await panel.locator('pre').textContent(), /--upgrade --grpc 'new.example.com:19091'/)
  const previous = node.config
  await save.click()
  await panel.getByText('设置已保存，等待节点应用。').waitFor()
  await panel.locator('.pending summary').click()
  assert.match(await panel.locator('.pending').innerText(), /50/)
  assert.deepEqual(updates, [{ ...previous, sparse: true, total_disk_gib: 20, network: { mode: 'open', rules: [], variables: [] } }])
  await fill(7, 30)
  await save.click()
  await page.getByText(/闲置满 30 天/).waitFor()
  await page.keyboard.press('Escape')
  assert.equal(updates.length, 1, 'cancelling the deletion policy leaves retention disabled')
  await panel.getByRole('button', { name: '取消', exact: true }).click()
  node.config = { ...node.config, retention_days: 1 }
  node.config_revision = '3'
  await refresh.click()
  await page.waitForFunction(() => document.querySelectorAll('.fields input')[7]?.value === '1')
  await fill(0, 2)
  node.config = { ...node.config, retention_days: 0 }
  node.config_revision = '4'
  await save.click()
  const reload = panel.getByRole('button', { name: '放弃草稿并重新加载' })
  await reload.waitFor()
  assert.equal(await fields.first().inputValue(), '2')
  assert.equal(node.config.retention_days, 0)
  assert.equal(await save.isDisabled(), true)
  await reload.click()
  await fill(0, 3)
  node.config = { ...node.config, disk_gib: 6 }
  node.config_revision = '5'
  await refresh.click()
  await reload.waitFor()
  assert.equal(await fields.first().inputValue(), '3')
  assert.equal(await save.isDisabled(), true, 'polling cannot rebase a stale draft')
  await reload.click()
  assert.equal(await fields.nth(2).inputValue(), '6')
  node.online = true
  node.resources.config_pending = true
  await refresh.click()
  await panel.getByText('节点保存设置失败，正在重试').waitFor()
  assert.equal(await panel.locator('.pending').count(), 1)
  Object.assign(node, { applied_config: node.config, applied_revision: node.config_revision })
  Object.assign(node.resources, { ready: true, config_pending: false })
  await refresh.click()
  await panel.getByText('在线', { exact: true }).waitFor()
  assert.equal(await panel.locator('.pending').count(), 0)
  const net = panel.locator('.egress')
  await net.getByText('仅允许例外', { exact: true }).click()
  await net.getByText('添加例外').click()
  await net.getByLabel('IP', { exact: true }).fill('192.0.2.5')
  await net.getByLabel('端口').fill('50-55')
  assert.ok(await save.isDisabled())
  await net.getByLabel('端口').fill('7890')
  await net.getByLabel('备注').fill('软件源代理')
  await net.getByText('添加变量').click()
  await net.getByLabel('变量名').fill('LD_PRELOAD')
  assert.ok(await save.isDisabled())
  await net.getByLabel('变量名').fill('HTTPS_PROXY')
  await net.getByLabel('变量值').fill('http://192.0.2.5:7890')
  const capture = async name => {
    if (process.env.OPSCAIRN_QA_DIR) {
      await page.waitForTimeout(300)
      await net.screenshot({ path: process.env.OPSCAIRN_QA_DIR + '/' + name + '.png' })
    }
  }
  await capture('desktop')
  await save.click()
  await panel.locator('.pending').waitFor()
  assert.deepEqual(updates.at(-1).network, {
    mode: 'restricted', rules: [{ ip: '192.0.2.5', protocol: 'tcp', ports: '7890', note: '软件源代理' }],
    variables: [{ name: 'HTTPS_PROXY', value: 'http://192.0.2.5:7890' }],
  })
  await net.getByText('离线', { exact: true }).click()
  assert.ok(await save.isDisabled())
  await net.locator('.rule-row button').click()
  await net.locator('.env-row button').click()
  assert.ok(await save.isEnabled())
  await panel.getByRole('button', { name: '取消', exact: true }).click()
  assert.equal(await net.getByLabel('端口').inputValue(), '7890')
  const revoke = panel.getByRole('button', { name: '吊销 Sandbox' })
  await revoke.click()
  await page.getByText(/旧会话将从空工作区开始/).waitFor()
  await page.keyboard.press('Escape')
  assert.equal(revocations.length, 0)
  await page.setViewportSize({ width: 390, height: 844 })
  await page.waitForTimeout(300)
  await capture('mobile')
  assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth))
  await revoke.click()
  await page.locator('.oc-confirm-dialog .confirm-submit').click()
  await register.waitFor()
  assert.deepEqual(revocations, [{ identity }])
  assert.equal(await fields.count(), 0)
  const before = requests.length
  user.role = 'user'
  await page.goto(address)
  await page.getByText(/403/).first().waitFor()
  assert.equal(await panel.count(), 0)
  assert.equal(requests.length, before, 'ordinary users never fetch node settings')
  console.log('AI Workspace registration, refresh, limits, offline save, retention, mobile layout and access checks passed.')
} finally {
  await browser?.close()
  await server.close()
}
