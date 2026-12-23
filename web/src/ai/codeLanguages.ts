// Keep import paths fixed. A Markdown language tag must never become a module path.
const languages = [
  ['Go', 'go golang', () => import('highlight.js/lib/languages/go')],
  ['Bash', 'bash sh zsh shell', () => import('highlight.js/lib/languages/bash')],
  ['Console', 'console shellsession', () => import('highlight.js/lib/languages/shell')],
  ['PowerShell', 'powershell ps1 pwsh', () => import('highlight.js/lib/languages/powershell')],
  ['Python', 'python py', () => import('highlight.js/lib/languages/python')],
  ['JavaScript', 'javascript js jsx', () => import('highlight.js/lib/languages/javascript')],
  ['TypeScript', 'typescript ts tsx', () => import('highlight.js/lib/languages/typescript')],
  ['SQL', 'sql mysql postgres postgresql', () => import('highlight.js/lib/languages/sql')],
  ['JSON', 'json jsonc', () => import('highlight.js/lib/languages/json')],
  ['YAML', 'yaml yml', () => import('highlight.js/lib/languages/yaml')],
  ['INI', 'ini toml', () => import('highlight.js/lib/languages/ini')],
  ['Dockerfile', 'dockerfile docker', () => import('highlight.js/lib/languages/dockerfile')],
  ['Nginx', 'nginx', () => import('highlight.js/lib/languages/nginx')],
  ['XML', 'xml html svg vue', () => import('highlight.js/lib/languages/xml')],
  ['CSS', 'css', () => import('highlight.js/lib/languages/css')],
  ['Java', 'java', () => import('highlight.js/lib/languages/java')],
  ['C', 'c', () => import('highlight.js/lib/languages/c')],
  ['C++', 'cpp c++', () => import('highlight.js/lib/languages/cpp')],
  ['C#', 'csharp cs c#', () => import('highlight.js/lib/languages/csharp')],
  ['Rust', 'rust rs', () => import('highlight.js/lib/languages/rust')],
  ['PHP', 'php', () => import('highlight.js/lib/languages/php')],
  ['Ruby', 'ruby rb', () => import('highlight.js/lib/languages/ruby')],
  ['Markdown', 'markdown md', () => import('highlight.js/lib/languages/markdown')],
  ['Diff', 'diff patch', () => import('highlight.js/lib/languages/diff')],
] as const

const byTag = new Map<string, typeof languages[number]>()
for (const entry of languages) {
  for (const tag of entry[1].split(' ')) byTag.set(tag, entry)
}

// Several tags share a grammar but have distinct names in the toolbar.
const names = new Map(Object.entries({
  sh: 'Shell', shell: 'Shell', zsh: 'Zsh', jsx: 'JSX', tsx: 'TSX', mysql: 'MySQL',
  postgres: 'PostgreSQL', postgresql: 'PostgreSQL', jsonc: 'JSONC', toml: 'TOML',
  html: 'HTML', svg: 'SVG', vue: 'Vue',
}))

export function codeLabel(tag: string) {
  const key = tag.toLowerCase()
  if (!key || ['text', 'txt', 'plaintext', 'plain'].includes(key)) return ''
  return names.get(key) ?? byTag.get(key)?.[0] ?? tag
}

export async function highlightCode(tag: string, text: string) {
  const entry = byTag.get(tag.toLowerCase())
  if (!entry || !text || text.length > 65536) return
  const [{ default: hljs }, grammar] = await Promise.all([import('highlight.js/lib/core'), entry[2]()])
  const language = entry[1].split(' ')[0]!
  if (!hljs.getLanguage(language)) hljs.registerLanguage(language, grammar.default)
  return hljs.highlight(text, { language, ignoreIllegals: true }).value
}
