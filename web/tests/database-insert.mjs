import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { serializeInsertSQL } = await server.ssrLoadModule('/src/utils/insertSQL.ts')
  function result(type, values) {
    return {
      columns: ['alias'], rows: values.map((v) => [v]), truncated: false,
      insert_target: { schema: 'app', table: 'Records', columns: [{ name: 'source', type }] },
    }
  }
  const numeric = result('numeric', ['12345678901234567890.0001', '-0.5000', null])
  assert.equal(serializeInsertSQL('postgres', numeric),
    ['12345678901234567890.0001', '-0.5000', 'NULL'].map((v) => `INSERT INTO "app"."Records" ("source") VALUES (${v});\n`).join(''))
  const words = result('text', ["O'Brien", '00007', '', null, 'NULL', '目录\\路径', '第一行\n第二行'])
  words.insert_target.table = 'a"b'
  const sql = serializeInsertSQL('postgres', words)
  assert.ok(sql.includes('"a""b" ("source")'))
  for (const v of ["'O''Brien'", "'00007'", "''", 'NULL', "'NULL'", "E'目录\\\\路径'", "'第一行\n第二行'"]) {
    assert.ok(sql.includes(`VALUES (${v})`))
  }
  for (const engine of ['mysql', 'mariadb']) {
    const text = result('varchar', ["one\\two'"])
    text.insert_target.schema = 'x`y'
    assert.ok(serializeInsertSQL(engine, text).includes("`x``y`.`Records` (`source`) VALUES (CONVERT(X'6f6e655c74776f27' USING utf8mb4))"))
    assert.ok(serializeInsertSQL(engine, result('blob', ['base64:AP4='])).includes("VALUES (X'00fe')"))
  }
  assert.ok(serializeInsertSQL('postgres', result('bytea', ['\\x00fe'])).includes("decode('00fe','hex')"))
  assert.ok(serializeInsertSQL('oracle', result('raw', ['base64:AP4='])).includes("HEXTORAW('00fe')"))
  assert.ok(serializeInsertSQL('oracle', result('date', ['2026-11-18 16:40:29'])).includes("TO_DATE('2026-11-18 16:40:29','YYYY-MM-DD HH24:MI:SS')"))
  assert.ok(serializeInsertSQL('postgres', result('bool', ['f'])).includes('VALUES (FALSE)'))
  for (const item of [
    result('numeric', ['1; SELECT 2']), result('bool', ['maybe']), result('numeric', []),
    result('unknown_custom_type', ['x']), { ...words, insert_target: undefined },
    { ...words, truncated: true }, { ...numeric, rows: [[]] }, { ...words, error_message: 'unavailable' },
  ]) assert.equal(serializeInsertSQL('postgres', item), undefined)
  for (const [start, count, more] of [[1, 100, true], [101, 55, false]]) {
    const rows = Array.from({ length: count }, (_, i) => String(start + i))
    const page = { ...result('integer', rows), paged: true, can_fetch_more: more, returning: true, reread_available: true }
    const lines = serializeInsertSQL('postgres', page).trimEnd().split('\n')
    assert.equal(lines.length, count)
    assert.ok(lines[0].endsWith(`VALUES (${start});`))
    assert.ok(lines[count - 1].endsWith(`VALUES (${start + count - 1});`))
  }
  console.log('INSERT export checks passed')
} finally {
  await server.close()
}
