import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { workspacePanels } = await server.ssrLoadModule('/src/utils/workspacePanels.ts')
  const desktop = {
    viewportWidth: 1440, resourcesDocked: true, copilotOpen: true,
    remoteDesktop: false, preferredResources: 326, preferredCopilot: 520,
  }
  const layout = (overrides = {}) => workspacePanels({ ...desktop, ...overrides })
  const ordinary = layout()
  assert.deepEqual(ordinary.resources, { width: 326, min: 232, max: 480 })
  assert.deepEqual(ordinary.copilot, { width: 520, min: 320, max: 834 })
  assert.equal(ordinary.overlay, false)

  // Each handle must stop before it displaces the other panel or hides the editor.
  const schema = { kind: 'schema', preferred: 260 }
  const database = layout({ detail: schema })
  assert.equal(database.resources.max, 380)
  assert.equal(layout({ detail: schema, preferredResources: 380 }).copilot.width, 520)
  assert.equal(1440 - database.resources.width - 260 - database.copilot.max, 280)
  assert.equal(1440 - ordinary.resources.width - layout({ remoteDesktop: true }).copilot.max, 368)
  assert.deepEqual(database.detail, { width: 260, min: 208, max: 314 })
  assert.equal(layout({ detail: { ...schema, preferred: 314 } }).copilot.width, 520)
  const status = { kind: 'status', preferred: 370 }
  const terminal = layout({ detail: status, preferredResources: 260, preferredCopilot: 460 })
  assert.deepEqual(terminal.detail, { width: 370, min: 280, max: 440 })
  assert.equal(terminal.copilot.max, 530)
  assert.equal(terminal.resources.max, 330)
  assert.equal(layout({ detail: status, viewportWidth: 1100 }).overlay, true)
  const wideStatus = { ...status, preferred: 540 }
  const restored = layout({ detail: wideStatus, copilotOpen: false })
  const reduced = layout({ detail: wideStatus, copilotOpen: false, viewportWidth: 950 })
  assert.equal(reduced.detail.width, 344)
  assert.equal(reduced.resources.width, 326)
  assert.equal(restored.detail.width, 540)
  assert.deepEqual(layout({ detail: wideStatus, copilotOpen: false }), restored)

  const narrow = layout({ viewportWidth: 1100 })
  assert.equal(narrow.overlay, false)
  assert.equal(narrow.copilot.width, 494)
  assert.equal(narrow.resources.max, narrow.resources.width)
  assert.equal(layout({ viewportWidth: 1065 }).overlay, true)
  assert.equal(layout({ viewportWidth: 1066 }).overlay, false)
  assert.equal(layout({ viewportWidth: 1100, copilotOpen: false }).resources.max, 480)
  assert.deepEqual(layout(), ordinary)

  // A drawer takes no width out of the workspace. Overlay bounds still fit a phone.
  assert.equal(layout({ viewportWidth: 820, resourcesDocked: false }).overlay, false)
  const phone = layout({ viewportWidth: 390, resourcesDocked: false })
  assert.equal(phone.overlay, true)
  assert.deepEqual(phone.copilot, { width: 374, min: 320, max: 374 })
  assert.equal(layout({ viewportWidth: 280, resourcesDocked: false }).copilot.width, 280)
  assert.deepEqual(layout({ viewportWidth: 0 }).copilot, { width: 0, min: 0, max: 0 })
} finally {
  await server.close()
}
