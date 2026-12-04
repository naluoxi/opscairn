import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { completeSQL } = await server.ssrLoadModule('/src/sqlCompletion.ts')
  const catalog = {
    schemas: ['public', 'audit', '销售'],
    tables: [
      { schema: 'public', name: 'users' }, { schema: 'audit', name: 'users' },
      { schema: 'public', name: 'orders' }, { schema: '销售', name: 'Products' },
    ],
  }
  const fields = { 'public.users': ['id', 'display_name'], 'audit.users': ['id', 'audit_note'], 'public.orders': ['id', 'total'], '销售.Products': ['编号', '列"名'] }
  let reads = []
  async function suggest(input, cancelled) {
    reads = []
    const offset = input.indexOf('§')
    return completeSQL(input.replace('§', ''), offset, catalog, async (table) => {
      const key = `${table.schema}.${table.name}`
      reads.push(key)
      return fields[key].map((name) => ({ name, type: 'text' }))
    }, cancelled)
  }
  let result = await suggest('SELECT * FROM §')
  assert.deepEqual(result.suggestions.filter((s) => s.kind === 'table').map((s) => s.label), ['public.users', 'audit.users', 'public.orders', '销售.Products'])
  assert.deepEqual(reads, [], 'No eager column scan')
  for (const [prefix, expected] of [['sel', 'select'], ['SEL', 'SELECT'], ['SeL', 'SeLect']]) {
    result = await suggest(prefix + '§')
    assert.equal(result.suggestions.find((s) => s.kind === 'keyword' && s.label === 'SELECT').insertText, expected)
  }
  assert.deepEqual((await suggest('SELECT * FROM public.users alias§')).suggestions, [])
  assert.deepEqual(reads, [], 'Defining an alias must not load columns')
  result = await suggest('SELECT * FROM public.§')
  assert.deepEqual(result.suggestions.map((s) => s.insertText), ['"users"', '"orders"'])
  result = await suggest('SELECT u.§ FROM public.users AS u JOIN audit.users a ON u.id=a.id')
  assert.deepEqual(result.suggestions.map((s) => s.label), ['id', 'display_name'])
  assert.deepEqual(reads, ['public.users'])
  result = await suggest('SELECT § FROM public.users u JOIN audit.users a ON u.id=a.id')
  assert.deepEqual(result.suggestions.filter((s) => s.label === 'id').map((s) => s.insertText), ['"u"."id"', '"a"."id"'])
  result = await suggest('SELECT u.§ FROM users u')
  assert.deepEqual(reads, [], 'Do not guess search_path for duplicate unqualified tables')
  assert.equal(result.suggestions.some((s) => s.kind === 'column'), false)
  result = await suggest('SELECT "商品".§ FROM "销售"."Products" AS "商品"')
  assert.deepEqual(result.suggestions.map((s) => s.insertText), ['"编号"', '"列""名"'])
  result = await suggest('SELECT o.to§tal FROM public.orders o')
  assert.equal('SELECT o.total FROM public.orders o'.slice(result.start, result.end), 'total')
  result = await suggest('SELECT u.§ FROM public.users u; SELECT u.id FROM audit.users u;')
  assert.deepEqual(reads, ['public.users'], 'Another statement cannot contribute aliases')
  result = await suggest('SELECT x.§ FROM public.orders x -- FROM audit.users x')
  assert.deepEqual(reads, ['public.orders'])
  for (const input of ["SELECT 'FROM public.users §'", 'SELECT $$ FROM public.users §$$', 'SELECT 1 -- FROM public.users §', 'SELECT /* outer /* nested */ § */ 1']) {
    assert.deepEqual((await suggest(input)).suggestions, [])
    assert.deepEqual(reads, [])
  }
  result = await suggest('WITH u AS (SELECT * FROM audit.users) SELECT u.§ FROM u')
  assert.equal(result.suggestions.some((s) => s.kind === 'column'), false)
  assert.deepEqual((await suggest('SELECT u.§ FROM public.users u', () => true)).suggestions, [])
  assert.deepEqual(reads, [])
  await assert.rejects(completeSQL('SELECT u. FROM public.users u', 9, catalog, () => Promise.reject(new Error('denied'))), /denied/)
  for (const engine of ['mysql', 'mariadb']) {
    const mysqlCatalog = { engine, schemas: ['Mixed'], tables: [{ schema: 'Mixed', name: 'Users' }] }
    const source = 'SELECT u. FROM `Mixed`.`Users` u'
    const result = await completeSQL(source, source.indexOf('u.') + 2, mysqlCatalog,
      async () => [{ name: 'a`b', type: 'text' }])
    assert.deepEqual(result.suggestions.map((item) => item.insertText), ['`a``b`'])
    const comment = 'SELECT 1 # FROM Mixed.Users '
    assert.deepEqual((await completeSQL(comment, comment.length, mysqlCatalog, async () => [])).suggestions, [])
    const from = 'SELECT * FROM '
    const tables = await completeSQL(from, from.length, mysqlCatalog, async () => [])
    assert.ok(tables.suggestions.some((item) => item.insertText === '`Mixed`.`Users`'))
    assert.ok(!tables.suggestions.some((item) => item.label === 'ILIKE'))
  }
  const oracleCatalog = { engine: 'oracle', schemas: ['OPSC_TEST'], tables: [{ schema: 'OPSC_TEST', name: 'TRANSACTIONAL_TEST' }] }
  const oracleSource = 'SELECT t. FROM opsc_test.transactional_test t'
  const oracleSuggestions = await completeSQL(oracleSource, oracleSource.indexOf('t.') + 2, oracleCatalog,
    async () => [{ name: 'VALUE', type: 'VARCHAR2' }])
  assert.deepEqual(oracleSuggestions.suggestions.map((item) => item.insertText), ['"VALUE"'])
  for (const prefix of ["SELECT q'[not; ", "SELECT nq'{not' "]) {
    assert.deepEqual((await completeSQL(prefix, prefix.length, oracleCatalog, async () => [])).suggestions, [])
  }
  console.log('SQL completion checks passed: catalog, lazy columns, FROM/JOIN aliases, quoted names, statement boundaries, comments/strings, ambiguity, cancellation and errors.')
} finally {
  await server.close()
}
