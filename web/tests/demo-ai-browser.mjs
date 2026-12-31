// Serve the built demo for this acceptance suite. No mock is installed by the test.
import assert from 'node:assert/strict'
import { mkdir, readFile } from 'node:fs/promises'
import { join } from 'node:path'

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const origin = new URL(process.env.OPSCAIRN_DEMO_URL ?? 'http://127.0.0.1:4176/').origin
const screenshots = process.env.OPSCAIRN_DEMO_TEST_SCREENSHOTS
const browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
const button = (page, name) => page.getByRole('button', { name, exact: true })

async function shot(page, locale, name) {
  if (!screenshots) return
  await mkdir(screenshots, { recursive: true })
  await page.screenshot({ path: join(screenshots, `ai-${locale}-${name}.png`) })
}

async function navigate(page, path) {
  await page.locator('.demo-menu > summary').click()
  await page.locator(`.demo-menu a[href="${path}"]`).click()
  await page.waitForURL(origin + path)
}

// Read the browser's own simulated API to verify the exact same turn that Vue renders.
async function readAPI(page, path) {
  return page.evaluate(async endpoint => {
    const response = await fetch(endpoint)
    if (!response.ok) throw new Error(`Demo API ${response.status}: ${endpoint}`)
    return response.json()
  }, path)
}

async function latestTurn(page) {
  const { items } = await readAPI(page, '/api/ai/conversations')
  const turns = await readAPI(page, '/api/ai/conversations/' + items[0].id)
  return turns[turns.length - 1]
}

async function launch(page, labels, suggestion) {
  await button(page, suggestion).click()
  const start = performance.now()
  await button(page.locator('.composer:visible'), labels.send).click()
  const turn = page.locator('.turn[data-turn-id]').last()
  await turn.locator('.activity-heading').first().waitFor()
  for (const step of [1, 2]) {
    await page.waitForFunction(async length => {
      const { items } = await (await fetch('/api/ai/conversations')).json()
      if (!items[0]) return false
      const turns = await (await fetch('/api/ai/conversations/' + items[0].id)).json()
      const current = turns[turns.length - 1]
      return current?.status === 'running' && current.tools.length === length &&
        current.tools.slice(0, -1).every(tool => tool.status === 'completed' && tool.result) &&
        current.tools[length - 1].status === 'running'
    }, step, { polling: 100, timeout: 6000 })
  }
  return { turn, start }
}

async function completed(page, labels, run, expected, pausedFor = 0) {
  await button(page.locator('.composer:visible'), labels.send).waitFor()
  const turn = await latestTurn(page)
  assert.equal(turn.id, await run.turn.getAttribute('data-turn-id'))
  assert.equal(turn.status, 'completed', turn.error)
  assert.deepEqual(turn.tools.map(tool => tool.name), expected)
  assert.ok(turn.tools.every(tool => tool.status !== 'running' && tool.result !== undefined))
  const elapsed = (performance.now() - run.start - pausedFor) / 1000
  assert.ok(elapsed >= 6.5 && elapsed <= 23, `Unexpected active run time: ${elapsed.toFixed(1)}s`)
  return { ...turn, elapsed, answer: turn.segments[turn.segments.length - 1].text }
}

async function toolDetails(run, index) {
  const process = run.turn.locator('details.turn-process').first()
  if (await process.getAttribute('open') === null) await process.locator('summary.process-heading').click()
  const headings = run.turn.locator('.activity-heading:visible')
  for (const heading of await headings.all()) {
    if (await heading.getAttribute('aria-expanded') === 'false') await heading.click()
  }
  const tool = run.turn.locator('details.tool-detail:visible').nth(index)
  await tool.waitFor()
  if (await tool.getAttribute('open') === null) await tool.locator('summary.tool-heading').click()
  return tool.locator('.tool-payload')
}

const diagnoseTools = [
  'asset_list', 'asset_docker_read', 'asset_read_file', 'asset_get_metrics', 'asset_docker_read', 'asset_read_file',
]
const restartTools = [
  'asset_list', 'asset_docker_read', 'asset_read_file', 'asset_docker_read', 'asset_read_file', 'asset_execute_shell',
]
const reportTools = [
  'database_list', 'database_get_schema', 'database_get_schema', 'database_query_sql',
  'database_query_sql', 'database_query_sql', 'database_query_sql', 'database_query_sql',
]

async function worker(page) {
  const path = '/api/hosts/3/docker/containers'
  const query = '?agent_id=demo-agent-3'
  const { containers } = await readAPI(page, path + query)
  const item = containers.find(row => row.name === 'sales-report-worker')
  const logs = await page.evaluate(async endpoint => {
    const response = await fetch(endpoint)
    return response.text()
  }, path + '/' + item.id + '/logs' + query)
  return { ...item, logs }
}

