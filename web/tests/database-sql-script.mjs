import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { appendSQLPlanStep, useDatabaseSQLScript } = await server.ssrLoadModule('/src/databaseSQLScript.ts')
  const postgres = { kind: 'sql', sql: '\nSELECT 1 -- comment;\n' }
  const next = { kind: 'sql', sql: '\nSELECT 2' }
  assert.equal(appendSQLPlanStep(postgres.sql, postgres, next), '\nSELECT 1 -- comment;\n;\n\nSELECT 2')
  const mysql = { kind: 'sql', sql: 'SELECT 1 -- comment;\n;', join_with_next: '\n' }
  assert.equal(appendSQLPlanStep(mysql.sql, mysql, next), 'SELECT 1 -- comment;\n;\n\nSELECT 2')
  for (const sql of ["SELECT ';'", 'SELECT $$literal;$$', 'SELECT 1 /* comment; */', 'SELECT 1 -- comment;\n']) {
    const step = { kind: 'sql', sql }
    assert.equal(appendSQLPlanStep(sql, step, next), sql + ';\n' + next.sql)
  }
  console.log('SQL plan joins preserve parser delimiters and semicolons inside comments and literals.')

  const { databaseApi } = await server.ssrLoadModule('/src/apis/databases.ts')
  const saved = JSON.stringify({
    id: 'batch', finished: '2026-11-22T00:00:00Z', entries: [{ index: 1, executionId: 'segment' }],
  })
  let reads = 0
  let displayed
  Object.defineProperty(globalThis, 'sessionStorage', { configurable: true, value: {
    getItem: () => saved,
    removeItem: () => assert.fail('A failed lookup must preserve the saved execution reference'),
  } })
  databaseApi.status = async id => {
    assert.equal(id, 'segment')
    if (++reads === 1) throw new Error('Connection lost')
    return { id, status: 'succeeded' }
  }
  databaseApi.confirm = () => assert.fail('Looking up an existing execution must never dispatch it')
  const script = useDatabaseSQLScript('fixture', 'db', { manual: { value: true } }, result => { displayed = result })
  assert.equal(await script.restore(), true)
  assert.equal(displayed.status, 'unknown')
  await script.refresh()
  assert.equal(displayed.status, 'succeeded')
  assert.equal(reads, 2)
  script.dispose()
  console.log('An unreachable SQL batch can be verified again by execution ID without redispatch.')
} finally {
  await server.close()
}
