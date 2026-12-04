import { createServer } from 'vite'

export function createSSRTestServer(options = {}) {
  return createServer({
    ...options,
    appType: 'custom',
    // These tests load modules in Node. Even in middleware mode Vite would
    // otherwise open a standalone WebSocket on port 24678.
    server: { middlewareMode: true, ws: false },
    optimizeDeps: { noDiscovery: true, include: [] },
  })
}
