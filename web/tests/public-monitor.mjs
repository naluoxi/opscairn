import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { livePoint, trimMonitorHistory } = await server.ssrLoadModule('/src/publicMonitorHistory.ts')
  const base = Date.UTC(2026, 0, 1)
  const time = seconds => new Date(base + seconds * 1000).toISOString()
  const { cumulativeReceive, cumulativeSend, formatNetworkRate, formatNetworkRates, networkRateChart, networkPeakScale, networkTrafficChart } =
    await server.ssrLoadModule('/src/networkRates.ts')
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

  const recorded = (seconds, sent, received, complete = true) => ({
    ...point(seconds, { net_uplink_send: 2, net_uplink_recv: 1 }),
    network_bytes: { sent: String(sent), received: String(received), complete },
  })
  const traffic = [recorded(0, 1024, 1), recorded(1, 0, 0), point(2, { net_uplink_send: 0 }),
    recorded(3, 1024, 2), recorded(4, 1024, 3, false), recorded(5, 1024, 4), recorded(6, 1024, 0)]
  const totals = networkTrafficChart(traffic, base + 500, base + 6000)
  assert.equal(totals.scale.unit, 'B/s')
  assert.equal(totals.byteScale.unit, 'KiB')
  assert.deepEqual(totals.points.map(sample => sample.values[cumulativeSend]), [1024, 1024, undefined, 2048, 3072, 4096, 5120])
  assert.deepEqual(totals.points.map(sample => sample.values[cumulativeReceive]), [1, 1, undefined, 3, 6, 10, 10])
  assert.deepEqual(totals.points.map(sample => sample.series_break_before?.[cumulativeSend]), [true, false, false, false, false, false, false])
  assert.equal(totals.points[0].bucket_start, new Date(base + 500).toISOString())
  assert.equal(networkTrafficChart(traffic, base + 1500, base + 6000, base + 500).points[0].values[cumulativeSend], undefined,
    'Do not charge a partly expired bucket from a previous public query to a later window')
  assert.equal(networkTrafficChart(history, base, base + 4000).byteScale, undefined, 'Legacy rates do not establish byte totals')
  assert.equal(networkTrafficChart([recorded(0, 0, 0)], base, base + 1000).byteScale.unit, 'B')
  const recovered = { ...recorded(3, 1024, 512, false), network_bytes: {
    sent: '1024', received: '512', complete: false, interval_start: time(0),
  } }
  const after = { ...recorded(4, 100, 50), network_bytes: {
    sent: '100', received: '50', complete: true, interval_start: time(3),
  } }
  assert.equal(networkTrafficChart([recovered, after], base, base + 5000).points[1].values[cumulativeSend], 1124)
  const rolled = networkTrafficChart([recovered, after], base + 1000, base + 5000, base)
  assert.equal(rolled.points[0].values[cumulativeSend], undefined, 'Do not charge an outage interval crossing the shifted start')
  assert.equal(rolled.points[1].values[cumulativeSend], 100)
  const partial = { ...recorded(0, 8, 4), network_bytes: {
    sent: '8', received: '4', complete: true, interval_start: new Date(base + 750).toISOString(),
  } }
  const clipped = networkTrafficChart([partial], base + 500, base + 1000, base)
  assert.equal(clipped.points[0].values[cumulativeSend], 8, 'Keep a partly visible display bucket with fully in-window bytes')

  const wide = [
    { ...recorded(0, 100, 25), resolution: 4320, maximum: { net_uplink_recv: 1024 ** 2 } },
    { ...recorded(4320, 35, 10), resolution: 4320, bucket_end: time(8800) },
    { ...recorded(8640, 15, 12), resolution: 4320, bucket_start: time(8800) },
  ]
  const long = networkTrafficChart(wide, base + 500, base + 9300000)
  assert.equal(long.points[0].bucket_start, new Date(base + 500).toISOString())
  assert.deepEqual(long.points.map(p => p.bucket_end), [time(4320), time(8800), time(9300)])
  assert.deepEqual(long.points.map(p => p.values[cumulativeSend]), [100, 135, 150])
  assert.equal(networkPeakScale(long.points).unit, 'MiB/s')
  assert.equal(long.scale.unit, 'B/s')
  assert.equal(networkPeakScale(traffic), undefined)
  assert.equal(networkPeakScale([{ ...traffic[0], maximum: { net_uplink_send: 0 } }]).unit, 'B/s')

  const sample = { online: true, reported_at: time(10), cpu: 31, send_rate: 0 }
  const initial = livePoint(sample, undefined, false)
  assert.equal(initial.at, sample.reported_at)
  assert.deepEqual(initial.values, { cpu: 31, net_uplink_send: 0 })
  assert.equal(livePoint(sample, initial, false), undefined)
  assert.equal(livePoint({ ...sample, reported_at: time(9) }, initial, false), undefined)
  assert.equal(livePoint({ ...sample, online: false }, initial, false), undefined)
  assert.equal(livePoint({ ...sample, reported_at: time(13) }, initial, false).break_before, false)
  const delayed = livePoint({ ...sample, reported_at: time(13.2) }, initial, false)
  const tail = networkTrafficChart([initial, delayed], base, base + 14000)
  assert.equal(tail.points[1].series_break_before.net_uplink_send, false, 'Respect live sampling jitter')
  assert.equal(livePoint({ ...sample, reported_at: time(13) }, initial, true).break_before, true)
  assert.equal(livePoint({ ...sample, reported_at: time(16) }, initial, false).break_before, true)

  // Use the same append, trim and chart pipeline as a public node left open.
  const windowHours = 6
  const boundary = {
    ...recorded(0, 100, 50),
    resolution: 60,
    values: { net_uplink_send: 1024 ** 3 },
    network_bytes: { sent: '100', received: '50', complete: true, interval_start: time(2) },
  }
  const inside = {
    ...recorded(60, 10, 5),
    resolution: 60,
    network_bytes: { sent: '10', received: '5', complete: true, interval_start: time(59) },
  }
  const rolledHistory = (nextStart) => {
    const latest = livePoint({ ...sample, reported_at: time(21600 + nextStart) }, inside, false)
    const nextEnd = Date.parse(latest.at)
    const retained = trimMonitorHistory([boundary, inside, latest], nextEnd, windowHours)
    return networkTrafficChart(retained, nextEnd - 21600000, nextEnd, base)
  }
  const eligible = rolledHistory(1)
  assert.equal(eligible.points[0].bucket_start, time(1))
  assert.equal(eligible.points[0].values.net_uplink_send, undefined)
  assert.equal(eligible.scale.unit, 'B/s')
  assert.deepEqual(eligible.points.map(p => p.values[cumulativeSend]), [100, 110, undefined])
  assert.deepEqual(rolledHistory(3).points.map(p => p.values[cumulativeSend]), [10, undefined])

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
  const stored = [1, 2, 3].map(seconds => ({
    ...recorded(seconds, 10, 5),
    network_bytes: { sent: '10', received: '5', complete: true, interval_start: time(seconds) },
  }))
  const thinned = trimMonitorHistory([observations[0], ...stored, ...observations.slice(2)], end, windowHours)
  assert.deepEqual(thinned.filter(p => p.network_bytes), stored, 'Keep exact stored observations sharing a thinning bucket')
  assert.equal(networkTrafficChart(thinned, end - 21600000, end).points.filter(p => p.network_bytes).at(-1).values[cumulativeSend], 30)
} finally {
  await server.close()
}
