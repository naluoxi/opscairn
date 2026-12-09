import assert from 'node:assert/strict'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { createServer } from 'vite'

const fixtureUrl = '/__metric-chart-fixture'
const fixture = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8">
    <title>MetricChart header examples</title>
    <style>
      body { margin: 24px; font: 14px system-ui; }
      #chart { max-width: 1120px; margin: auto; }
      #chart:not(.gallery) { max-width: 840px; }
      #chart:not(.gallery), .gallery .metric-chart {
        background: var(--oc-surface); border: 1px solid var(--oc-border); border-radius: 8px;
      }
      .gallery-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 18px; }
      .gallery h1 { margin: 0 0 6px; font-size: 24px; }
      .gallery p { margin: 0 0 12px; color: var(--oc-muted); }
      .gallery .chart-title h2 { margin: 0; font-size: 21px; }
      .gallery .chart-readout strong { font-size: 17px; }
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
      const root = document.querySelector('#chart')
      window.setChartOptions = (useDashes, useNetworkScale) => {
        dashed.value = useDashes
        network.value = useNetworkScale
      }
      if (location.search === '?gallery') root.classList.add('gallery')
      const examples = [
        { caption: 'One solid series · both slots', title: 'Receive rate', value: '20.00 B/s', series: [receive] },
        { caption: 'Solid and dashed · both slots', title: 'Network rates', value: '↑ 51.00 B/s',
          series: [receive, { ...send, dashed: true }], networkRateScale: { unit: 'B/s', divisor: 1 } },
        { caption: 'Title slot only · signed scale', title: 'SMART temperature', signed: true, unit: '°C',
          series: [{ ...send, name: 'Temperature' }],
          points: [point(0, 0, -12, true), point(1, 0, -8), point(2, 0, 6), point(3, 0, 12),
            point(7, 0, 4, true), point(8, 0, -6), point(9, 0, -2), point(10, 0, 8)] },
        { caption: 'Both slots omitted', series: [receive, { ...send, dashed: true }] },
      ]
      const gallery = () => [
        h('h1', 'MetricChart header examples'),
        h('p', 'Simulated samples. Dashed guides mark measured text baselines.'),
        h('div', { class: 'gallery-grid' }, examples.map(({ caption, title, value, ...props }) => h('section', { key: caption }, [
          h('p', caption),
          h(MetricChart, { ...chartProps, ...props }, {
            ...(title ? { title: () => h('h2', title) } : {}),
            ...(value ? { readout: () => h('strong', value) } : {}),
          }),
        ]))),
      ]
      createApp({
        setup: () => {
          if (location.search === '?gallery') return gallery
          return () => h(MetricChart, {
            ...chartProps,
            series: [receive, { ...send, ...(dashed.value ? { dashed: true } : {}) }],
            networkRateScale: network.value ? { unit: 'B/s', divisor: 1 } : undefined,
          })
        },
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

async function inspectHeader(row, showGuide) {
  return row.evaluate((header, showGuide) => {
    const baseline = element => {
      const probe = document.createElement('span')
      probe.style.cssText = 'display:inline-block;width:0;height:0;vertical-align:baseline'
      element.append(probe)
      const y = probe.getBoundingClientRect().top
      probe.remove()
      return y
    }
    const items = [...header.querySelectorAll('h2, .chart-legend-item, strong')]
    const baselines = items.map(baseline)
    const markers = [...header.querySelectorAll('.chart-legend-item > :is(i, svg)')].map(marker => {
      const box = marker.getBoundingClientRect()
      return box.y + box.height / 2 - baseline(marker.parentElement)
    })
    if (showGuide) {
      const guide = document.createElement('div')
      guide.style.cssText = 'position:absolute;pointer-events:none;border-top:1px dashed #b45e75;opacity:.65'
      const box = header.getBoundingClientRect()
      Object.assign(guide.style, {
        width: box.width + 'px',
        left: box.left + window.scrollX + 'px',
        top: baselines[0] + window.scrollY + 'px',
      })
      document.body.append(guide)
    }
    return { baselines, markers }
  }, showGuide)
}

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

    await page.setViewportSize({ width: 1168, height: 820 })
    await page.goto(url + '?gallery')
    const rows = page.locator('.gallery .chart-header')
    await rows.last().waitFor()
    assert.equal(await rows.count(), 4)
    assert.equal(await rows.locator('h2').count(), 3)
    assert.equal(await rows.locator('strong').count(), 2)
    assert.equal(await rows.nth(2).locator('.chart-readout').count(), 0)
    assert.equal(await rows.last().locator('.chart-title, .chart-readout').count(), 0)
    const signedPlot = page.locator('.gallery section').nth(2).getByRole('img')
    assert.equal(await signedPlot.locator('stop[stop-opacity="0"]').getAttribute('offset'), '0.5')
    assert.equal((await signedPlot.locator('path[fill^="url("]').getAttribute('d')).match(/,105.00 Z/g)?.length, 2)
    await page.evaluate(() => document.fonts.ready)
    const guides = Boolean(process.env.OPSCAIRN_METRIC_CHART_GALLERY_SCREENSHOT)
    for (const row of await rows.all()) {
      const { baselines, markers } = await inspectHeader(row, guides)
      assert.ok(Math.max(...baselines) - Math.min(...baselines) < 0.5, 'Mixed font sizes share a measured text baseline')
      assert.ok(Math.max(...markers) - Math.min(...markers) < 0.5, 'Dots and dashes center at the same height relative to text')
    }
    if (guides) {
      await page.screenshot({ path: process.env.OPSCAIRN_METRIC_CHART_GALLERY_SCREENSHOT, fullPage: true })
    }
    console.log('Passed MetricChart breaks, line styles, fill, and header baselines in Chromium')
  } finally {
    await browser.close()
  }
} finally {
  await server.close()
}
