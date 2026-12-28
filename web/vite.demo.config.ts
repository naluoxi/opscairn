import { spawnSync } from 'node:child_process'
import { existsSync } from 'node:fs'
import { fileURLToPath, URL } from 'node:url'
import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vite'
import { collectLicensePackages, webLicenses } from './build/licenses'

const root = fileURLToPath(new URL('./demo', import.meta.url))
const licensePackages = new Set<string>()
const policy = [
  "default-src 'none'",
  "script-src 'self'",
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data: blob:",
  "font-src 'self' data:",
  "worker-src 'self' blob:",
  "connect-src 'none'",
  "base-uri 'none'",
  "form-action 'none'",
].join('; ')

function demoCommit() {
  const repo = new URL('../', import.meta.url)
  const head = existsSync(new URL('.git', repo))
    ? spawnSync('git', ['rev-parse', '--verify', 'HEAD'], { cwd: repo, encoding: 'utf8' }).stdout?.trim()
    : undefined
  const commit = head || process.env.CF_PAGES_COMMIT_SHA || process.env.SOURCE_REVISION || ''
  return /^[a-f0-9]{40}$/i.test(commit) ? commit.toLowerCase() : ''
}

function websiteOrigin() {
  const configured = process.env.OPSCAIRN_WEBSITE_URL
  if (!configured) return ''
  const url = new URL(configured)
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password ||
      url.pathname !== '/' || url.search || url.hash) {
    throw new Error('OPSCAIRN_WEBSITE_URL must be an HTTP(S) origin')
  }
  return url.origin
}

export default defineConfig({
  root,
  define: {
    'import.meta.env.OPSCAIRN_DEMO_COMMIT': JSON.stringify(demoCommit()),
    'import.meta.env.OPSCAIRN_WEBSITE_URL': JSON.stringify(websiteOrigin()),
    'import.meta.env.VITE_API_BASE_URL': JSON.stringify(''),
  },
  envPrefix: [],
  resolve: {
    alias: [
      { find: /^@\/consoleRuntime$/, replacement: fileURLToPath(new URL('./demo/runtime.ts', import.meta.url)) },
      { find: /^@\/utils\/transportAdapter$/, replacement: fileURLToPath(new URL('./demo/transport.ts', import.meta.url)) },
      { find: '@', replacement: fileURLToPath(new URL('./src', import.meta.url)) },
      { find: /^@xterm\/xterm$/, replacement: '@xterm/xterm/lib/xterm.js' },
    ],
  },
  build: { outDir: '../dist-demo', emptyOutDir: true },
  worker: { plugins: () => [collectLicensePackages(licensePackages)] },
  plugins: [
    vue(),
    collectLicensePackages(licensePackages),
    webLicenses(licensePackages),
    {
      name: 'opscairn-demo-csp',
      apply: 'build',
      transformIndexHtml() {
        return [{
          tag: 'meta',
          attrs: { 'http-equiv': 'Content-Security-Policy', content: policy },
          injectTo: 'head-prepend',
        }]
      },
      generateBundle() {
        this.emitFile({
          type: 'asset',
          fileName: '_headers',
          source: [
            '/*',
            `  Content-Security-Policy: ${policy}; frame-ancestors 'none'`,
            '  Referrer-Policy: no-referrer',
            '  X-Content-Type-Options: nosniff',
            '  Permissions-Policy: camera=(), microphone=(), geolocation=()',
            '  Cache-Control: public, max-age=0, must-revalidate',
            '',
            '/assets/*',
            '  ! Cache-Control',
            '  Cache-Control: public, max-age=31536000, immutable',
            '',
          ].join('\n'),
        })
      },
    },
  ],
})
