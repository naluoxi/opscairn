import assert from 'node:assert/strict'
import { join } from 'node:path'
import { createServer } from 'vite'

const fixturePath = '/citation-fixture.js'
const longHostname = ['documentation'.repeat(4), 'service'.repeat(8), 'international'.repeat(4), 'example.org'].join('.')
const reutersURL = 'https://www.reuters.com:443/world/?ref=public#top'
const zhihuURL = 'https://zhuanlan.zhihu.com/p/178'
const fixture = {
  name: 'citation-fixture',
  enforce: 'pre',
  resolveId(id) {
    if (id === fixturePath) return id
  },
  load(id) {
    if (id !== fixturePath) return
    return `
      import { createApp, h, nextTick, reactive } from 'vue'
      import AIMessage from '/src/components/AIMessage.vue'
      import AIActivity from '/src/components/AIActivity.vue'
      import AIWebSources from '/src/components/AIWebSources.vue'
      import { conversationWebSources, renderAnswer, webSiteIconURL } from '/src/ai/webSources.ts'
      import '/src/styles/theme.css'

      const sources = [
        {
          id: 'Wfixture.1',
          title: 'PostgreSQL EXPLAIN',
          url: 'https://www.postgresql.org/docs/current/sql-explain.html',
          excerpt: 'EXPLAIN shows the execution plan.',
        },
        {
          id: 'Wfixture.2',
          title: 'The Go Gopher',
          url: 'https://go.dev/blog/gopher',
          excerpt: 'The Go gopher was designed by Renée French.',
          thumbnail: 'go-gopher-article',
        },
        { id: 'Wfixture.3', title: 'Python Documentation', url: 'https://docs.python.org/3/' },
        { id: 'Wfixture.4', title: 'Go Packages', url: 'https://pkg.go.dev/' },
        { id: 'Wfixture.5', title: 'Go Documentation', url: 'https://go.dev/doc/' },
        { id: 'Wfixture.6', title: '长域名示例', url: 'https://' + ${JSON.stringify(longHostname)} + '/docs' },
        { id: 'Wfixture.7', title: 'Reuters example', url: ${JSON.stringify(reutersURL)} },
        { id: 'Wfixture.8', title: '知乎专栏示例', url: ${JSON.stringify(zhihuURL)} },
        { id: 'Wfixture.9', title: 'PostgreSQL 查询计划', url: 'https://www.postgresql.org/docs/current/using-explain.html' },
        { id: 'Wfixture.10', title: 'SQLite 查询计划', url: 'https://sqlite.org/eqp.html' },
      ]
      window.testSourceScope = () => {
        const prior = { id: '1', segments: [{ type: 'web_sources', web_sources: sources.slice(0, 1) }] }
        const alias = { ...sources[0], id: 'Walias.1', origin_id: sources[0].id }
        const live = { id: '2', segments: [{ type: 'web_sources', web_sources: [alias] }] }
        const future = { id: '3', segments: [{ type: 'web_sources', web_sources: sources.slice(1) }] }
        const index = conversationWebSources([prior, live, future])
        const text = '[[web:Wfixture.1,Wfixture.2,Wunknown.1]]'
        return [
          renderAnswer(text, index.get('2'), true).cited.map(s => s.id),
          renderAnswer(text, index.get('2')).cited.map(s => s.url),
          renderAnswer(text, conversationWebSources([future]).get('3')).cited.map(s => s.id),
          renderAnswer('[[web:Walias.1]]', index.get('1')).cited.length,
          renderAnswer('[[web:Walias.1,Wfixture.1]]', index.get('2')).cited.map(webSiteIconURL),
        ]
      }
      const state = reactive({ content: '', streaming: false })
      const history = reactive({ tools: JSON.parse(sessionStorage.getItem('web-tool-history') || '[]') })
      const toolResults = Array.from({ length: 20 }, (_, index) => ({
        id: 'Wlayout.' + (index + 1), title: '页面 ' + (index + 1),
        url: 'https://' + (index === 0 ? ${JSON.stringify(longHostname)} : 'docs.example.org') + '/page-' + (index + 1),
        excerpt: '已验证网页片段',
      }))
      window.saveToolHistory = () => {
        history.tools = [
          { id: 'search', name: 'web_search', status: 'completed', arguments: {}, result: { results: toolResults, credits: 1 } },
          { id: 'extract', name: 'web_fetch', status: 'completed', arguments: {}, result: { source: toolResults[1], credits: 0 } },
          { id: 'empty', name: 'web_search', status: 'completed', arguments: {}, result: { results: [], credits: 1 } },
        ]
        sessionStorage.setItem('web-tool-history', JSON.stringify(history.tools))
        return toolResults.map(({ id, url }) => ({ id, url }))
      }
      createApp({ render: () => [
        h(AIMessage, { ...state, sources }),
        h(AIWebSources, { turn: { status: 'completed', segments: [
          { type: 'web_sources', web_sources: sources },
          { type: 'text', text: state.content },
        ] } }),
        history.tools.length ? h(AIActivity, { segment: { type: 'tool', tools: history.tools }, active: false, resourceNames: {}, executionProgress: {} }) : null,
      ] }).mount('#fixture')
      window.setAnswer = async (content, streaming) => {
        Object.assign(state, { content, streaming })
        await nextTick()
        return renderAnswer(content, sources, streaming).cited.map(source => source.id)
      }
    `
  },
}

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({ plugins: [fixture], server: { host: '127.0.0.1', port: 0, ws: false } })
let browser
try {
  await server.listen()
  const url = `http://127.0.0.1:${server.httpServer.address().port}/`
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  const evidenceDir = process.env.OPSCAIRN_CITATION_LOGO_EVIDENCE_DIR
  const page = await browser.newPage({ locale: 'zh-CN', viewport: { width: 900, height: 720 }, deviceScaleFactor: evidenceDir ? 4 : 1 })
  await page.route(url, route => route.fulfill({
    contentType: 'text/html',
    body: `<!DOCTYPE html><meta charset="utf-8">
      <main id="fixture" style="max-width: 760px; margin: 24px auto; padding: 16px;"></main>
      <script type="module" src="${fixturePath}"></script>`,
  }))
  const externalRequests = []
  page.on('request', request => {
    if (new URL(request.url()).origin !== new URL(url).origin) externalRequests.push(request.url())
  })
  const requestedIcons = new Set()
  const attempts = new Map()
  const abortedIcons = new Set()
  page.on('requestfailed', request => {
    if (request.failure()?.errorText === 'net::ERR_ABORTED') abortedIcons.add(new URL(request.url()).pathname.split('/').at(-1))
  })
  const fixturePNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAYAAAAf8/9hAAAAHUlEQVR4nGN0yr/8n4ECwESJ5lEDRg0YNWAwGQAAckECo6OPXY0AAAAASUVORK5CYII=', 'base64')
  await page.route('**/api/ai/web-source-icons/*', async route => {
    const id = new URL(route.request().url()).pathname.split('/').at(-1)
    requestedIcons.add(id)
    const times = attempts.get(id) ?? []
    times.push(performance.now())
    attempts.set(id, times)
    const headers = { 'Cache-Control': 'private, no-store' }
    if (id === 'Wfixture.10' || id === 'Wfixture.9' && times.at(-1) - times[0] < 3800) {
      await new Promise(resolve => setTimeout(resolve, id === 'Wfixture.10' && times.length === 4 ? 1450 : 900))
      return route.fulfill({ status: 204, headers })
    }
    return id === 'Wfixture.1'
      ? route.fulfill({ status: 204, headers })
      : route.fulfill({ contentType: 'image/png', headers, body: fixturePNG })
  })
  await page.goto(url)
  await page.waitForFunction(() => typeof window.setAnswer === 'function')

  assert.deepEqual(await page.evaluate(() => window.testSourceScope()), [
    ['Wfixture.1'], ['https://www.postgresql.org/docs/current/sql-explain.html'], ['Wfixture.2'], 0,
    ['/api/ai/web-source-icons/Wfixture.1'],
  ])
  const render = (content, streaming = false) => page.evaluate(
    ({ content, streaming }) => window.setAnswer(content, streaming), { content, streaming },
  )
  const citation = 'button[data-web-citation]'
  const prose = page.locator('.ai-prose')
  const links = [
    '[Internal](/linked-page)',
    'https://example.org/auto',
    '<a href="https://example.org/html" target="_self" rel="opener">HTML</a>',
    '| Link |\n| --- |\n| [Table](https://example.org/table) |',
    '[Unsafe](javascript:alert%281%29)',
    '`https://example.org/inline`',
  ].join('\n\n')
  for (const streaming of [true, false]) {
    await render(links + (streaming ? '' : '\n\nDone'), streaming)
    assert.equal(await prose.locator('a[href]').count(), 4)
    assert.equal(await prose.locator('a[href][target="_blank"][rel="noopener noreferrer"]').count(), 4)
    assert.equal(await prose.locator('a[href^="javascript:"]').count(), 0)
  }
  await page.context().route(url + 'linked-page', route => route.fulfill({ contentType: 'text/html', body: 'Linked page' }))
  const [linked] = await Promise.all([
    page.waitForEvent('popup'),
    prose.getByRole('link', { name: 'Internal' }).click(),
  ])
  await linked.waitForURL(url + 'linked-page')
  assert.equal(await linked.evaluate(() => window.opener === null && !document.referrer), true)
  assert.equal(page.url(), url)
  await linked.close()
  const ids = container => container.locator(citation).evaluateAll(buttons => buttons.map(button => button.dataset.webCitation))
  const body = container => container.evaluate(element => {
    const copy = element.cloneNode(true)
    copy.querySelectorAll('button[data-web-citation]').forEach(button => button.remove())
    return copy.textContent.trim().replace(/\s+/g, ' ')
  })
  async function assertTrailing(container, expectedBody, expectedIds) {
    assert.equal(await body(container), expectedBody)
    assert.deepEqual(await ids(container), expectedIds)
    if (expectedIds.length) {
      const trailing = container.locator(`:scope > ${citation}:last-child`)
      assert.equal(await trailing.getAttribute('data-web-citation'), expectedIds.at(-1))
      assert.equal(await trailing.evaluate(button => button.nextSibling?.textContent.trim() ?? ''), '')
    }
  }

  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'])
  const blocks = prose.locator('.ai-code-block')
  const snippet = 'data, err := os.ReadFile(filepath.Join(dir, "calls"))\n\nif err != nil || string(data) != "x" {\n    t.Fatalf("command was replayed: %q %v", data, err)\n}'
  const fence = (tag, text) => '```' + tag + '\n' + text + '\n```'
  const go = fence('go title=example', snippet)
  await render(go.slice(0, -4), true)
  assert.equal(await blocks.locator('bdi').innerText(), 'Go')
  assert.equal(await blocks.locator('code span').count(), 0)
  await render(go)
  await blocks.locator('.hljs-keyword').first().waitFor()
  if (process.env.OPSCAIRN_CODE_SCREENSHOT) await blocks.screenshot({ path: process.env.OPSCAIRN_CODE_SCREENSHOT })
  const literal = '  <img src=x onerror=alert(1)> &amp; \n    [[web:Wfixture.1]]'
  await render([go, fence('', literal), fence('js', 'const x = 1'), 'Inline `foo`'].join('\n\n'))
  assert.deepEqual(await blocks.locator('bdi').allTextContents(), ['Go', '纯文本', 'JavaScript'])
  assert.equal(await blocks.locator('img, button[data-web-citation]').count(), 0)
  const copyCode = async (index, text) => {
    await blocks.nth(index).getByRole('button', { name: '复制代码' }).click()
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), text)
  }
  await copyCode(1, literal)
  await copyCode(0, snippet)
  await render(fence('other', 'first'), true)
  await render(fence('other', 'second'), true)
  await copyCode(0, 'second')
  await page.setViewportSize({ width: 390, height: 720 })
  await render(fence('html', '<div>' + 'A'.repeat(150) + '</div>'))
  await blocks.locator('.hljs-tag').first().waitFor()
  assert.equal(await blocks.locator('bdi').innerText(), 'HTML')
  assert.equal(await blocks.locator('code div').count(), 0)
  assert.ok(await blocks.locator('pre').evaluate(el => el.scrollWidth > el.clientWidth))
  assert.ok(await blocks.locator('button').evaluate(el => el.getBoundingClientRect().right <= innerWidth))
  await page.setViewportSize({ width: 900, height: 720 })
  await render('Only `inline`')
  assert.equal(await blocks.count(), 0)

  const label = '**少算原因：**'
  await render('**少算原因：*', true)
  assert.equal(await prose.locator('strong').count(), 0)
  for (const [text, streaming] of [[label, true], [label + '原', true], [label + '原简报', false]]) {
    await render(text, streaming)
    assert.deepEqual(await prose.locator('strong').allTextContents(), ['少算原因：'], text)
    assert.equal(await body(prose), text.replaceAll('**', ''))
  }
  assert.deepEqual(await render('| 栏目 |\n| --- |\n| **少算原因：**原简报 [[web:Wfixture.1]] |'), ['Wfixture.1'])
  const cell = prose.locator('.ai-markdown-table td')
  assert.equal(await cell.locator('strong').innerText(), '少算原因：')
  assert.deepEqual(await ids(cell), ['Wfixture.1'])

  const cited = await render([
    '实际执行语句，并报告行数 [[web:Wfixture.1]]。',
    '前半段 [[web:Wfixture.2,Wfixture.1,Wfixture.2]] 后面仍有 **强调**、[链接](https://go.dev/) 和 `[[web:Wfixture.2]]`。[[web:Wfixture.1]]',
    '独立的下一段。',
    [
      '1. 列表开头 [[web:Wfixture.2]] 后续内容。',
      '   - 子项结尾 [[web:Wfixture.1]]。',
      '2. 第二项。',
    ].join('\n'),
    '```text\n[[web:Wfixture.2]]\n```',
  ].join('\n\n'))
  const paragraphs = prose.locator(':scope > p')
  await assertTrailing(paragraphs.nth(0), '实际执行语句，并报告行数。', ['Wfixture.1'])
  await assertTrailing(paragraphs.nth(1), '前半段 后面仍有 强调、链接 和 [[web:Wfixture.2]]。', ['Wfixture.2,Wfixture.1', 'Wfixture.1'])
  await assertTrailing(paragraphs.nth(2), '独立的下一段。', [])
  assert.equal(await paragraphs.nth(1).locator('strong').innerText(), '强调')
  assert.equal(await paragraphs.nth(1).locator('a').getAttribute('href'), 'https://go.dev/')
  assert.equal(await paragraphs.nth(1).locator('code').innerText(), '[[web:Wfixture.2]]')
  assert.equal(await prose.locator('pre code').innerText(), '[[web:Wfixture.2]]\n')
  const firstItem = prose.locator('ol > li').first()
  assert.equal(await firstItem.locator(`:scope > ${citation}`).getAttribute('data-web-citation'), 'Wfixture.2')
  assert.equal(await firstItem.locator(`:scope > ${citation}`).evaluate(button => button.nextElementSibling.tagName), 'UL')
  await assertTrailing(firstItem.locator('ul > li'), '子项结尾。', ['Wfixture.1'])
  assert.deepEqual(cited, ['Wfixture.1', 'Wfixture.2'])

  if (process.env.OPSCAIRN_CITATION_EVIDENCE) {
    await page.locator('#fixture').screenshot({ path: process.env.OPSCAIRN_CITATION_EVIDENCE })
  }

  await render('- 第一段 [[web:Wfixture.1]]。\n\n  第二段 [[web:Wfixture.2]] 后接正文。\n\n- 别的列表项。')
  const loose = prose.locator('li').first().locator('p')
  await assertTrailing(loose.nth(0), '第一段。', ['Wfixture.1'])
  await assertTrailing(loose.nth(1), '第二段 后接正文。', ['Wfixture.2'])

  await render('逐字输出 [[web:Wfi', true)
  await assertTrailing(prose.locator('p'), '逐字输出', [])
  await render('逐字输出 [[web:Wfixture.1]]', true)
  await assertTrailing(prose.locator('p'), '逐字输出', ['Wfixture.1'])
  await render('逐字输出 [[web:Wfixture.1]] 后文接着到达。\n\n下一段也到达。', true)
  await assertTrailing(prose.locator('p').first(), '逐字输出 后文接着到达。', ['Wfixture.1'])
  await assertTrailing(prose.locator('p').last(), '下一段也到达。', [])

  await render('**强调 [[web:Wfixture.1]]**。')
  await assertTrailing(prose.locator('p'), '强调。', ['Wfixture.1'])
  assert.equal(await prose.locator('p > strong').innerText(), '强调')
  console.log('Citation placement passed in Chromium')

  await render('查看 Go 和 PostgreSQL 的网页来源。 [[web:Wfixture.2,Wfixture.1]]')
  const pill = prose.locator(citation)
  const footer = page.getByRole('button', { name: '2 个来源' })
  const preview = page.getByRole('dialog', { name: '引用详情' })
  const bottom = page.getByRole('dialog', { name: '网页来源' })
  const logoStyles = icons => icons.evaluateAll(elements => elements.map(icon => {
    const css = getComputedStyle(icon)
    return [css.borderTopWidth, css.backgroundColor, css.borderTopLeftRadius, css.width]
  }))
  const bareLogo = ['0px', 'rgba(0, 0, 0, 0)', '0px', '19px']
  const bareFooterLogo = ['0px', 'rgba(0, 0, 0, 0)', '0px', '16px']
  for (const theme of ['浅色', '深色']) {
    await page.evaluate(dark => {
      document.documentElement.classList.toggle('dark', dark)
      document.documentElement.classList.toggle('workspace-theme', dark)
    }, theme === '深色')
    const groupedLogos = await logoStyles(footer.locator('.sites .ai-site-icon'))
    assert.deepEqual(groupedLogos, [bareFooterLogo, bareFooterLogo])
    await pill.hover()
    await preview.waitFor()
    assert.deepEqual(await logoStyles(preview.locator('.publisher .ai-site-icon')), [bareLogo, bareLogo])
    await preview.locator('.publisher .ai-site-icon > img.site-icon-loaded').waitFor()
    assert.equal(await preview.locator('.publisher .ai-site-icon > img').count(), 1)
    assert.equal(await preview.locator('.publisher .ai-site-icon').last().innerText(), 'P')
    await page.waitForFunction(() => {
      const panel = document.querySelector('.ai-source-card')
      return [...panel.querySelectorAll('img')].every(image => image.complete && image.naturalWidth > 0)
    })
    assert.equal(await preview.locator('.source-thumbnail').count(), 0)
    const leftEdges = await preview.locator('li').evaluateAll(rows => rows.map(row => {
      const logo = row.querySelector('.publisher .ai-site-icon')
      const title = row.querySelector('.source-text a').getBoundingClientRect().left
      return {
        logo: (logo.querySelector('img') ?? logo.querySelector('span')).getBoundingClientRect().left,
        title,
        excerpt: row.querySelector('.source-text p').getBoundingClientRect().left,
      }
    }))
    assert.equal(leftEdges.length, 2)
    for (const { logo, title, excerpt } of leftEdges) {
      assert.equal(logo, title, 'visible logo and title must start on the same content edge')
      assert.equal(excerpt, title, 'excerpt must share the title content edge')
    }
    if (evidenceDir) {
      await preview.screenshot({ path: join(evidenceDir, `OpsCairn-来源Logo-悬浮-${theme}.png`) })
      const { x, y, height } = await preview.boundingBox()
      // Draw a one-device-pixel guide just outside the measured content edge.
      await page.evaluate(({ left, top, height }) => {
        const guide = document.createElement('div')
        guide.id = 'citation-alignment-guide'
        Object.assign(guide.style, {
          position: 'fixed', left: `${left}px`, top: `${top}px`, height: `${height}px`,
          width: '0.25px', background: '#e84463', pointerEvents: 'none', zIndex: 2200,
        })
        document.body.append(guide)
      }, { left: leftEdges[0].title - 0.25, top: y + 1, height: height - 2 })
      await page.screenshot({
        path: join(evidenceDir, `OpsCairn-来源Logo-左缘-4倍-${theme}.png`),
        clip: { x, y, width: 132, height },
      })
      await page.locator('#citation-alignment-guide').evaluate(guide => guide.remove())
    }
    await page.keyboard.press('Escape')
    await preview.waitFor({ state: 'hidden' })
    await footer.click()
    await bottom.waitFor()
    assert.deepEqual(await logoStyles(bottom.locator('li .ai-site-icon')), [bareLogo, bareLogo])
    assert.deepEqual(await logoStyles(footer.locator('.sites .ai-site-icon')), groupedLogos)
    await bottom.locator('li .ai-site-icon > img.site-icon-loaded').waitFor()
    assert.equal(await bottom.locator('li .ai-site-icon > img').count(), 1)
    if (evidenceDir && theme === '浅色') {
      await bottom.screenshot({ path: join(evidenceDir, 'OpsCairn-来源Logo-展开列表.png') })
    }
    await page.keyboard.press('Escape')
    await bottom.waitFor({ state: 'hidden' })
  }
  await pill.focus()
  await page.keyboard.press('Enter')
  await preview.waitFor()
  await page.waitForFunction(() => document.activeElement?.getAttribute('href') === 'https://go.dev/blog/gopher')
  await page.keyboard.press('Escape')
  assert.ok(await pill.evaluate(button => button === document.activeElement))
  console.log('Citation previews and expanded source lists passed in both themes')

  const stacks = [
    { ids: [2], letters: ['G'], loaded: 1 },
    { ids: [2, 4], letters: ['G', 'P'], loaded: 2 },
    { ids: [2, 3, 4], letters: ['G', 'D', 'P'], loaded: 3 },
    { ids: [2, 5, 1, 3], letters: ['G', 'D', 'P'], loaded: 2, capture: true },
    { ids: [2, 5, 1, 3, 4], letters: ['G', 'D', 'P'], loaded: 3 },
  ]
  for (const theme of ['浅色', '深色']) {
    await page.evaluate(dark => {
      document.documentElement.classList.toggle('dark', dark)
      document.documentElement.classList.toggle('workspace-theme', dark)
    }, theme === '深色')
    for (const { ids: citedIds, letters, loaded, capture } of stacks) {
      await render('查看网页来源。 [[web:' + citedIds.map(id => 'Wfixture.' + id).join(',') + ']]')
      const button = page.getByRole('button', { name: citedIds.length + ' 个来源' })
      const icons = button.locator('.sites .ai-site-icon')
      await icons.locator('img.site-icon-loaded').nth(loaded - 1).waitFor()
      assert.deepEqual(await logoStyles(icons), letters.map(() => bareFooterLogo))
      assert.deepEqual(await icons.evaluateAll(elements => elements.map(icon => icon.firstElementChild.textContent)), letters)
      const bounds = await icons.evaluateAll(elements => elements.map(icon => {
        const style = getComputedStyle(icon)
        const { left, right } = icon.getBoundingClientRect()
        return { left, right, shadow: style.boxShadow, outline: style.outlineStyle }
      }))
      for (const [i, { left, right, shadow, outline }] of bounds.entries()) {
        assert.equal(shadow, 'none')
        assert.equal(outline, 'none')
        if (i) {
          assert.ok(left > bounds[i - 1].left && left < bounds[i - 1].right, 'adjacent logos must overlap horizontally')
          assert.ok(right > bounds[i - 1].right, 'each overlapping logo must stay partially visible')
        }
      }
      if (capture) {
        assert.equal(await icons.locator('img').count(), 2)
        assert.equal(await icons.nth(2).innerText(), 'P')
      }
      if (evidenceDir && (capture || citedIds.length === 3)) {
        await page.mouse.move(0, 0)
        await button.evaluate(element => element.blur())
        await button.screenshot({ path: join(evidenceDir, `OpsCairn-来源按钮-4倍-${theme}-${citedIds.length}条.png`) })
      }
      await button.click()
      await bottom.waitFor()
      assert.equal(await bottom.getByRole('link').count(), citedIds.length)
      await page.keyboard.press('Escape')
      await bottom.waitFor({ state: 'hidden' })
    }
  }
  const lastFooter = page.getByRole('button', { name: '5 个来源' })
  await lastFooter.focus()
  await page.keyboard.press('Enter')
  await bottom.waitFor()
  await page.waitForFunction(() => document.activeElement?.getAttribute('href') === 'https://go.dev/blog/gopher')
  await page.keyboard.press('Escape')
  assert.ok(await lastFooter.evaluate(button => button === document.activeElement))
  assert.ok(requestedIcons.has('Wfixture.1') && requestedIcons.has('Wfixture.2'))
  assert.deepEqual(externalRequests, [], 'the browser must request icons on the Panel origin only')
  await render('两个公开来源。 [[web:Wfixture.7,Wfixture.8]]')
  const hostPill = prose.locator(citation)
  assert.equal(await hostPill.locator('.ai-web-citation-host').textContent(), 'reuters.com')
  await hostPill.hover()
  await preview.waitFor()
  assert.deepEqual(await preview.locator('.publisher-site').allTextContents(), ['reuters.com', 'zhuanlan.zhihu.com'])
  assert.deepEqual(await preview.getByRole('link').evaluateAll(links => links.map(link => link.getAttribute('href'))),
    [reutersURL, zhihuURL])
  await page.keyboard.press('Escape')
  await preview.waitFor({ state: 'hidden' })

  const retryEvidenceDir = process.env.OPSCAIRN_CITATION_RETRY_EVIDENCE_DIR
  const firstEmpty = page.waitForResponse(response => response.url().endsWith('/Wfixture.9') && response.status() === 204)
  const delayedText = '公开文档比较了查询计划。 [[web:Wfixture.9,Wfixture.10]]'
  await render(delayedText)
  await hostPill.hover()
  await preview.waitFor()
  await firstEmpty
  const delayedPill = hostPill.locator('.ai-site-icon')
  const delayedFooter = page.getByRole('button', { name: '2 个来源' })
  const delayedHover = preview.locator('.publisher .ai-site-icon')
  assert.equal(await delayedPill.innerText(), 'P')
  assert.deepEqual(await delayedHover.allInnerTexts(), ['P', 'S'])
  if (retryEvidenceDir) await page.screenshot({ path: join(retryEvidenceDir, 'OpsCairn-引用图标-首次返回204.png') })
  await render(delayedText + '\n\n后续正文更新。', true)
  await hostPill.hover()
  await preview.waitFor()
  await delayedPill.locator('img.site-icon-loaded').waitFor({ timeout: 5000 })
  await delayedHover.first().locator('img.site-icon-loaded').waitFor()
  await delayedFooter.locator('.sites .ai-site-icon').first().locator('img.site-icon-loaded').waitFor()
  assert.equal(await delayedHover.last().innerText(), 'S')
  const recovered = attempts.get('Wfixture.9')
  assert.equal(recovered.length, 4, 'inline, hover and footer must share the same retry sequence')
  assert.ok(recovered.at(-1) - recovered[0] < 5000)
  if (retryEvidenceDir) await page.screenshot({ path: join(retryEvidenceDir, 'OpsCairn-引用图标-同源重试成功.png') })
  await page.keyboard.press('Escape')
  await delayedFooter.click()
  await bottom.waitFor()
  await bottom.locator('li .ai-site-icon').first().locator('img.site-icon-loaded').waitFor()
  assert.equal(await bottom.locator('li .ai-site-icon').last().innerText(), 'S')
  const remaining = Math.max(0, 5400 - (performance.now() - attempts.get('Wfixture.10')[0]))
  await new Promise(resolve => setTimeout(resolve, remaining))
  assert.equal(attempts.get('Wfixture.10').length, 4, 'permanent failure must stop after the bounded attempts')
  assert.ok(abortedIcons.has('Wfixture.10'), 'a request still in flight at the deadline must be aborted')
  assert.equal(attempts.get('Wfixture.9').length, 4, 'the expanded list must reuse the loaded icon')
  assert.equal(await bottom.locator('li .ai-site-icon').last().innerText(), 'S')
  assert.deepEqual(externalRequests, [], 'icon recovery must stay on the Panel origin')
  if (retryEvidenceDir) await bottom.screenshot({ path: join(retryEvidenceDir, 'OpsCairn-引用图标-列表与永久兜底.png') })
  await page.keyboard.press('Escape')
  await bottom.waitFor({ state: 'hidden' })
  console.log('Same-origin icon recovery and bounded fallback passed in Chromium')

  await page.setViewportSize({ width: 390, height: 720 })
  await render('移动端网页来源。 [[web:Wfixture.6,Wfixture.8]]')
  const hostLabel = hostPill.locator('.ai-web-citation-host')
  assert.equal(await hostLabel.getAttribute('title'), longHostname)
  const ellipsized = element => {
    const style = getComputedStyle(element)
    return style.textOverflow === 'ellipsis' && style.whiteSpace === 'nowrap' && element.scrollWidth > element.clientWidth
  }
  assert.ok(await hostLabel.evaluate(ellipsized))
  assert.equal(await hostPill.locator('.ai-web-citation-count').innerText(), '+1')
  await hostPill.click()
  await preview.waitFor()
  assert.ok(await preview.locator('.publisher-site').first().evaluate(ellipsized))
  await page.keyboard.press('Escape')
  await preview.waitFor({ state: 'hidden' })
  const mobileFooter = page.getByRole('button', { name: '2 个来源' })
  await mobileFooter.click()
  await bottom.waitFor()
  const mobile = await bottom.boundingBox()
  assert.ok(mobile.x >= 0 && mobile.x + mobile.width <= 390)
  assert.equal(await bottom.getByRole('link').count(), 2)
  assert.ok(await bottom.locator('.source-domain').first().evaluate(ellipsized))
  if (evidenceDir) await page.screenshot({ path: join(evidenceDir, 'OpsCairn-图标-移动域名省略.png') })
  console.log('Footer stacking, counts, keyboard focus, mobile and same-origin favicons passed')

  const expectedPages = await page.evaluate(() => window.saveToolHistory())
  await page.reload()
  const activity = page.locator('section.activity')
  await activity.locator('.activity-heading').click()
  const details = activity.locator('details.tool-detail')
  for (const detail of await details.all()) await detail.locator('summary').click()
  const webIcon = await activity.locator('.activity-heading .activity-icon path').getAttribute('d')
  assert.match(webIcon, /M3 12h18 M12 3a4 9/)
  for (const index of [0, 1]) {
    assert.equal(await details.nth(index).locator('.tool-icon path').getAttribute('d'), webIcon)
  }
  const searchPages = details.nth(0).locator('.citation-list')
  const pills = searchPages.locator(citation)
  assert.deepEqual(await ids(searchPages), expectedPages.map(source => source.id), 'render all 20 pages in recorded order')
  assert.equal(await searchPages.locator('.ai-web-citation-count').count(), 0)
  assert.equal(await details.nth(0).locator('dt').count(), 0, 'search pages need no label column')
  assert.equal(await details.nth(2).locator(citation).count(), 0)
  assert.doesNotMatch(await activity.innerText(), /结果数|用量|credits/)
  assert.ok(await searchPages.evaluate(list => {
    const rows = new Set([...list.children].map(pill => pill.getBoundingClientRect().top))
    const payload = list.closest('.tool-payload')
    return rows.size > 1 && list.scrollWidth <= list.clientWidth && list.clientWidth === payload.clientWidth
  }), 'narrow search results must use full detail width and wrap without overflow')
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  for (const index of [1, 2]) {
    const pill = pills.nth(index)
    await pill.focus()
    await page.keyboard.press('Enter')
    await preview.getByRole('link').waitFor()
    assert.equal(await preview.getByRole('link').getAttribute('href'), expectedPages[index].url)
    await page.keyboard.press('Escape')
    assert.ok(await pill.evaluate(button => button === document.activeElement))
  }
  const fetched = details.nth(1)
  assert.match(await fetched.innerText(), /页面标题.*页面 2/s)
  await fetched.locator(citation).click()
  assert.equal(await preview.getByRole('link').getAttribute('href'), expectedPages[1].url)
  assert.deepEqual(externalRequests, [])
  console.log('20 saved tool pages retained order, wrapped, and opened the correct same-domain results')

  const tableEvidenceDir = process.env.OPSCAIRN_MARKDOWN_TABLE_EVIDENCE_DIR
  const impact = '不会影响 DSM 的文件共享，也不会阻止当前存储卷正常挂载。通常只影响 NUMA 架构相关的资源调度。如果这台机器只有一个 NUMA 节点，可以先观察。'
  const markdown = [
    '### DSM 服务状态',
    '',
    '以下是失败单元及其影响。',
    '',
    '| 失败单元 | 是做什么的 | 对这台 DSM 的影响 |',
    '| --- | --- | --- |',
    '| `numanod.service` | NUMA 节点守护进程 | ' + impact + ' |',
    '| syno-example.service | 示例服务 | 此项仅出现在演示环境，其他服务可继续运行。 |',
    '',
    '建议先核实服务状态，再决定是否需要处理。',
  ].join('\n')
  await page.evaluate(() => sessionStorage.removeItem('web-tool-history'))
  await page.reload()
  await page.waitForFunction(() => typeof window.setAnswer === 'function')
  await render(markdown)
  const table = prose.getByRole('table')
  const frame = prose.locator('.ai-markdown-table')
  assert.deepEqual(await table.getByRole('columnheader').allTextContents(), ['失败单元', '是做什么的', '对这台 DSM 的影响'])
  const service = table.locator('tbody tr:first-child td:first-child code')
  assert.equal(await service.innerText(), 'numanod.service')
  assert.equal(await service.evaluate(element => element.getClientRects().length), 1)
  const visibleTextLines = element => {
    const range = document.createRange()
    range.selectNodeContents(element)
    return range.getClientRects().length
  }
  assert.equal(await table.getByRole('cell', { name: 'syno-example.service' }).evaluate(visibleTextLines), 1)
  const longCell = table.getByRole('cell', { name: impact })
  assert.ok(await longCell.evaluate(element => {
    const range = document.createRange()
    range.selectNodeContents(element)
    return range.getClientRects().length > 2 && element.getBoundingClientRect().width <= 325
  }), 'long descriptions should wrap within a bounded column')
  const available = await frame.evaluate(element => element.scrollWidth - element.clientWidth)
  assert.ok(available > 0)
  assert.ok(await frame.evaluate(element => element.closest('.ai-prose').scrollWidth === element.closest('.ai-prose').clientWidth))
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  if (tableEvidenceDir) await page.locator('#fixture').screenshot({ path: join(tableEvidenceDir, 'markdown-table-left.png') })
  await frame.hover()
  await page.mouse.wheel(available + 50, 0)
  await page.waitForFunction(() => {
    const element = document.querySelector('.ai-markdown-table')
    return element.scrollLeft === element.scrollWidth - element.clientWidth
  })
  assert.equal(await page.evaluate(() => window.scrollX), 0)
  if (tableEvidenceDir) await page.locator('#fixture').screenshot({ path: join(tableEvidenceDir, 'markdown-table-right.png') })

  await page.setViewportSize({ width: 1280, height: 850 })
  assert.ok(await frame.evaluate(element => element.scrollWidth === element.clientWidth))
  assert.equal(await table.evaluate(element => getComputedStyle(element).display), 'table')
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1280)
  await table.evaluate(element => {
    const width = table => [...table.querySelectorAll('th')].map(cell => cell.getBoundingClientRect().width)
    const frame = element.parentElement
    const original = width(element)
    const plain = element.cloneNode(true)
    frame.after(plain)
    const baseline = width(plain)
    plain.remove()
    if (baseline.some((value, index) => Math.abs(value - original[index]) > 1)) {
      throw new Error('Desktop table column sizes changed: ' + JSON.stringify({ original, baseline }))
    }
  })
  if (tableEvidenceDir) await page.locator('#fixture').screenshot({ path: join(tableEvidenceDir, 'markdown-table-desktop.png') })
  console.log('Markdown table scrolls within 390px chat, keeps service names intact and fits at desktop widths')
} finally {
  await browser?.close()
  await server.close()
}