async function verifyScenarios(locale, labels) {
  const reducedMotion = locale === 'zh-CN' ? 'reduce' : 'no-preference'
  const context = await browser.newContext({ viewport: { width: 1440, height: 930 }, reducedMotion: 'reduce' })
  const unexpected = []
  context.on('request', request => {
    const url = new URL(request.url())
    if (url.origin !== origin || url.pathname.startsWith('/api/')) unexpected.push(request.url())
  })
  const page = await context.newPage()
  page.setDefaultTimeout(24000)
  page.on('pageerror', error => unexpected.push(error.message))
  page.on('websocket', socket => unexpected.push(socket.url()))
  page.on('console', message => {
    if (['warning', 'error'].includes(message.type())) unexpected.push(message.text())
  })
  try {
    await page.addInitScript(() => {
      window.chatReveals = []
      window.chatSnapshots = 0
      new MutationObserver(records => {
        window.chatSnapshots += records.filter(record => record.target.matches('.chat-scroll')).length
      }).observe(document, { subtree: true, attributeFilter: ['data-oc-snapshot'] })
      const animate = Element.prototype.animate
      Element.prototype.animate = function (frames, options) {
        const animation = animate.call(this, frames, options)
        if (/^oc-(reveal|leave)-/.test(animation.id) && location.pathname.startsWith('/ai/')) {
          const target = ['.app-main > .ai-workbench', '.chat-scroll'].find(selector => this.matches(selector))
          window.chatReveals.push([location.pathname, target, animation.id, animation.effect.getTiming().duration])
        }
        return animation
      }
    })
    await page.goto(origin + '/?lang=' + locale)
    await page.waitForURL(origin + '/dashboard')
    await page.emulateMedia({ reducedMotion })
    await page.locator('.sidebar-link[href="/ai/new"]').click()
    await button(page, labels.host).waitFor()
    assert.deepEqual(await page.evaluate(() => window.chatReveals), reducedMotion === 'reduce' ? [] : [
      ['/ai/new', '.app-main > .ai-workbench', 'oc-reveal-page', 200],
    ], 'The welcome page reveals history, chat and composer together')
    await page.emulateMedia({ reducedMotion: 'reduce' })

    // Use a different host from the AI assistant's default report host.
    await page.goto(origin + '/workspace/1?lang=' + locale)
    await page.locator('.copilot-toggle').click()
    const resources = await launch(page, labels, labels.host)
    const host = await completed(page, labels, resources,
      ['asset_list', 'asset_get_metrics', 'asset_get_metric_history', 'asset_read_file'])
    assert.equal(host.tools[1].arguments.host_id, '1', 'uses the terminal context')
    assert.equal(host.tools[2].arguments.host_id, '1', 'compares history for the same host')
    assert.equal(host.tools[0].result.items.find(item => item.name === 'bookshop-staging').agent_online, false)
    const latest = host.tools[1].result.metrics
    const past = host.tools[2].result.values.cpu
    assert.ok(past.samples > 0 && past.maximum >= past.mean)
    for (const value of ['bookshop-web', `${latest.cpu_percent}%`, `${past.maximum}%`]) assert.ok(host.answer.includes(value))
    assert.match(await (await toolDetails(resources, 3)).innerText(), /nginx/)
    await shot(page, locale, 'host')
    console.log(locale, 'host', host.tools.length, host.elapsed.toFixed(1) + 's')

    const openConversation = page.locator('.copilot-header a')
    assert.equal(await openConversation.getAttribute('target'), null)
    const href = await openConversation.getAttribute('href')
    assert.match(href, /^\/ai\/\d+$/)
    await page.emulateMedia({ reducedMotion })
    await openConversation.click()
    await page.waitForURL(origin + href)
    await page.locator(`.turn[data-turn-id="${host.id}"]`).waitFor()
    await page.locator('.new-chat-row').click()
    await page.waitForURL(origin + '/ai/new')
    await page.locator('.history-item').first().click()
    await page.waitForURL(origin + href)
    await page.locator(`.turn[data-turn-id="${host.id}"]`).waitFor()
    await page.locator('.new-chat-row').click()
    await page.waitForURL(origin + '/ai/new')
    const diagnosis = await launch(page, labels, labels.diagnose)
    const docker = await completed(page, labels, diagnosis, diagnoseTools)
    assert.deepEqual(await page.evaluate(() => window.chatReveals), reducedMotion === 'reduce' ? [] : [
      [href, '.app-main > .ai-workbench', 'oc-reveal-page', 200],
      [href, '.chat-scroll', 'oc-leave-content', 150],
      ['/ai/new', '.chat-scroll', 'oc-reveal-content', 200],
      ['/ai/new', '.chat-scroll', 'oc-leave-content', 150],
      [href, '.chat-scroll', 'oc-reveal-content', 200],
      [href, '.chat-scroll', 'oc-leave-content', 150],
      ['/ai/new', '.chat-scroll', 'oc-reveal-content', 200],
    ], 'First message, URL replacement and streamed updates must not replay the chat entrance')
    assert.equal(await page.evaluate(() => window.chatSnapshots), 0, 'Chat switches must fade a single live transcript')
    await page.emulateMedia({ reducedMotion: 'reduce' })
    assert.match(docker.tools[2].result.content, /CACHE_UPSTREAM_TIMEOUT.*report-cache-old:6379/)
    assert.equal(docker.tools[4].result.containers[0].health, 'healthy')
    assert.match(docker.tools[5].result.content, /Listening at report-cache:6379/)
    assert.match(docker.answer, /report-cache-old:6379/)
    assert.match(await (await toolDetails(diagnosis, 2)).innerText(), /CACHE_UPSTREAM_TIMEOUT/)
    await shot(page, locale, 'diagnosis')
    console.log(locale, 'diagnosis', docker.tools.length, docker.elapsed.toFixed(1) + 's')

    await navigate(page, '/workspace/database/21')
    await page.locator('.workspace-empty .choose-resource').click()
    await page.locator('.copilot-toggle').click()
    const sales = await launch(page, labels, labels.sales)
    const report = await completed(page, labels, sales, reportTools)
    assert.ok(report.references.some(reference => (reference.target ?? reference.source)?.id === '21'))
    const [snapshot, actual, cutoff, late, matched] = report.tools.slice(3).map(tool => tool.result.result.rows)
    assert.deepEqual(snapshot, [['43']])
    assert.deepEqual(actual, [['56']])
    assert.deepEqual(cutoff, [['2026-11-29']])
    assert.deepEqual(late, [['1007', '2026-11-30', '8'], ['1008', '2026-12-01', '5']])
    assert.deepEqual(matched, [['43']])
    for (const value of ['56', '43', '13', '2026-11-29', '1007', '1008']) assert.ok(report.answer.includes(value))
    const table = (await toolDetails(sales, 6)).locator('.tool-table')
    assert.match(await table.innerText(), /1007\s+2026-11-30\s+8/)
    assert.match(await table.innerText(), /1008\s+2026-12-01\s+5/)
    await table.scrollIntoViewIfNeeded()
    await shot(page, locale, 'sales')
    for (const index of [4, 6, 7]) {
      const query = (await toolDetails(sales, index)).locator('pre')
      assert.ok(await query.evaluate(el => el.clientWidth > 0 && el.scrollWidth <= el.clientWidth),
        'The example SQL should fit the workspace Copilot panel')
    }
    console.log(locale, 'sales', report.tools.length, report.elapsed.toFixed(1) + 's')

    await navigate(page, '/ai/new')
    const workspace = await launch(page, labels, labels.workspace)
    const approvals = page.locator('.pending-decisions')
    await approvals.getByText(/wc -l book-sales.csv/).waitFor()
    await button(approvals, labels.allow).click()
    await approvals.getByText(labels.attachment, { exact: true }).waitFor()
    assert.equal(await page.locator('a[download="book-sales.csv"]').count(), 0)
    await button(approvals, labels.allow).click()
    const summary = await completed(page, labels, workspace, [
      'workspace_list', 'workspace_execute_shell', 'workspace_read_file', 'workspace_search', 'workspace_export',
    ])
    assert.equal(summary.tools[1].result.result.exit_code, 0)
    assert.equal(summary.tools[3].result.matches[0].line, 2)
    const link = workspace.turn.locator('a[download="book-sales.csv"]')
    const [file] = await Promise.all([page.waitForEvent('download'), link.click()])
    assert.equal(file.suggestedFilename(), 'book-sales.csv')
    assert.equal(await readFile(await file.path(), 'utf8'), summary.tools[2].result.content)
    assert.match(await (await toolDetails(workspace, 3)).innerText(), /fiction,32/)
    await link.scrollIntoViewIfNeeded()
    await shot(page, locale, 'workspace')
    console.log(locale, 'workspace', summary.tools.length, summary.elapsed.toFixed(1) + 's')

    const initialWorker = await worker(page)
    await navigate(page, '/ai/new')
    await page.locator('.composer textarea').fill(labels.otherRequest)
    await button(page, labels.send).click()
    await page.getByText(labels.otherReply, { exact: true }).waitFor()
    assert.equal((await latestTurn(page)).tools.length, 0)
    assert.deepEqual(await worker(page), initialWorker)

    for (const approve of [false, true]) {
      await navigate(page, '/ai/new')
      const restart = await launch(page, labels, labels.restart)
      const approval = page.locator('.pending-decisions')
      await button(approval, labels.allow).waitFor()
      const approvalStart = performance.now()
      const prepared = await latestTurn(page)
      assert.equal(prepared.status, 'running')
      assert.deepEqual(prepared.tools.map(tool => tool.name), restartTools)
      assert.equal(prepared.tools[5].status, 'running')
      assert.match(await approval.innerText(), /docker restart sales-report-worker/)
      await page.waitForTimeout(1450)
      assert.equal((await latestTurn(page)).status, 'running', 'approval remains pending')
      assert.deepEqual(await worker(page), initialWorker, 'no change before approval')
      await shot(page, locale, approve ? 'approval' : 'waiting')
      await button(approval, approve ? labels.allow : labels.deny).click()
      const pausedFor = performance.now() - approvalStart
      const expected = approve ? [...restartTools, 'asset_docker_read', 'asset_read_file'] : restartTools
      const outcome = await completed(page, labels, restart, expected, pausedFor)
      const action = outcome.tools[5]
      if (approve) {
        assert.equal(action.result.result.exit_code, 0)
        assert.equal(outcome.tools[6].result.containers[0].health, 'healthy')
        assert.match(outcome.tools[7].result.content, /CACHE_CONNECTED.*health check passed/)
        assert.equal((await worker(page)).health, 'healthy')
        assert.match(await (await toolDetails(restart, 7)).innerText(), /CACHE_CONNECTED/)
      } else {
        assert.equal(action.result.denied, true)
        assert.equal(action.result.result, undefined)
        assert.deepEqual(await worker(page), initialWorker)
        assert.match(outcome.answer, labels.declined)
      }
      await shot(page, locale, approve ? 'approved' : 'denied')
      console.log(locale, approve ? 'approved' : 'denied', outcome.tools.length, outcome.elapsed.toFixed(1) + 's active')
    }

    await navigate(page, '/ai/new')
    await page.locator('.composer textarea').fill('Check CPU on bookshop-storage')
    await button(page, labels.send).click()
    await page.getByText(labels.monitoringOnly, { exact: false }).waitFor()
    await button(page, labels.send).waitFor()
    assert.deepEqual((await latestTurn(page)).tools.map(tool => tool.name),
      ['asset_list', 'asset_get_metrics', 'asset_get_metric_history'])

    await navigate(page, '/docker')
    const row = page.getByRole('row').filter({ hasText: 'sales-report-worker' })
    await row.getByText(labels.healthy, { exact: true }).waitFor()
    await button(page, labels.reset).click()
    await page.waitForURL(origin + '/dashboard')
    assert.deepEqual(await worker(page), initialWorker, 'reset restores initial status and log history')
    assert.deepEqual((await readAPI(page, '/api/ai/conversations')).items, [])
    assert.deepEqual(unexpected, [], 'no unexpected console or network activity')
  } finally {
    await context.close()
  }
}

