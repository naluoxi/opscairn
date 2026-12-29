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
    config: {
      cpu: 1, memory_mib: 2048, disk_gib: 5, task_timeout_seconds: 1800, idle_minutes: 15,
      max_concurrent: 4, total_disk_gib: 50, retention_days: 0,
    },
    resources: {
      ready: true, cpu_percent: 20, memory_used_mib: 2048, memory_total_mib: 8192,
      disk_used_mib: 10240, disk_total_mib: 65536, running: 1, volumes: 2, reserved_gib: 10, active_tasks: 1,
    },
  }
  const requests = []
  const updates = []
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (!path.startsWith('/api/settings/ai-workspace')) return route.fulfill({ json: fixtures[path] ?? [] })
    requests.push(request.method())
    if (request.method() === 'POST') {
      assert.equal(path, '/api/settings/ai-workspace/registration')
      return route.fulfill({ json: {
        panel_tag: 'v1.0.0', token: 'fixture_only', grpc_port: 7443, expires_at: new Date(Date.now() + 60000).toISOString(),
      } })
    }
    if (request.method() === 'PUT') {
      updates.push(request.postDataJSON())
      node.config = updates.at(-1)
    }
    return route.fulfill({ json: node })
  })
  const address = new URL('/settings/ai-workspace', server.resolvedUrls.local[0]).href
  const panel = page.locator('#settings-ai-workspace')
  const fields = panel.locator('input')
  const save = panel.locator('button[type="submit"]')
  const register = panel.getByRole('button', { name: '注册 Sandbox 节点' })
  await page.goto(address)
  await register.waitFor()
  assert.equal(await fields.count(), 0)
  assert.deepEqual(requests, ['GET'])
  await register.click()
  const command = await panel.locator('pre').textContent()
  assert.ok(command.includes('/releases/download/v1.0.0/install-sandbox.sh'))
  assert.ok(command.includes("--grpc '127.0.0.1:7443' --token 'fixture_only'"))
  assert.equal(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]).includes('fixture_only')), false)

  Object.assign(node, { registered: true, online: true, compatible: true, version: 'v1.0.0', protocol: 1 })
  await fields.first().waitFor()
  assert.equal(await fields.count(), 8)
  assert.equal(await panel.locator('pre').count(), 0)
  assert.deepEqual(await panel.locator('.metrics dt').allTextContents(), ['CPU', '内存', '磁盘', '已分配磁盘', '并发任务', '运行中的容器', '持久化卷'])
  assert.match(await panel.innerText(), /2.0 GiB \/ 8.0 GiB/)
  assert.equal(await save.isDisabled(), true)
  const fill = async (index, amount) => {
    await fields.nth(index).fill(String(amount))
    await fields.nth(index).blur()
  }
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
  await panel.getByRole('button', { name: /重新生成/ }).click()
  const upgrade = await panel.locator('pre').textContent()
  assert.ok(upgrade.includes("--upgrade --token 'fixture_only'"))
  assert.doesNotMatch(upgrade, /--panel|--grpc/)
  const previous = node.config
  await save.click()
  await panel.getByText('已保存').waitFor()
  assert.deepEqual(updates, [{ ...previous, total_disk_gib: 20 }])
  await fill(7, 30)
  await save.click()
  await page.getByText(/闲置满 30 天/).waitFor()
  await page.keyboard.press('Escape')
  assert.equal(updates.length, 1, 'cancelling the deletion policy leaves retention disabled')
  await page.setViewportSize({ width: 390, height: 844 })
  await page.waitForTimeout(300)
  assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth))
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
