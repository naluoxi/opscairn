// Exercise real chat and settings routes. Only the HTTP responses use test data.
import assert from 'node:assert/strict'
import { createServer } from 'vite'
import { mkdir } from 'node:fs/promises'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({
  server: { host: '127.0.0.1', port: 0, hmr: false },
  plugins: [{
    name: 'library-download-fixture',
    configureServer(server) {
      // Keep the execution stream alive while exercising the composer.
      server.middlewares.use('/api/ai/conversations/1/execution/events', (_, response) => {
        response.writeHead(200, { 'Content-Type': 'text/event-stream' })
        response.write('data: {"type":"ready"}\n\n')
      })
      // Chromium dispatches native file downloads outside Playwright's route handler.
      server.middlewares.use('/api/ai/library/30', (_, response) => {
        response.writeHead(200, { 'Content-Disposition': 'attachment; filename="inventory.json"' })
        response.end('{}')
      })
    },
  }],
})
let browser
try {
  await server.listen()
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const page = await browser.newPage({ reducedMotion: 'reduce', viewport: { width: 1440, height: 940 } })
  page.setDefaultTimeout(9000)
  const errors = []
  page.on('pageerror', error => errors.push(error))
  const capture = async name => {
    if (!process.env.LIBRARY_SCREENSHOTS) return
    await mkdir(process.env.LIBRARY_SCREENSHOTS, { recursive: true })
    await page.screenshot({ path: process.env.LIBRARY_SCREENSHOTS + '/' + name + '.png' })
  }
  const limits = { max_bytes: 2 ** 30, quota_bytes: 10 * 2 ** 30, retention_days: 0 }
  const conversation = { id: '1', title: '应用部署与数据备份', title_generated: true, model_id: 'm', tool_version: 12 }
  const conversations = [conversation, { ...conversation, id: '2', title: '日志分析与网络排查' }]
  const timestamp = '2026-12-29T03:00:00Z'
  const files = ['inventory.json', 'backup-2026-12-28.tar.gz', 'nginx-access.log', '月度巡检报告.pdf', 'api-gateway.yaml', 'dashboard.png'].map((name, i) => ({
    id: String(30 + i), name, source: i % 2 ? 'delivery' : 'upload', size_bytes: [13070, 543001220, 6119504, 3592128, 917, 103888][i],
    media_type: 'application/octet-stream', created_at: timestamp, expires_at: i % 2 ? undefined : '2027-01-29T03:00:00Z',
    conversation_id: i === 2 ? '2' : '1', turn_id: '3', conversation_title: conversations[i === 2 ? 1 : 0].title,
  }))
  const turns = [{
    id: '3', status: 'completed', input: '帮我备份这个应用的数据。', output: '备份已完成，文件可以下载。',
    reasoning_summary: '', created_at: timestamp, usage: {}, attachments: [files[0]],
    segments: [{ type: 'web_sources', web_sources: [
      { id: 'W3.1', origin_id: 'W3.1', url: 'https://example.org/files', title: 'File formats', excerpt: 'Sample' },
    ] }, { type: 'tool', tool_id: '4' }, { type: 'text', text: '备份已完成，文件可以下载。' }],
    tools: [{ id: '4', name: 'asset_export_file', arguments: { path: '/tmp/backup-2026-12-28.tar.gz', agent_id: '120' },
      status: 'completed', result: { attachment: { id: '31', name: files[1].name }, bytes: files[1].size_bytes } }],
  }]
  const fixtures = {
    '/api/auth/me': { id: '1', role: 'admin', username: 'tester', enabled: true, locale: 'zh-CN' },
    '/api/settings/watermark': { value: { enabled: false } },
    '/api/account/appearance': { version: '1', media: {} },
    '/api/account/ai-preferences': { running_input_mode: 'steer', version: '1' },
    '/api/ai/models': [{ id: 'm', name: '测试模型', protocol: 'responses', supports_images: false }],
    '/api/ai/conversations': { items: conversations },
    '/api/ai/conversations/1/metadata': conversation,
    '/api/ai/conversations/2/metadata': conversations[1],
    '/api/ai/conversations/1': turns,
    '/api/ai/conversations/2': [{ ...turns[0], segments: [], input: '检查访问日志' }],
    '/api/ai/conversations/1/execution': { mode: 'request', mode_version: '1', operations: [] },
    '/api/ai/conversations/2/execution': { mode: 'request', mode_version: '1', operations: [] },
  }
  const uploads = []
  const sent = []
  const removed = []
  await page.routeWebSocket('**/api/**', () => {})
  await page.route('**/api/**', route => {
    const request = route.request()
    const { pathname, searchParams } = new URL(request.url())
    if (pathname === '/api/ai/conversations/1/execution/events') return route.continue()
    if (pathname === '/api/ai/library/settings') {
      if (request.method() === 'PUT') Object.assign(limits, request.postDataJSON())
      return route.fulfill({ json: limits })
    }
    if (pathname === '/api/ai/library/delete') {
      const { ids } = request.postDataJSON()
      removed.push(ids)
      return route.fulfill({ json: { ok: true } })
    }
    if (pathname === '/api/ai/library/30') return route.fulfill({
      headers: { 'Content-Disposition': 'attachment; filename="inventory.json"' }, body: '{}',
    })
    if (pathname === '/api/ai/library') {
      if (request.method() === 'POST') {
        const name = searchParams.get('name')
        const buffer = request.postDataBuffer()
        uploads.push({ name, buffer, type: request.headers()['content-type'] })
        const item = { id: String(40 + uploads.length), name, source: 'upload', size_bytes: buffer.length, media_type: 'text/plain', created_at: timestamp }
        files.push(item)
        return route.fulfill({ json: item })
      }
      const source = searchParams.get('source')
      const items = files.filter(file => !removed.flat().includes(file.id) && (!source || file.source === source) && file.name.includes(searchParams.get('q') || ''))
      return route.fulfill({ json: { items, total: items.length, used_bytes: 554002001, limits } })
    }
    if (pathname === '/api/ai/conversations/1/messages') {
      const data = request.postDataJSON()
      sent.push(data)
      const turn = {
        ...turns[0], id: '5', input: data.content, tools: [], segments: [], output: '已收到附件。 [[web:W3.1,Wfake.1]]',
        attachments: files.filter(file => data.library_ids.includes(file.id)),
      }
      turns.push(turn)
      const events = [{ type: 'start', turn: { ...turn, status: 'running', output: '' } }, { type: 'done', turn }]
      return route.fulfill({ contentType: 'text/event-stream', body: events.map(e => 'data: ' + JSON.stringify(e) + '\n\n').join('') })
    }
    if (!fixtures[pathname] && !pathname.startsWith('/api/ai/conversations/'))
      return route.fulfill({ status: 404, json: {} })
    return route.fulfill({ json: fixtures[pathname] ?? [] })
  })
  const go = path => page.goto(new URL(path, server.resolvedUrls.local[0]).href)
  await go('/ai/1')
  const library = page.locator('.library')
  const entries = library.locator('.entry')
  const open = () => page.locator('.library-button').click()
  await open()
  await entries.first().waitFor()
  assert.equal(await entries.count(), 6)
  await capture('library')
  const [download] = await Promise.all([page.waitForEvent('download'), entries.first().locator('a').click()])
  assert.equal(download.suggestedFilename(), 'inventory.json')
  assert.equal(await download.failure(), null)
  await page.setViewportSize({ width: 390, height: 844 })
  await capture('mobile')
  assert.ok(await library.evaluate(el => el.scrollWidth <= el.clientWidth + 1))
  await page.setViewportSize({ width: 1440, height: 940 })
  await library.getByText('AI 交付的').click()
  await entries.first().waitFor()
  assert.equal(await entries.count(), 3)
  await library.getByText('全部', { exact: true }).click()
  await library.getByRole('textbox').fill('inventory')
  await entries.first().waitFor()
  assert.equal(await entries.count(), 1)
  await entries.first().locator('input').check()
  await library.getByText('添加到对话').click()
  const composer = page.locator('.composer')
  const draft = composer.locator('textarea')
  // Hold one transfer at a deterministic offset to inspect and cancel it.
  const uploadName = 'archive-2026-12-29-database-backup.bin'
  await composer.locator('input[type=file]').setInputFiles({ name: uploadName, mimeType: 'application/octet-stream', buffer: Buffer.from('first') })
  await draft.fill('请确认附件大小。')
  await page.evaluate(() => {
    const send = XMLHttpRequest.prototype.send
    XMLHttpRequest.prototype.send = function (data) {
      if (!(data instanceof File)) return send.call(this, data)
      XMLHttpRequest.prototype.send = send
      this.upload.dispatchEvent(new ProgressEvent('progress', { loaded: 2, total: 5, lengthComputable: true }))
    }
  })
  const pending = composer.locator('.pending-files')
  const before = await pending.boundingBox()
  await draft.press('Control+Enter')
  const ring = composer.getByRole('progressbar', { name: uploadName })
  await composer.locator('[role=progressbar][aria-valuenow="40"]').waitFor()
  assert.equal(await ring.getAttribute('aria-valuenow'), '40')
  assert.equal((await pending.boundingBox()).height, before.height)
  assert.equal(await composer.locator('progress').count(), 0)
  const paper = await composer.locator('.uploading .draft-paper').boundingBox()
  const circle = await ring.boundingBox()
  const fold = await composer.locator('.uploading .draft-paper path').last().boundingBox()
  assert.ok(circle.width < paper.width && circle.y > fold.y + fold.height)
  assert.ok(circle.y + circle.height < paper.y + paper.height)
  assert.equal(circle.x + circle.width / 2, paper.x + paper.width / 2)
  await capture('ring-desktop')
  await page.setViewportSize({ width: 390, height: 844 })
  await capture('ring-mobile')
  assert.ok(await pending.evaluate(el => el.scrollWidth <= el.clientWidth + 1))
  const cancel = composer.getByRole('button', { name: '取消上传 ' + uploadName })
  await cancel.click()
  await ring.waitFor({ state: 'detached' })
  assert.equal(await draft.inputValue(), '请确认附件大小。')
  assert.equal(await pending.locator('.file-chip').count(), 2)
  assert.equal(sent.length, 0)
  await page.setViewportSize({ width: 1440, height: 940 })
  await draft.evaluate(el => {
    const data = new DataTransfer()
    data.items.add(new File(['two'], 'two.log', { type: 'text/plain' }))
    el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, clipboardData: data }))
    const drop = new DataTransfer()
    drop.items.add(new File(['three'], 'three.bin'))
    el.dispatchEvent(new DragEvent('drop', { bubbles: true, dataTransfer: drop }))
  })
  assert.equal(await composer.locator('.file-chip').count(), 4)
  await draft.fill('请将这些文件放到服务器上。')
  await capture('draft')
  await draft.press('Control+Enter')
  await page.getByText('已收到附件。').first().waitFor()
  assert.deepEqual(uploads.map(item => [item.name, item.buffer.toString()]), [[uploadName, 'first'], ['two.log', 'two'], ['three.bin', 'three']])
  assert.ok(uploads.every(item => item.type === 'application/octet-stream'))
  assert.deepEqual(sent[0].library_ids, ['30', '41', '42', '43'])
  await page.locator('.assistant-message').last().locator('button[data-web-citation="W3.1"]').waitFor()
  await capture('sent')
  await open()
  await entries.nth(0).locator('input').check()
  await entries.nth(1).locator('input').check()
  await library.locator('.buttons').getByText('删除').click()
  await page.locator('.oc-confirm-dialog').getByText('删除', { exact: true }).last().click()
  await entries.filter({ hasText: 'inventory.json' }).waitFor({ state: 'detached' })
  await entries.first().waitFor()
  assert.deepEqual(removed, [['30', '31']])
  assert.equal(await page.getByText('附件已删除').count(), 3)
  await entries.first().locator('.conversation').click()
  await page.getByText('检查访问日志').first().waitFor()
  await go('/settings/ai-library')
  const panel = page.locator('#settings-ai-library')
  await panel.locator('.limits').waitFor()
  await capture('settings')
  await panel.locator('.el-input-number input').fill('30')
  await panel.locator('button[type=submit]').click()
  await panel.getByText('已保存').first().waitFor()
  assert.equal(limits.retention_days, 30)
  assert.equal(limits.max_bytes, 2 ** 30)
  assert.deepEqual(errors, [])
  console.log('AI library browser checks passed.')
} finally {
  await browser?.close()
  await server.close()
}
