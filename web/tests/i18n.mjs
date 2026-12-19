import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'
import { parse as parseHTML } from '@vue/compiler-dom'
import { parse } from 'vue/compiler-sfc'
import { createSSRTestServer } from './ssr-test-server.mjs'

const web = fileURLToPath(new URL('..', import.meta.url))
const src = join(web, 'src')
const han = /\p{Script=Han}/u
const pattern = /\{([A-Za-z_][A-Za-z0-9_]*)\}/g
const placeholders = text => [...new Set([...text.matchAll(pattern)].map(match => match[1]))].sort()
const keyPattern = /^[a-z][a-z-]*\.[a-z][A-Za-z0-9]*\.[a-z][A-Za-z0-9]*$/
const findings = []

// Persisted diagnostic prompts and backend audit context strings are wire data.
const legacy = new Map([
  ['src/ai/diagnosticPrompt.ts', [
    '`请对告警事件 ${eventID} 进行只读排障。先调用 alert_get_context 读取该事件及准确历史时间窗，保留绝对时间与时区，区分观察事实、推测及建议。我的显示时区是 ${timezone}。不自动执行修复。`',
    '/^请对告警事件 ([1-9]\\d{0,18}) .*?我的显示时区是 ([^。\\s]+)。/',
  ]],
  ['src/auditPresentation.ts', ['所属资产', '用户授权']],
])
const retained = new Map()
const sourcePrefix = 'const expression = ('

function files(root) {
  return readdirSync(root, { withFileTypes: true }).flatMap(entry => {
    const file = join(root, entry.name)
    if (entry.isDirectory()) return entry.name === 'vendor' ? [] : files(file)
    return [file]
  })
}

function script(file, text, expression = false) {
  return ts.createSourceFile(file, expression ? sourcePrefix + text + '\n)' : text,
    ts.ScriptTarget.Latest, true, ts.ScriptKind.TS)
}

function walk(node, visit) {
  visit(node)
  ts.forEachChild(node, child => walk(child, visit))
}

function report(file, reason) {
  findings.push(`${relative(web, file)}: ${reason}`)
}

function readCatalogue(locale) {
  const messages = new Map()
  for (const file of files(join(src, 'i18n', locale)).filter(file => file.endsWith('.ts'))) {
    const parsed = script(file, readFileSync(file, 'utf8'))
    const definition = parsed.statements.find(ts.isExportAssignment)
    assert.ok(definition, `Missing default catalogue in ${file}`)
    const object = ts.isAsExpression(definition.expression) ? definition.expression.expression : definition.expression
    assert.ok(ts.isObjectLiteralExpression(object), `Expected default message object in ${file}`)
    for (const entry of object.properties) {
      if (ts.isSpreadAssignment(entry) && file.endsWith('/index.ts')) continue
      assert.ok(ts.isPropertyAssignment(entry) && ts.isStringLiteral(entry.name)
        && ts.isStringLiteral(entry.initializer), `Expected static key and message in ${file}`)
      const { name: { text: key }, initializer: { text } } = entry
      assert.match(key, keyPattern)
      assert.ok(text.trim(), `Empty translation ${key}`)
      assert.ok(!messages.has(key), `Duplicate ${locale} key ${key}`)
      assert.ok(!/\{\s*\d+\s*\}/.test(text), `Numbered placeholder in ${key}`)
      if (locale === 'zh-CN') assert.ok(key.startsWith(file.split('/').at(-1).replace(/\.ts$/, '') + '.'))
      messages.set(key, text)
    }
  }
  return messages
}

const chinese = readCatalogue('zh-CN')
const locales = ['en-US', 'zh-TW', 'ja-JP', 'ko-KR', 'es-ES', 'pt-BR', 'fr-FR', 'de-DE']
const pickerAutonym = 'common.languagePicker.simplifiedChinese'
const totals = new Map([['zh-CN', chinese.size]])
for (const locale of locales) {
  const catalogue = readCatalogue(locale)
  totals.set(locale, catalogue.size)
  const expected = [...chinese.keys()].filter(key => locale !== 'en-US' || key !== pickerAutonym)
  assert.deepEqual([...catalogue.keys()].sort(), expected.sort(), `${locale} catalogue coverage`)
  for (const [key, text] of catalogue) {
    assert.deepEqual(placeholders(text), placeholders(chinese.get(key)), `${locale} placeholders differ for ${key}`)
    if (!['zh-TW', 'ja-JP'].includes(locale) && key !== pickerAutonym) {
      assert.doesNotMatch(text, han, `${locale} contains untranslated Han text for ${key}`)
    }
  }
  if (locale !== 'en-US') assert.equal(catalogue.get(pickerAutonym), chinese.get(pickerAutonym))
}

function untranslated(file, text) {
  if (!han.test(text)) return
  const name = relative(web, file)
  if (legacy.get(name)?.includes(text)) {
    const values = retained.get(name) ?? new Set()
    values.add(text)
    retained.set(name, values)
    return
  }
  report(file, `unmigrated literal ${JSON.stringify(text.trim().slice(0, 120))}`)
}

