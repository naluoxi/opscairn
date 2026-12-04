import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { formatPermissions, parsePermissions, permissionSpecialLabels } = await server.ssrLoadModule('/src/filePermissions.ts')
  assert.equal(formatPermissions(0o644), '0644')
  assert.equal(parsePermissions('755', 0o644), 0o755)
  assert.equal(parsePermissions('0644', 0o755), 0o644)
  assert.equal(parsePermissions('600', 0o4755), 0o4600)
  assert.equal(parsePermissions('2640', 0o2755), 0o2640)
  assert.equal(parsePermissions('1777', 0o1755), 0o1777)
  assert.equal(parsePermissions('775', 0o7755), 0o7775)
  for (const input of ['0755', '2755']) assert.equal(parsePermissions(input, 0o4755), undefined, 'special bits cannot be changed')
  for (const input of ['', '99', '888', '-644', '06444', ' 644', '0644 ']) assert.equal(parsePermissions(input, 0o644), undefined)
  assert.deepEqual(permissionSpecialLabels(0o7755), ['setuid', 'setgid', 'sticky'])
  assert.deepEqual(permissionSpecialLabels(0o644), [])
  console.log('File permission checks passed: ordinary bits, octal values, special-bit preservation and invalid input.')
} finally {
  await server.close()
}
