import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { proxyDraft, keepsPassword, proxyInput } = await server.ssrLoadModule('/src/utils/outboundProxy.ts')
  const saved = { type: 'http', address: 'fixture.invalid:8080', username: 'test', has_password: true }
  const draft = proxyDraft(saved)
  assert.equal(draft.password, '')
  assert.ok(keepsPassword(draft, saved))
  assert.equal(proxyInput(draft, saved).password, undefined)
  assert.equal(proxyInput({ ...draft, clearPassword: true }, saved).password, '')
  for (const edit of [{ address: 'other.invalid:8080' }, { type: 'socks5' }, { username: 'new' }]) {
    const moved = { ...draft, ...edit }
    assert.ok(!keepsPassword(moved, saved))
    assert.equal(proxyInput(moved, saved).password, '')
    moved.password = 'synthetic-replacement'
    assert.equal(proxyInput(moved, saved).password, moved.password)
  }
  assert.deepEqual(proxyInput({ ...draft, type: 'none', password: 'discarded' }, saved), { type: 'none' })
  assert.deepEqual(proxyInput(proxyDraft()), { type: 'none' })
} finally {
  await server.close()
}
