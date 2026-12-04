import { execFileSync } from 'node:child_process'
import { createRequire } from 'node:module'
import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Plugin } from 'vite'

const web = fileURLToPath(new URL('../', import.meta.url))
const require = createRequire(join(web, 'package.json'))
const localNotices = [
  'src/vendor/guacamole/NOTICE', 'src/vendor/guacamole/LICENSE',
  'src/assets/fonts/README.md', 'src/assets/fonts/LICENSE.md',
  'src/assets/fonts/NerdFonts-LICENSE.txt', 'src/assets/fonts/NerdFonts-Glyphs.txt',
  'src/assets/fonts/FiraCode-LICENSE.txt', 'src/assets/fonts/JetBrainsMono-OFL.txt',
  'src/assets/icons/hosts/README.md', 'src/assets/icons/hosts/LICENSE', 'src/assets/icons/hosts/LICENSE-lobe-icons',
  'src/assets/icons/databases/README.md', 'src/assets/icons/keyline/README.md', 'src/assets/icons/keyline/LICENSE',
  'src/assets/brand/opscairn-b/FONT-LICENSE.txt',
]

// The main bundle and the editor workers may import different packages.
export function collectLicensePackages(packages: Set<string>): Plugin {
  return {
    name: 'opscairn-bundled-packages',
    apply: 'build',
    generateBundle(_, bundle) {
      for (const output of Object.values(bundle)) {
        const files = output.type === 'chunk' ? Object.keys(output.modules) : output.originalFileNames
        for (const file of files) {
          const id = file.replace(/^\0/, '').split('?')[0].replaceAll('\\', '/')
          const split = id.lastIndexOf('/node_modules/')
          if (split < 0) continue
          const prefix = id.slice(0, split + '/node_modules/'.length)
          const parts = id.slice(prefix.length).split('/')
          const name = parts[0].startsWith('@') ? parts.slice(0, 2).join('/') : parts[0]
          const root = prefix + name
          if (existsSync(join(root, 'package.json'))) packages.add(root)
        }
      }
    },
  }
}

export function webLicenses(packages: Set<string>): Plugin {
  return {
    name: 'opscairn-web-licenses',
    apply: 'build',
    enforce: 'post',
    generateBundle() {
      // Vite injects small runtime helpers under virtual module IDs.
      packages.add(dirname(require.resolve('vite/package.json')))
      // Entry packages may re-export their entire implementation from another package.
      const manifest = JSON.parse(readFileSync(join(web, 'package.json'), 'utf8'))
      for (const name of Object.keys(manifest.dependencies)) packages.add(join(web, 'node_modules', name))
      const notices = new Map<string, string>()
      for (const root of packages) {
        const pkg = JSON.parse(readFileSync(join(root, 'package.json'), 'utf8'))
        const name = `${pkg.name}@${pkg.version}`
        const files = readdirSync(root, { withFileTypes: true })
          .filter(entry => entry.isFile() && /^(licen[cs]e|copying|notice|third[-_. ]?party)/i.test(entry.name))
          .map(entry => entry.name).sort()
        if (files.length === 0) throw new Error(`Missing license text for ${name}`)
        notices.set(name, files.map(file => `${file}\n\n${readFileSync(join(root, file), 'utf8')}`).join('\n\n'))
      }
      const section = (name: string, text: string) => `===== ${name} =====\n\n${text.trim()}\n`
      const text = [...notices.keys()].sort().map(name => section(name, notices.get(name)!))
      for (const file of localNotices) text.push(section(file, readFileSync(join(web, file), 'utf8')))
      this.emitFile({ type: 'asset', fileName: 'licenses/NOTICES.txt', source: text.join('\n') })
      this.emitFile({ type: 'asset', fileName: 'licenses/LICENSE.txt', source: readFileSync(join(web, '../LICENSE')) })

      const novnc = join(web, 'node_modules/@novnc/novnc')
      const archive = execFileSync('tar', ['-czf', '-', 'AUTHORS', 'LICENSE.txt', 'README.md', 'package.json', 'core', 'docs', 'vendor'], { cwd: novnc })
      this.emitFile({ type: 'asset', fileName: 'licenses/noVNC-source.tar.gz', source: archive })
      this.emitFile({ type: 'asset', fileName: 'licenses/index.html', source: `<!doctype html>
<html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OpsCairn Web 第三方许可</title>
<h1>OpsCairn Web 第三方许可</h1>
<p><a href="LICENSE.txt">OpsCairn 的 MIT 许可证</a></p>
<p><a href="NOTICES.txt">前端依赖、字体和图标的版权、来源及许可证全文</a></p>
<p>本产品包含 Apache Software Foundation 开发的 Apache Guacamole 1.6.0。OpsCairn 在合并的 JavaScript 源码末尾添加了模块导出。</p>
<p>本产品包含按 Mozilla Public License 2.0 分发的 noVNC。<a href="noVNC-source.tar.gz" download>下载本次构建使用的完整 noVNC 包源码</a>，含本项目修改的鼠标捕获与 WebCodecs 探测、原始作者名单及许可证。</p></html>\n` })
    },
  }
}
