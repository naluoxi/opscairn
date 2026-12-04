import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { selectResultRow, copyResultRows } = await server.ssrLoadModule('/src/utils/resultSelection.ts')
  let rows = selectResultRow(new Set(), 3, -1, false, false)
  rows = selectResultRow(rows, 1, 3, true, false)
  assert.deepEqual([...rows], [1, 2, 3])
  rows = selectResultRow(rows, 6, 3, false, true)
  rows = selectResultRow(rows, 2, 6, false, true)
  assert.deepEqual([...rows], [1, 3, 6])
  assert.deepEqual([...selectResultRow(rows, 0, 3, true, true)].sort(), [0, 1, 2, 3, 6])
  assert.deepEqual([...selectResultRow(rows, 4, 3, false, false)], [4])
  const fields = ['a', 'b', 'c']
  const data = [[null, '', '\\N'], ['one\ttwo', 'line\nbreak', '"quote"']]
  assert.equal(copyResultRows(fields, data, true), 'a\tb\tc\r\n\\N\t""\t"\\N"\r\n"one\ttwo"\t"line\nbreak"\t"""quote"""')
  assert.equal(copyResultRows(fields, [['0001', '12.50', '中文']], false), '0001\t12.50\t中文')

  const { formatResultText } = await server.ssrLoadModule('/src/utils/resultText.ts')
  assert.equal(formatResultText(['名', 'v'], [['上海', null], ['e\u0301', ''], ['👩‍💻', 'NULL']]),
    '名   | v\n-----+-------\n上海 | NULL\ne\u0301    | ""\n👩‍💻   | "NULL"')
  assert.equal(formatResultText(['备注'], [['a\r\nb\tc'], ['a\\nb'], ['""'], ['a|b']]),
    '备注\n-----------\n"a\\r\\nb\\tc"\n"a\\\\nb"\n"\\"\\""\n"a|b"')
  assert.equal(formatResultText(['id'], []), 'id\n--')
  assert.equal(formatResultText(['值'], [[' '], ['x  ']]), '值\n-----\n" "\n"x  "')
  const big = 'x'.repeat(65536)
  const sparse = [[big, 'first'], ...Array.from({ length: 40 }, () => ['', 'tail'])]
  const formatted = formatResultText(['value', 'end'], sparse)
  assert.ok(formatted.includes(big) && formatted.endsWith('end | tail') && formatted.length < 70000)

  const { resultWidths } = await server.ssrLoadModule('/src/utils/resultWidths.ts')
  const measure = text => text.length * 8
  assert.deepEqual(resultWidths(['id', 'name'], undefined, [['1', 'api']], 1000, measure), [58, 60])
  const narrative = 'x'.repeat(250)
  assert.deepEqual(resultWidths(['plan'], undefined, [[narrative]], 1000, measure), [956])
  assert.deepEqual(resultWidths(['plan'], undefined, [[narrative]], 390, measure), [560])
  const many = ['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h']
  const samples = Array.from({ length: 100 }, () => many.slice())
  samples[99][0] = narrative
  assert.ok(resultWidths(many, undefined, samples, 1000, measure)[0] < 120)
  samples.forEach(row => { row[1] = narrative })
  assert.ok(resultWidths(many, undefined, samples, 1000, measure)[1] <= 256)

  const { mergeDrafts } = await server.ssrLoadModule('/src/sqlDrafts.ts')
  const original = { active: 'a', tabs: [{ id: 'a', title: '查询', sql: 'SELECT 1' }] }
  const closed = { active: '', tabs: [{ ...original.tabs[0], closed: true }] }
  const renamed = { active: 'a', tabs: [{ ...original.tabs[0], title: '清单' }] }
  const folded = mergeDrafts(original, closed, renamed)
  assert.equal(folded.active, '')
  assert.equal(folded.tabs[0].closed, true)
  assert.equal(folded.tabs[0].title, '清单')
  const deleted = { active: '', tabs: [] }
  assert.deepEqual(mergeDrafts(original, deleted, original), deleted)
  assert.equal(mergeDrafts(original, deleted, renamed).tabs[0].title, '清单')
  const alternative = { active: 'a', tabs: [{ ...original.tabs[0], title: '分析' }] }
  const both = mergeDrafts(original, renamed, alternative)
  assert.equal(both.tabs.length, 2)
  assert.equal(new Set(both.tabs.map(t => t.id)).size, 2)
} finally {
  await server.close()
}
