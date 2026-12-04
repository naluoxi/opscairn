import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { livePoint, trimMonitorHistory } = await server.ssrLoadModule('/src/publicMonitorHistory.ts')
  const base = Date.UTC(2026, 0, 1)
  const time = seconds => new Date(base + seconds * 1000).toISOString()
  const { formatNetworkRate, formatNetworkRates, networkRateChart } = await server.ssrLoadModule('/src/networkRates.ts')
  for (const [value, expected] of [
    [0, '0.00 B/s'], [0.001, '<0.01 B/s'], [1023, '1023.00 B/s'], [1024, '1.00 KiB/s'],
    [1024 ** 2, '1.00 MiB/s'], [1024 ** 3, '1.00 GiB/s'], [1024 ** 5, '1.00 PiB/s'],
    [undefined, '—'], [null, '—'], [NaN, '—'], [Infinity, '—'], [-1, '—'],
  ]) assert.equal(formatNetworkRate(value), expected)
  assert.deepEqual(formatNetworkRates({ send_rate: 2 * 1024 ** 2, recv_rate: 1 }), { send: '2.00 MiB/s', receive: '<0.01 MiB/s' })
  assert.deepEqual(formatNetworkRates({ send_rate: 8, recv_rate: 1024 }), { send: '0.01 KiB/s', receive: '1.00 KiB/s' })
  assert.deepEqual(formatNetworkRates({ send_rate: 0, recv_rate: 1024 }), { send: '0.00 KiB/s', receive: '1.00 KiB/s' })
  assert.deepEqual(formatNetworkRates({ recv_rate: 0 }), { send: '—', receive: '0.00 B/s' })

  const point = (seconds, values) => ({ at: time(seconds), resolution: 1, values })
  const history = [
    point(0, { net_uplink_send: 1024 ** 4 }),
    { ...point(1, { net_uplink_recv: 1024 }), maximum: { net_uplink_recv: 1024 ** 3 } },
    point(2, { cpu: 99 }),
    point(3, { net_uplink_send: 0 }),
    point(4, { net_uplink_recv: 1024 ** 2 }),
  ]
  const chart = networkRateChart(history, base + 1000, base + 3000)
  assert.deepEqual(chart.points, history.slice(1, 4), 'Include boundary samples and preserve gaps')
  assert.equal(chart.scale.unit, 'KiB/s', 'Use plotted values in view, without bucket maxima')
  assert.equal(formatNetworkRate(1, chart.scale), '<0.01 KiB/s')
  assert.equal(networkRateChart(history, base + 3000, base + 4000).scale.unit, 'MiB/s')
  assert.deepEqual(networkRateChart(history, base + 3000, base + 3000).points, [history[3]], 'Zero is a sample')
  assert.deepEqual(networkRateChart([point(0, { net_uplink_recv: NaN }), point(1, {})], base, base + 1000).points, [])

  const sample = { online: true, reported_at: time(10), cpu: 31, send_rate: 0 }
  const initial = livePoint(sample, undefined, false)
  assert.equal(initial.at, sample.reported_at)
  assert.deepEqual(initial.values, { cpu: 31, net_uplink_send: 0 })
  assert.equal(livePoint(sample, initial, false), undefined)
  assert.equal(livePoint({ ...sample, reported_at: time(9) }, initial, false), undefined)
  assert.equal(livePoint({ ...sample, online: false }, initial, false), undefined)
  assert.equal(livePoint({ ...sample, reported_at: time(13) }, initial, false).break_before, false)
  assert.equal(livePoint({ ...sample, reported_at: time(13) }, initial, true).break_before, true)
  assert.equal(livePoint({ ...sample, reported_at: time(16) }, initial, false).break_before, true)

  const observations = Array.from({ length: 4000 }, (_, index) => ({
    at: time(index * 3), resolution: 3, values: { cpu: index }, break_before: index === 1200,
  }))
  const end = Date.parse(observations.at(-1).at)
  for (const hours of [1, 6, 24, 168, 720]) {
    const retained = trimMonitorHistory(observations, end, hours)
    assert.ok(retained.length <= 1200)
    assert.ok(retained.every(p => Date.parse(p.at) >= end - hours * 3600000))
    assert.deepEqual(retained.slice(-200), observations.slice(-200))
    assert.equal(new Set(retained.map(p => p.at)).size, retained.length)
    assert.ok(retained.every(p => time(p.values.cpu * 3) === p.at))
    if (hours > 1) assert.ok(retained.some(p => p.break_before))
  }
} finally {
  await server.close()
}