function checkScript(file, text, expression = false) {
  walk(script(file, text, expression), node => {
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) untranslated(file, node.text)
    if (node.kind === ts.SyntaxKind.RegularExpressionLiteral) untranslated(file, node.getText())
    if (ts.isTemplateExpression(node) &&
      [node.head.text, ...node.templateSpans.map(span => span.literal.text)].some(part => han.test(part))) {
      untranslated(file, node.getText())
    }
    if (!ts.isCallExpression(node) || !ts.isIdentifier(node.expression) || node.expression.text !== 'tr') return
    const [key, values] = node.arguments
    // Route titles and tool labels are compile-time MessageKey references.
    if (!key || !ts.isStringLiteral(key)) return
    const message = chinese.get(key.text)
    if (message === undefined) {
      report(file, `unknown message key ${key.text}`)
      return
    }
    const expected = placeholders(message)
    const actual = []
    if (values) {
      if (!ts.isObjectLiteralExpression(values)) {
        report(file, `expected named values for ${key.text}`)
        return
      }
      for (const property of values.properties) {
        if (ts.isPropertyAssignment(property) || ts.isShorthandPropertyAssignment(property)) {
          const name = property.name
          if (ts.isIdentifier(name) || ts.isStringLiteral(name)) actual.push(name.text)
          else report(file, `non-static placeholder for ${key.text}`)
        } else report(file, `non-static placeholder for ${key.text}`)
      }
    }
    if (expected.join() !== actual.sort().join()) {
      report(file, `${key.text} expects {${expected}}, received {${actual}}`)
    }
  })
}

function checkCss(file, text) {
  const source = text.replace(/\/\*[\s\S]*?\*\//g, '')
  for (const line of source.split('\n')) untranslated(file, line)
}

function checkTemplate(file, node) {
  if (node.type === 2) untranslated(file, node.content)
  if (node.type === 5) checkScript(file, node.content.content, true)
  for (const prop of node.props ?? []) {
    if (prop.type === 6 && prop.value) untranslated(file, prop.value.content)
    if (prop.type === 7 && prop.exp) {
      const expression = prop.name === 'for'
        ? prop.exp.content.replace(/^[\s\S]*?\s+(?:in|of)\s+/, '')
        : prop.exp.content
      checkScript(file, expression, true)
    }
  }
  for (const child of Array.isArray(node.children) ? node.children : []) checkTemplate(file, child)
}

for (const file of [...files(src), join(web, 'index.html')]) {
  if (!/\.(vue|[cm]?[jt]s|css|html)$/.test(file) || file.includes('/i18n/')) continue
  const source = readFileSync(file, 'utf8')
  if (file.endsWith('.vue')) {
    const { descriptor, errors } = parse(source, { filename: file })
    for (const error of errors) report(file, String(error))
    for (const block of [descriptor.script, descriptor.scriptSetup]) {
      if (block) checkScript(file, block.content)
    }
    if (descriptor.template?.ast) checkTemplate(file, descriptor.template.ast)
    for (const style of descriptor.styles) checkCss(file, style.content)
  } else if (file.endsWith('.css')) checkCss(file, source)
  else if (file.endsWith('.html')) checkTemplate(file, parseHTML(source, { comments: false }))
  else checkScript(file, source)
}
for (const [file, allowed] of legacy) {
  assert.deepEqual([...retained.get(file) ?? []].sort(), [...allowed].sort(), `Stale i18n exception in ${file}`)
}

assert.equal(findings.length, 0, findings.join('\n'))

const server = await createSSRTestServer()
try {
  const { applyAccountLocale, languageOptions, locale, punctuation, tr } = await server.ssrLoadModule('/src/i18n/index.ts')
  const { formatSmartValue, smartHealth, smartIdentity, smartSelfTest } = await server.ssrLoadModule('/src/utils/smartValue.ts')
  assert.deepEqual(languageOptions.map(item => item.value), ['zh-CN', ...locales])
  assert.equal(locale.value, 'zh-CN')
  for (const value of ['zh-CN', ...locales]) {
    applyAccountLocale(value)
    assert.equal(locale.value, value)
    assert.equal(tr(pickerAutonym), chinese.get(pickerAutonym))
    const { list, comma, colon, semicolon, withParentheses } = punctuation.value
    assert.deepEqual([list, comma, colon, semicolon, withParentheses('A', 'B')], ['zh-CN', 'zh-TW'].includes(value)
      ? ['、', '，', '：', '；', 'A（B）']
      : [', ', ', ', ': ', '; ', 'A (B)'], value)
    assert.equal(smartHealth('unknown'), '')
    assert.equal(smartHealth('critical'), tr('monitoring.diskHealth.yiChang'))
    assert.equal(smartSelfTest(undefined), '')
    assert.equal(smartSelfTest('failed'), tr('monitoring.smartHistory.failed'))
    assert.equal(smartIdentity('/dev/sda', 'unknown', ''), '/dev/sda')
    assert.equal(smartIdentity(undefined, 'NVMe', 'S1'), 'NVMe · S1')
    const count = { value: '9007199254740993', unit: 'count' }
    const withUnit = count.value + ' ' + tr('monitoring.smartValue.ci')
    assert.equal(formatSmartValue(count, 'error_log_entries'), value === 'en-US' ? count.value : withUnit)
    assert.equal(formatSmartValue(count, 'power_cycles'), withUnit)
    assert.equal(formatSmartValue(undefined, 'error_log_entries'), '—')
    assert.equal(formatSmartValue({ value: '95', unit: '%' }, 'remaining_life'), '95 %')
  }
  applyAccountLocale('en')
  assert.equal(locale.value, 'zh-CN')
} finally {
  await server.close()
}
console.log([...totals].map(([locale, count]) => `${locale}: ${count}`).join(', '))
console.log('Catalogue, named placeholders and source coverage passed.')
