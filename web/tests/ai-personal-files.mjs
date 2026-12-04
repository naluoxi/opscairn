import assert from 'node:assert/strict'
import { createSSRApp } from 'vue'
import { ID_INJECTION_KEY, ZINDEX_INJECTION_KEY } from 'element-plus'
import { renderToString } from 'vue/server-renderer'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { default: Approval } = await server.ssrLoadModule('/src/components/AIExecutionApproval.vue')
  const { turnApprovals } = await server.ssrLoadModule('/src/ai/approval.ts')
  const base = {
    id: '1', tool_id: '2', mode: 'request', status: 'prepared', target: '归档机',
  }
  function render(operation) {
    const app = createSSRApp(Approval, { operation, busy: false })
    app.provide(ID_INJECTION_KEY, { prefix: 1, current: 0 })
    app.provide(ZINDEX_INJECTION_KEY, { current: 0 })
    return renderToString(app)
  }
  for (const [direction, sourceHost, prompts] of [
    ['asset_to_space', undefined, 0],
    ['space_to_asset', undefined, 0],
    ['space_to_asset', '7', 0],
    ['space_to_asset', '8', 1],
  ]) {
    const copy = {
      ...base, action: 'personal_copy_file', decision: prompts ? 'pending' : 'allowed',
      mandatory: Boolean(prompts), request: {
        host_id: '7', personal_source: { origin_host: sourceHost },
        personal_copy: { direction, space_path: '/sample.txt', asset_path: '/srv/sample.txt', agent_id: 'fixture' },
      },
    }
    const card = await render(copy)
    assert.equal((card.match(/核对复制/g) || []).length, prompts)
    assert.equal(turnApprovals({ tools: [{ id: base.tool_id }] }, [copy]).active.length, prompts)
  }
} finally {
  await server.close()
}
