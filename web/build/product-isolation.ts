import { readFileSync, readdirSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { normalizePath, type Plugin } from 'vite'

const excludedRoots = ['../demo/', '../fixtures/'].map(path =>
  normalizePath(fileURLToPath(new URL(path, import.meta.url))),
)

// Cover files copied from public/ as well as code rendered by Rollup.
const demoMarkers = /data-opscairn-demo|opscairn-demo\.language|monitor-demo-actions|sales-report-worker|connect-src (?:'|&#39;)none(?:'|&#39;)|\bdemo\s*:\s*['"]unavailable/

export function productBuildIsolation(): Plugin {
  return {
    name: 'opscairn-product-build-isolation',
    apply: 'build',
    generateBundle(_options, bundle) {
      const sources = new Set(this.getModuleIds())
      for (const output of Object.values(bundle)) {
        if (output.type === 'chunk') Object.keys(output.modules).forEach(id => sources.add(id))
      }
      const forbidden = [...sources].filter(id =>
        excludedRoots.some(root => normalizePath(id).replace(/^\0/, '').startsWith(root)),
      )
      if (forbidden.length) this.error(`Product build includes Demo or test fixtures:\n${forbidden.join('\n')}`)
    },
    writeBundle({ dir }) {
      if (!dir) return
      for (const entry of readdirSync(dir, { recursive: true, withFileTypes: true })) {
        if (!entry.isFile()) continue
        const path = join(entry.parentPath, entry.name)
        const name = normalizePath(relative(dir, path))
        if (/(^|\/)dist-demo(\/|$)|(^|\/)Demo(Toolbar|Prompts|MonitoringActions)[.-]/.test(name) ||
          (/\.(?:html|[cm]?js|css)$|(?:^|\/)_headers$/.test(name) && demoMarkers.test(readFileSync(path, 'utf8')))) {
          this.error(`Product output includes Demo content: ${name}`)
        }
      }
    },
  }
}