try {
  const outcomes = await Promise.allSettled([
    verifyScenarios('en-US', {
      send: 'Send message', host: 'Check host resources', diagnose: 'Diagnose the report worker',
      workspace: 'Create a workspace report', attachment: 'Chat attachment',
      sales: 'Compare report and orders', restart: 'Request a container restart', allow: 'Allow once',
      deny: 'Deny', declined: /You declined/, healthy: 'Healthy', reset: 'Reset demo data',
      otherRequest: 'Restart the report-cache container.',
      otherReply: 'The restart scenario is available for sales-report-worker on bookshop-reports.',
      monitoringOnly: 'Reading the process snapshot requires Agent terminal access.',
    }),
    verifyScenarios('zh-CN', {
      send: '发送消息', host: '查看主机资源', diagnose: '排查报表容器',
      workspace: '生成 Workspace 报表', attachment: '会话附件',
      sales: '核对报表与订单', restart: '申请重启容器', allow: '允许一次',
      deny: '拒绝', declined: /你拒绝了/, healthy: '健康', reset: '重置演示数据',
      otherRequest: '请重启 report-cache 容器。',
      otherReply: '演示中的重启流程适用于 bookshop-reports 上的 sales-report-worker。',
      monitoringOnly: '读取主机进程采样需要 Agent 终端权限。',
    }),
  ])
  const failures = outcomes.filter(result => result.status === 'rejected').map(result => result.reason)
  if (failures.length) throw new AggregateError(failures, 'AI demo browser acceptance failed')
  console.log('PASS AI scenarios, tool details, approval, shared state and reset in both languages')
} finally {
  await browser.close()
}
