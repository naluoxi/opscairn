import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { createServer } from 'vite'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false } })
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ reducedMotion: 'reduce', viewport: { width: 1440, height: 940 } })
  page.setDefaultTimeout(8000)
  const errors = []
  page.on('pageerror', error => errors.push(error))
  const capture = async name => {
    if (!process.env.OPSCAIRN_QA_DIR) return
    await mkdir(process.env.OPSCAIRN_QA_DIR, { recursive: true })
    await page.waitForTimeout(250)
    await page.screenshot({ path: process.env.OPSCAIRN_QA_DIR + '/' + name + '.png' })
  }
  const title = '应用部署与数据备份'
  const conversation = { id: '1', title, title_generated: true, model_id: 'm', tool_version: 12 }
  const volumes = [1, 2, 3, 4].map(id => ({
    instance: String(id).repeat(32), revision: 'a'.repeat(32), conversation_id: String(id),
    username: id === 1 ? 'tester' : 'member', title: id === 1 ? title : '', owned: id === 1,
    gib: 5, allocated: id * 32000000, sparse: true, running: id !== 3, active: id === 4 ? 1 : 0,
    pinned: id === 2, last_used: '2026-01-02T03:00:00Z', expires: id === 2 || id === 4 ? undefined : '2027-01-02T03:00:00Z',
  }))
  const settings = '/api/settings/ai-workspace'
  const chat = '/api/ai/conversations/1'
  const fixtures = {
    '/api/auth/me': { id: '1', role: 'admin', username: 'tester', enabled: true, locale: 'zh-CN' },
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/account/appearance': { version: '1', media: {} },
    '/api/account/ai-preferences': { running_input_mode: 'steer', version: '1' },
    '/api/ai/models': [{ id: 'm', name: '测试模型', protocol: 'responses' }],
    '/api/ai/conversations': { items: [conversation] },
    [chat + '/metadata']: conversation,
    [chat]: [{ id: '3', status: 'completed', input: '请检查备份。', output: '已完成。',
      created_at: '2026-01-02T03:00:00Z', usage: {}, segments: [], tools: [] }],
    [chat + '/execution']: { mode: 'request', mode_version: '1', operations: [] },
    [settings]: { registered: true, online: true, compatible: true, protocol: 5, version: 'test',
      config_revision: '1', applied_revision: '1', config: { sparse: true, cpu: 1, memory_mib: 2048,
        disk_gib: 5, task_timeout_seconds: 1800, idle_minutes: 15, max_concurrent: 4, total_disk_gib: 50, retention_days: 30 },
      resources: { backend: 'docker', ready: true, volumes: 4, running: 3, reserved_gib: 20, active_tasks: 1,
        disk_used_mib: 1024, disk_total_mib: 20480, memory_used_mib: 512, memory_total_mib: 4096, cpu_percent: 12 } },
    [settings + '/volumes']: volumes,
    [chat + '/workspace']: [volumes[0]],
  }
  const actions = []
  const deletes = []
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path === chat && request.method() === 'DELETE') {
      deletes.push(request.headers()['x-confirm-workspace'])
      if (deletes.length === 1) return route.fulfill({ status: 409, json: { code: 'workspace_pinned', guard: 'token' } })
      return route.fulfill({ status: 204 })
    }
    if (request.method() === 'POST' && (path === chat + '/workspace' || path.startsWith(settings + '/volumes/'))) {
      const { action, instance, after } = request.postDataJSON()
      const v = volumes.find(v => v.instance === instance)
      actions.push([v.conversation_id, action])
      if (action === 'browse') return route.fulfill({ json: { entries: [{
        file: true, name: after ? 'second.txt' : 'sample.txt', size: 5, modified: 1798000000,
      }], after: after ? '' : 'sample.txt' } })
      if (action === 'preview') return route.fulfill({ json: { content: '<iframe>test</iframe>', truncated: false } })
      if (action === 'download') return route.fulfill({ body: 'hello' })
      if (action === 'pin') v.pinned = true
      if (action === 'release') v.running = false
      if (action === 'remove' && v.conversation_id === '3') return route.fulfill({ status: 409, json: { error: '正在使用' } })
      return route.fulfill({ status: 204 })
    }
    if (!(path in fixtures) && !path.startsWith('/api/ai/')) return route.fulfill({ status: 404, json: {} })
    return route.fulfill({ json: fixtures[path] ?? [] })
  })
  const go = path => page.goto(new URL(path, server.resolvedUrls.local[0]).href)
  const button = (name, root = page) => root.getByRole('button', { name, exact: true })
  const manage = button('管理工作区')
  const dialog = page.locator('.manager')
  const confirm = page.locator('.oc-confirm-dialog .confirm-submit')
  await go('/settings/ai-workspace')
  await manage.click()
  await dialog.locator('.volume').first().waitFor()
  assert.equal(await button('浏览文件').count(), 1)
  await capture('manager')
  await button('更多操作').first().click()
  await page.getByRole('menuitem', { name: '打开会话' }).waitFor()
  await capture('actions')
  await button('更多操作').first().click()
  await dialog.getByPlaceholder('搜索会话、编号或用户').fill('member')
  assert.equal(await dialog.locator('.volume').count(), 3)
  await dialog.getByPlaceholder('搜索会话、编号或用户').fill('')
  await dialog.locator('.columns input').check()
  await dialog.locator('.batch button').last().click()
  await confirm.click()
  await dialog.getByText(/正在使用/).waitFor()
  assert.deepEqual(actions, [['1', 'remove'], ['3', 'remove']])
  await page.setViewportSize({ width: 390, height: 844 })
  await capture('manager-mobile')
  assert.ok(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth))
  await page.setViewportSize({ width: 1440, height: 940 })
  await go('/ai/1')
  await manage.waitFor()
  await capture('chat')
  await manage.click()
  await button('浏览文件').click()
  await button('sample.txt').click()
  await page.locator('.files pre').getByText('<iframe>test</iframe>').waitFor()
  await button('返回目录').click()
  const downloaded = page.waitForEvent('download')
  await page.locator('.entry .el-button').click()
  assert.equal((await downloaded).suggestedFilename(), 'sample.txt')
  await button('下一页').click()
  await button('second.txt').waitFor()
  await capture('files')
  await page.keyboard.press('Escape')
  await page.locator('.files').waitFor({ state: 'hidden' })
  await button('固定').click()
  await button('取消固定').waitFor()
  await button('更多操作').click()
  await page.getByRole('menuitem', { name: '释放容器' }).click()
  await dialog.getByText('已停止', { exact: true }).waitFor()
  await page.setViewportSize({ width: 390, height: 844 })
  await capture('chat-mobile')
  await page.keyboard.press('Escape')
  await page.setViewportSize({ width: 1440, height: 940 })
  await page.locator('.history-item').first().hover()
  await page.locator('.history-more').first().click()
  await page.locator('.oc-action-danger:visible').filter({ hasText: '删除' }).first().click()
  await confirm.click()
  await page.getByText(/此会话有固定工作区/).waitFor()
  assert.deepEqual(deletes, [undefined])
  await confirm.click()
  await page.waitForURL('**/ai/new')
  assert.deepEqual(deletes, [undefined, 'token'])
  assert.deepEqual(errors, [])
  console.log('Workspace management, protected batch removal, file browser, downloads and pinned chat deletion passed.')
} finally {
  await browser?.close()
  await server.close()
}
