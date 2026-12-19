import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { cumulativeReceive, cumulativeSend, dashboardNetworkTrafficChart } =
    await server.ssrLoadModule('/src/networkRates.ts')
  const { networkRoleLabel } = await server.ssrLoadModule('/src/apis/monitoring.ts')
  assert.equal(networkRoleLabel({ role: 'NETWORK_ROLE_UNKNOWN' }), '')
  assert.equal(networkRoleLabel({ role: 'NETWORK_ROLE_UNKNOWN', master: 'bond0' }), 'bond0 成员')
  assert.equal(networkRoleLabel({ role: 'NETWORK_ROLE_INTERNAL', master: 'bond0' }), '内部接口 · bond0 成员')
  const start = Date.UTC(2026, 0, 1)
  const width = 300000
  const time = bucket => new Date(start + bucket * width).toISOString()
  const bothRates = { net_uplink_send: 10, net_uplink_recv: 20 }
  const bucket = (index, values, bytes, complete = true) => ({
    at: time(index),
    resolution: 300,
    values,
    ...(bytes && { network_bytes: { ...bytes, complete, interval_start: time(index - 1) } }),
  })
  const increments = { sent: '10', received: '20' }
  const zero = { sent: '0', received: '0' }
  const input = [
    bucket(1, bothRates, increments, false),
    bucket(2, bothRates, increments, false),
    bucket(3, bothRates),
    bucket(4, bothRates, increments),
    bucket(6, { net_uplink_send: 0, net_uplink_recv: 0 }, zero),
    bucket(7, { net_uplink_recv: 20 }, increments),
    bucket(8, bothRates, increments),
  ]
  const chart = dashboardNetworkTrafficChart(input, start, start + 8 * width)
  assert.deepEqual(chart.points.map(point => point.values[cumulativeSend]), [10, 20, undefined, 30, 30, undefined, 50])
  assert.deepEqual(chart.points.map(point => point.values[cumulativeReceive]), [20, 40, undefined, 60, 60, 80, 100])
  assert.deepEqual(chart.points.map(point => point.series_break_before[cumulativeSend]), [true, false, false, false, true, true, true])
  assert.deepEqual(chart.points.map(point => point.series_break_before[cumulativeReceive]), [true, false, false, false, true, false, false])
  for (const { series_break_before: breaks } of chart.points) {
    assert.equal(breaks[cumulativeSend], breaks.net_uplink_send)
    assert.equal(breaks[cumulativeReceive], breaks.net_uplink_recv)
  }
  assert.equal(dashboardNetworkTrafficChart([input[2]], start, start + 8 * width).byteScale, undefined)
  assert.equal(dashboardNetworkTrafficChart([input[4]], start, start + 8 * width).byteScale.unit, 'B')
} finally {
  await server.close()
}
