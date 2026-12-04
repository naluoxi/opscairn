import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { parseCapacity, capacityDraft, capacitySettingDirty } = await server.ssrLoadModule('/src/capacity.ts')
  assert.equal(parseCapacity('1.5', 'GiB'), '1610612736')
  assert.equal(parseCapacity('0.5', 'MiB'), '524288')
  assert.equal(parseCapacity('9007199254740993', 'B'), '9007199254740993')
  for (const input of ['', '0', '-1', '1e3', ' 2', '2 ', '1.0000001']) assert.equal(parseCapacity(input, 'GiB'), undefined)
  assert.equal(parseCapacity('0.1', 'B'), undefined)
  assert.deepEqual(capacityDraft('2147483648'), { amount: '2', unit: 'GiB' })
  assert.deepEqual(capacityDraft('268435456'), { amount: '256', unit: 'MiB' })
  assert.deepEqual(capacityDraft('9007199254740993'), { amount: '9007199254740993', unit: 'B' })
  const unchanged = { amount: '2', unit: 'GiB' }
  assert.equal(capacitySettingDirty(undefined, unchanged), false)
  assert.equal(capacitySettingDirty({ value: '2147483648', version: '0' }, unchanged), true, 'the configured default can be saved unchanged on first use')
  assert.equal(capacitySettingDirty({ value: '2147483648', version: '1' }, unchanged), false)
  assert.equal(capacitySettingDirty({ value: '2147483648', version: '1' }, { amount: '3', unit: 'GiB' }), true)

  const { diskUsagePercent, percent } = await server.ssrLoadModule('/src/apis/monitoring.ts')
  const gib = size => Math.round(size * 1024 ** 3).toString()
  const disks = [
    { mountpoint: '/', total: gib(7.8), used: gib(1.6), used_percent: 21.4 },
    { mountpoint: '/volume1', total: gib(447.3), used: gib(170.5), used_percent: 38.1 },
    { mountpoint: '/volume2', total: gib(3.5 * 1024), used: gib(2.1 * 1024), used_percent: 60.5 },
  ]
  assert.equal(percent(diskUsagePercent(disks)), '57.5%')
  assert.equal(diskUsagePercent(undefined), undefined, 'legacy sample without details')
  assert.equal(diskUsagePercent([]), undefined)
  assert.equal(diskUsagePercent([{ used: '7' }, { total: '0' }, { total: '4', used: '9' }]), undefined)
  assert.equal(diskUsagePercent([{ total: '1024' }, { total: 'not bytes', used: '3' }, { total: '20', used: '-1' }]), 0)
  const identicalRow = { mountpoint: '/data', total: '9007199254740993', used: '4503599627370497' }
  assert.equal(percent(diskUsagePercent([identicalRow, identicalRow, { total: '9007199254740993' }])), '33.3%', 'count each reported row')
  console.log('Capacity checks passed: weighted disk usage, legacy samples and capacity settings.')
} finally {
  await server.close()
}
