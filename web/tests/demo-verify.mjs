import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { access, readFile } from 'node:fs/promises'
import { preview } from 'vite'

const output = new URL('../dist-demo/', import.meta.url)
const headers = await readFile(new URL('_headers', output), 'utf8')
assert.match(headers, /^\/\*\n {2}Content-Security-Policy: .*connect-src 'none'.*frame-ancestors 'none'/m)
assert.match(headers, /^ {2}Cache-Control: public, max-age=0, must-revalidate$/m)
assert.match(headers, /^\/assets\/\*\n {2}! Cache-Control\n {2}Cache-Control: public, max-age=31536000, immutable$/m)
for (const forbidden of ['404.html', '_worker.js', 'functions/']) {
  await assert.rejects(access(new URL(forbidden, output)), { code: 'ENOENT' })
}

const server = await preview({
  configFile: 'vite.demo.config.ts',
  preview: { host: '127.0.0.1', port: 0, proxy: {} },
  logLevel: 'error',
})

try {
  const origin = `http://127.0.0.1:${server.httpServer.address().port}`
  const businessRequests = []
  server.httpServer.on('request', request => {
    if (new URL(request.url, origin).pathname.startsWith('/api/')) businessRequests.push(request.url)
  })
  const entry = await readFile(new URL('index.html', output), 'utf8')
  for (const path of ['/dashboard', '/workspace/database/21', '/ai/new']) {
    const response = await fetch(origin + path)
    assert.equal(response.status, 200)
    assert.equal(await response.text(), entry)
  }
  const test = spawn(process.execPath, [
    '--test', '--test-concurrency=2', 'tests/demo-browser.mjs', 'tests/demo-ai-browser.mjs',
  ], {
    stdio: 'inherit',
    env: { ...process.env, OPSCAIRN_DEMO_URL: origin, OPSCAIRN_DEMO_SKIP_WEBSITE: '1' },
  })
  const [code] = await once(test, 'exit')
  assert.equal(code, 0, 'Demo static browser suites')
  assert.deepEqual(businessRequests, [], 'business HTTP reached the static server')
} finally {
  await new Promise((resolve, reject) => {
    server.httpServer.close(error => error ? reject(error) : resolve())
  })
}
