// JSON fixtures shared by the browser acceptance harness and the static demo.
export const panelBootstrap = {
  '/api/account/appearance': { version: '0', media: {} },
  '/api/settings/watermark': { value: { enabled: false } },
  '/api/hosts/1/ssh-connections': { enabled: false, connections: [] },
}

export function encodeSSE(event) {
  return `data: ${JSON.stringify(event)}\n\n`
}
