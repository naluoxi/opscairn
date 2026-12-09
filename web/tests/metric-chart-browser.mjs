import assert from 'node:assert/strict'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { createServer } from 'vite'

const fixtureUrl = '/__metric-chart-fixture'
const fixture = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8">
    <title>MetricChart line styles</title>
    <style>
      body { margin: 24px; font: 14px system-ui; }
      #chart {
        max-width: 840px; margin: auto;
        background: var(--oc-surface); border: 1px solid var(--oc-border); border-radius: 8px;
      }
    </style>
  </head>
  <body>
    <main id="chart"></main>
    <script type="module">
      import { createApp, h, ref } from 'vue'
      import MetricChart from '/src/components/MetricChart.vue'
      import '/src/styles/theme.css'

      const start = Date.UTC(2026, 11, 9, 11)
      const point = (minute, receive, send, breakBefore = false) => ({
        at: new Date(start + minute * 60_000).toISOString(),
        resolution: 60,
        break_before: breakBefore,
        values: { receive, send },
      })
      const points = [
        point(0, 16, 31, true), point(1, 23, 38), point(2, 19, 34), point(3, 24, 41),
        point(7, 12, 30, true), point(8, 26, undefined), point(9, 17, 37), point(10, 20, 51),
      ]
      const dashed = ref(false)
      const network = ref(false)
      const receive = { key: 'receive', name: 'Receive rate', color: '#4a7ec7' }
      const send = { key: 'send', name: 'Send rate', color: '#3a9a82' }
      const chartProps = { start, end: start + 600_000, points, unit: 'B/s' }
      window.setChartOptions = (useDashes, useNetworkScale) => {
        dashed.value = useDashes
        network.value = useNetworkScale
      }
      createApp({
        setup: () => () => h(MetricChart, {
          ...chartProps,
          series: [receive, { ...send, ...(dashed.value ? { dashed: true } : {}) }],
          networkRateScale: network.value ? { unit: 'B/s', divisor: 1 } : undefined,
        }),
      }).mount('#chart')
    </script>
  </body>
</html>`

const server = await createServer({
  root: fileURLToPath(new URL('../', import.meta.url)),
  server: { host: '127.0.0.1', ws: false },
  plugins: [{
    name: 'metric-chart-fixture',
    configureServer(vite) {
      vite.middlewares.use(fixtureUrl, async (_request, response, next) => {
        try {
          const html = await vite.transformIndexHtml(fixtureUrl, fixture)
          response.setHeader('Content-Type', 'text/html; charset=utf-8')
          response.end(html)
        } catch (error) {
          next(error)
        }
      })
    },
  }],
})

try {
  await server.listen(0)
  const browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  try {
    const page = await browser.newPage({ viewport: { width: 920, height: 380 }, timezoneId: 'UTC', locale: 'en-US' })
    const url = `http://127.0.0.1:${server.httpServer.address().port}${fixtureUrl}`
    await page.goto(url)
    const plot = page.getByRole('img')
    const strokes = plot.locator(':scope > path[stroke]')
    const legend = page.locator('.chart-legend')
    const areas = plot.locator('path[fill^="url("]')
    const isolated = plot.locator('g > path[stroke-linecap="round"]')
    const shape = (elements) => elements.evaluateAll(paths => paths.map(path => path.getAttribute('d')))
    const dashes = (elements) => elements.evaluateAll(paths => paths.map(path => getComputedStyle(path).strokeDasharray))
    await strokes.last().waitFor()
    await page.evaluate(() => document.fonts.ready)

    const original = await shape(strokes)
    const originalAreas = await shape(areas)
    assert.deepEqual(await dashes(strokes), ['none', 'none'])
    assert.equal(await legend.locator('i').count(), 2)
    assert.equal(originalAreas.length, 2, 'Solid series fill by default without a network scale')
    assert.ok(original.every(path => path.includes(' C')))
    assert.ok(originalAreas.every(path => (path.match(/,180.00 Z/g) ?? []).length === 2))
    assert.equal(await isolated.count(), 1)

    await page.evaluate(() => window.setChartOptions(true, false))
    const mixed = await dashes(strokes)
    assert.deepEqual(mixed, ['none', '6px, 4px'])
    assert.equal(await legend.locator('i').count(), 1)
    assert.deepEqual(await dashes(legend.locator('path')), ['6px, 4px'])
    assert.deepEqual(await shape(strokes), original)
    assert.deepEqual(await shape(areas), originalAreas.slice(0, 1), 'Dashed series has no fill')
    assert.equal(await isolated.count(), 1)
    assert.deepEqual(await dashes(isolated), ['none'])
    assert.deepEqual(original.map(path => path.match(/ M/g)?.length), [2, 3], 'Preserve explicit breaks and missing values')
    assert.match(original[1], /M[\d.,]+ M/, 'Keep an isolated sample between the gaps')

    if (process.env.OPSCAIRN_METRIC_CHART_SCREENSHOT) {
      await page.locator('#chart').screenshot({ path: process.env.OPSCAIRN_METRIC_CHART_SCREENSHOT })
    }

    await page.evaluate(() => window.setChartOptions(false, true))
    assert.equal(await areas.count(), 2)
    assert.ok((await shape(strokes)).every(path => path.includes(' C')), 'Network scale shares the default geometry')

    console.log('Passed MetricChart breaks, line styles, and fill in Chromium')
  } finally {
    await browser.close()
  }
} finally {
  await server.close()
}
