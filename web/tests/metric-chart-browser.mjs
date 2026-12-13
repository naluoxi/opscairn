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
      @media (max-width: 600px) { .gallery-grid { grid-template-columns: minmax(0, 1fr); } }
    </style>
  </head>
  <body>
    <main id="chart"></main>
    <script type="module">
      import { createApp, createCommentVNode, Fragment, h, ref } from 'vue'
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
      const connectNulls = ref()
      const conditionalSlots = ref('omitted')
      window.setConditionalSlots = state => { conditionalSlots.value = state }
      const receive = { key: 'receive', name: 'Receive rate', color: '#4a7ec7' }
      const send = { key: 'send', name: 'Send rate', color: '#3a9a82' }
      const chartProps = { start, end: start + 600_000, points, unit: 'B/s' }
      const history = ref(chartProps)
      window.updateHistory = (offset, duration) => {
        history.value = { ...chartProps, start: start + offset, end: start + offset + duration }
      }
      const root = document.querySelector('#chart')
      window.setChartOptions = (useDashes, useNetworkScale) => {
        dashed.value = useDashes
        network.value = useNetworkScale
      }
      window.setConnectNulls = value => { connectNulls.value = value }
      const gapPoint = (minute, value, breakBefore) => ({
        ...point(minute, value, minute * 4),
        break_before: breakBefore,
        values: value === undefined ? { send: minute * 4 } : { receive: value, send: minute * 4 },
      })
      const gapPoints = [
        gapPoint(0, 12), gapPoint(1, null), gapPoint(2, 0), gapPoint(3), gapPoint(4, 20),
        gapPoint(7, null), gapPoint(8, 30, false), gapPoint(9, null, true), gapPoint(10, 40, false),
        gapPoint(12, 50, true), gapPoint(15, 60, false), gapPoint(18, 70),
      ]
      const gapChart = () => h(MetricChart, {
        ...chartProps,
        end: start + 18 * 60_000,
        points: gapPoints,
        series: [receive, send],
        ...(connectNulls.value !== undefined ? { connectNulls: connectNulls.value } : {}),
      })
      if (location.search === '?gallery') root.classList.add('gallery')
      const examples = [
        { caption: 'Readout only · left-aligned legend', value: '20.00 B/s', series: [{ ...receive, name: '内存' }] },
        { caption: 'Solid and dashed · both slots', title: 'Network rates', value: '↑ 51.00 B/s',
          series: [receive, { ...send, dashed: true }], networkRateScale: { unit: 'B/s', divisor: 1 } },
        { caption: 'Title slot only · signed scale', title: 'SMART temperature', signed: true, unit: '°C',
          series: [{ ...send, name: '温度' }],
          points: [point(0, 0, -12, true), point(1, 0, -8), point(2, 0, 6), point(3, 0, 12),
            point(7, 0, 4, true), point(8, 0, -6), point(9, 0, -2), point(10, 0, 8)] },
        { caption: 'Both slots omitted · left-aligned legend', conditional: true,
          series: [receive, { ...send, dashed: true }] },
      ]
      const gallery = () => [
        h('h1', 'MetricChart header examples'),
        h('p', 'Simulated samples. Dashed guides mark measured text baselines.'),
        h('div', { class: 'gallery-grid' }, examples.map(({ caption, title, value, conditional, ...props }) => {
          const slots = {
            ...(title ? { title: () => h('h2', title) } : {}),
            ...(value ? { readout: () => h('strong', value) } : {}),
          }
          if (conditional && conditionalSlots.value !== 'omitted') {
            slots.title = () => conditionalSlots.value === 'both'
              ? h('h2', 'Network rates')
              : h(Fragment, [createCommentVNode('v-if')])
            slots.readout = () => conditionalSlots.value !== 'empty' ? h('strong', '51.00 B/s') : null
          }
          return h('section', { key: caption }, [h('p', caption), h(MetricChart, { ...chartProps, ...props }, slots)])
        })),
      ]
      createApp({
        setup: () => {
          if (location.search === '?gallery') return gallery
          if (location.search === '?nulls') return gapChart
          return () => h(MetricChart, {
            ...history.value,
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
    const items = [...header.querySelectorAll('h2, .chart-legend-item > span, strong')]
    const baselines = items.map(baseline)
    const markers = [...header.querySelectorAll('.chart-legend-item > :is(i, svg)')].map(marker => {
      const box = marker.getBoundingClientRect()
      const label = marker.nextElementSibling.getBoundingClientRect()
      return box.y + box.height / 2 - (label.y + label.height / 2)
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
    const bounds = selector => {
      const box = header.querySelector(selector)?.getBoundingClientRect()
      return box && { left: box.left, right: box.right }
    }
    const { left, right } = header.getBoundingClientRect()
    return {
      baselines, markers, left, right,
      legend: bounds('.chart-legend-items'),
      readout: bounds('.chart-readout strong'),
    }
  }, showGuide)
}

try {
  await server.listen(0)
  const browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM })
  try {
    const page = await browser.newPage({ viewport: { width: 920, height: 380 }, timezoneId: 'UTC', locale: 'en-US' })
    const url = `http://127.0.0.1:${server.httpServer.address().port}${fixtureUrl}`
    await page.emulateMedia({ reducedMotion: 'no-preference' })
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

    const reveal = plot.locator('clipPath rect')
    await reveal.waitFor({ state: 'detached' })
    await page.evaluate(() => window.updateHistory(1000, 600_000))
    assert.equal(await reveal.count(), 0, 'Rolling updates retain the completed chart')
    await page.evaluate(() => window.updateHistory(0, 900_000))
    assert.equal(await reveal.evaluate(rect => getComputedStyle(rect).animationName), 'oc-chart-grow')
    await page.emulateMedia({ reducedMotion: 'reduce' })
    assert.equal(await reveal.evaluate(rect => getComputedStyle(rect).animationName), 'none')

    await page.goto(url + '?nulls')
    await strokes.last().waitFor()
    const axis = await plot.locator('g > line').first().evaluate(line => [
      Number(line.getAttribute('x1')), Number(line.getAttribute('x2')),
    ])
    const sampleX = minute => Number((axis[0] + (axis[1] - axis[0]) * minute / 18).toFixed(2))
    const starts = path => [...path.matchAll(/M([\d.]+),/g)].map(match => Number(match[1]))
    const endpoints = path => path.trim().split(/ [MC]/).map(segment => segment.split(' ').at(-1))
    const defaultPaths = await shape(strokes)
    assert.deepEqual(starts(defaultPaths[0]), [0, 2, 4, 8, 10, 12, 18].map(sampleX))
    assert.ok(endpoints(defaultPaths[0]).includes(`${sampleX(2).toFixed(2)},180.00`), 'Zero remains a drawable sample')

    await page.evaluate(() => window.setConnectNulls(true))
    const connected = await shape(strokes)
    assert.deepEqual(starts(connected[0]), [0, 8, 10, 12, 18].map(sampleX),
      'Join short gaps. Keep time gaps and break_before on empty or valid samples.')
    assert.deepEqual(endpoints(connected[0]), endpoints(defaultPaths[0]), 'Do not add or remove valid samples')
    assert.equal(connected[1], defaultPaths[1], 'Series without nulls keeps its existing geometry')
    assert.deepEqual(starts(connected[1]), [0, 7, 9, 12, 18].map(sampleX),
      'Explicit false still takes priority over the time heuristic, as in SMART history')

    for (const [minute, expected] of [[1, '—'], [3, '—'], [2, '0.00 B/s']]) {
      await plot.evaluate((svg, x) => {
        const point = new DOMPoint(x, 100).matrixTransform(svg.getScreenCTM())
        svg.dispatchEvent(new PointerEvent('pointermove', { pointerType: 'mouse', clientX: point.x, clientY: point.y }))
      }, sampleX(minute))
      assert.equal(await page.getByRole('tooltip').locator('strong').first().innerText(), expected)
      assert.equal(await plot.locator('circle').count(), minute === 2 ? 2 : 1)
    }
    await page.evaluate(() => window.setConnectNulls(false))
    assert.deepEqual(await shape(strokes), defaultPaths, 'Explicit false restores the default')

    await page.setViewportSize({ width: 1168, height: 820 })
    await page.goto(url + '?gallery')
    const rows = page.locator('.gallery .chart-header')
    await rows.last().waitFor()
    assert.equal(await rows.count(), 4)
    assert.equal(await rows.locator('h2').count(), 2)
    assert.equal(await rows.locator('strong').count(), 2)
    assert.equal(await rows.nth(2).locator('.chart-readout').count(), 0)
    assert.equal(await rows.last().locator('.chart-title, .chart-readout').count(), 0)
    const signedPlot = page.locator('.gallery section').nth(2).getByRole('img')
    assert.equal(await signedPlot.locator('stop[stop-opacity="0"]').getAttribute('offset'), '0.5')
    assert.equal((await signedPlot.locator('path[fill^="url("]').getAttribute('d')).match(/,105.00 Z/g)?.length, 2)
    await page.evaluate(() => document.fonts.ready)
    const guides = Boolean(process.env.OPSCAIRN_METRIC_CHART_GALLERY_SCREENSHOT)
    const galleryRows = await rows.all()
    for (const [index, row] of galleryRows.entries()) {
      const { baselines, markers, left, right, legend, readout } = await inspectHeader(row, guides)
      assert.ok(Math.max(...baselines) - Math.min(...baselines) < 0.5, 'Mixed font sizes share a measured text baseline')
      assert.ok(markers.every(offset => Math.abs(offset) < 0.5), 'Each marker is vertically centered on its own label')
      if (index === 0 || index === 3) {
        assert.ok(Math.abs(legend.left - left) < 0.5, 'Without a title, the legend stays left')
        if (readout) assert.ok(Math.abs(readout.right - right) < 0.5, 'Readout stays on the right')
      } else if (readout) {
        assert.ok(legend.right < readout.left && Math.abs(readout.right - right) < 0.5, 'Readout follows the right-aligned legend')
      } else {
        assert.ok(Math.abs(legend.right - right) < 0.5, 'Title-only chart keeps the legend on the right')
      }
    }
    if (guides) {
      await page.screenshot({ path: process.env.OPSCAIRN_METRIC_CHART_GALLERY_SCREENSHOT, fullPage: true })
    }
    await page.evaluate(() => window.setConditionalSlots('empty'))
    const conditional = rows.last()
    assert.equal(await conditional.locator('.chart-title, .chart-readout').count(), 2)
    const empty = await inspectHeader(conditional, false)
    assert.ok(Math.abs(empty.legend.left - empty.left) < 0.5, 'Inactive conditional slots leave the legend on the left')
    await page.evaluate(() => window.setConditionalSlots('both'))
    const titled = await inspectHeader(conditional, false)
    assert.ok(titled.legend.right < titled.readout.left && titled.legend.left > titled.left,
      'Rendering a conditional title moves the legend next to the readout')
    await page.evaluate(() => window.setConditionalSlots('readout'))
    const active = await inspectHeader(conditional, false)
    assert.ok(Math.abs(active.legend.left - active.left) < 0.5 && Math.abs(active.readout.right - active.right) < 0.5,
      'An empty conditional title keeps the legend left even with a readout on the right')
    await page.evaluate(() => window.setConditionalSlots('empty'))
    const cleared = await inspectHeader(conditional, false)
    assert.ok(Math.abs(cleared.legend.left - cleared.left) < 0.5, 'Removing the last slot content realigns the legend')

    await page.setViewportSize({ width: 380, height: 820 })
    await page.locator('.gallery .chart-header-wrap').first().waitFor()
    const narrow = await inspectHeader(rows.nth(1), false)
    assert.ok(narrow.baselines[1] > narrow.baselines[0] && narrow.baselines[2] > narrow.baselines[0],
      'Narrow headers wrap the legend below the title and readout')
    assert.ok(Math.abs(narrow.baselines[0] - narrow.baselines.at(-1)) < 0.5)
    assert.ok(narrow.markers.every(offset => Math.abs(offset) < 0.5), 'Wrapped legends keep markers centered on their labels')
    console.log('Passed MetricChart null connections, breaks, tooltip samples, line styles, fill, and header baselines in Chromium')
  } finally {
    await browser.close()
  }
} finally {
  await server.close()
}
