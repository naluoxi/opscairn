import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { recordedSQLShortcut, shortcutKeybinding } = await server.ssrLoadModule('/src/sqlShortcut.ts')
  const keys = { CtrlCmd: 2048, WinCtrl: 256, Alt: 512, Shift: 1024, KeyA: 31 }
  const letterL = keys.KeyA + 11
  assert.equal(shortcutKeybinding('Ctrl+Alt+L', false, keys), keys.CtrlCmd | keys.Alt | letterL)
  assert.equal(shortcutKeybinding('Ctrl+Cmd+L', true, keys), keys.WinCtrl | keys.CtrlCmd | letterL)
  assert.equal(shortcutKeybinding('Ctrl+Alt+K', false, keys), keys.CtrlCmd | keys.Alt | (keys.KeyA + 10))
  assert.equal(shortcutKeybinding('Cmd+L', false, keys), 0)

  const keyEvent = (key, options) => ({ key, keyCode: 0, getModifierState: () => false, ...options })
  assert.equal(recordedSQLShortcut(keyEvent('l', { ctrlKey: true, altKey: true }), false), 'Ctrl+Alt+L')
  assert.equal(recordedSQLShortcut(keyEvent('l', { ctrlKey: true, metaKey: true }), true), 'Ctrl+Cmd+L')
  assert.equal(recordedSQLShortcut(keyEvent('¬', { keyCode: 76, ctrlKey: true, altKey: true }), true), 'Ctrl+Alt+L')
  assert.equal(recordedSQLShortcut(keyEvent('l', { ctrlKey: true, metaKey: true }), false), undefined)
  assert.equal(recordedSQLShortcut(keyEvent('l', { ctrlKey: true }), false), undefined)
  assert.equal(recordedSQLShortcut(keyEvent('L', { metaKey: true, shiftKey: true }), true), undefined)
  assert.equal(recordedSQLShortcut(keyEvent('l', { ctrlKey: true }), true), 'Ctrl+L')
  assert.equal(recordedSQLShortcut(keyEvent('q', { ctrlKey: true }), false), 'Ctrl+Q')
  assert.equal(recordedSQLShortcut(keyEvent('q', { ctrlKey: true, isComposing: true }), false), undefined)
  assert.equal(recordedSQLShortcut(keyEvent('q', { ctrlKey: true, altKey: true, getModifierState: (key) => key === 'AltGraph' }), false), 'Ctrl+Alt+Q')
  assert.equal(recordedSQLShortcut(keyEvent('q', { ctrlKey: true, getModifierState: (key) => key === 'OS' }), false), undefined)
  assert.equal(recordedSQLShortcut(keyEvent('q', { ctrlKey: true, getModifierState: (key) => key === 'OS' }), true), 'Ctrl+Cmd+Q')
  assert.equal(recordedSQLShortcut(keyEvent('Enter', { ctrlKey: true }), false), undefined)

  const { formatSQLText } = await server.ssrLoadModule('/src/sqlFormatting.ts')
  for (const [select, from, where] of [['SELECT', 'FROM', 'WHERE'], ['select', 'from', 'where'], ['SeLeCt', 'FrOm', 'WhErE']]) {
    const formatted = formatSQLText(`${select} id,name ${from} public.users ${where} id=1;`)
    assert.ok(formatted.startsWith(select + '\n'))
    assert.ok(formatted.includes('\n' + from + '\n'))
    assert.ok(formatted.includes('\n' + where + '\n'))
    assert.equal(formatSQLText(formatted), formatted)
  }
  const literals = ["'a  b,;中😀文'", "E'line\\nnext'", '$tag$SeLeCt ;\n  text$tag$', '"MiXeD Name"']
  const formatted = formatSQLText(`-- Keep MiXeD comment\nSeLeCt ${literals.join(',')} /* keep ; punctuation */;`)
  for (const literal of literals) assert.ok(formatted.includes(literal), literal)
  assert.ok(formatted.includes('-- Keep MiXeD comment'))
  assert.ok(formatted.includes('/* keep ; punctuation */'))
  for (const sql of [String.raw`SELECT 'C:\tmp\';`, String.raw`SELECT E'escaped\'quote';`])
    assert.ok(formatSQLText(sql).includes(sql.slice(7, -1)))
  assert.ok(formatSQLText('select a,b from t', { tabSize: 4, insertSpaces: false }).includes('\n\t'))
  for (const invalid of ["SELECT 'unterminated", 'SELECT (1', 'SELECT /* unclosed']) {
    assert.throws(() => formatSQLText(invalid))
  }
  for (const engine of ['mysql', 'mariadb']) {
    const literals = ["'a;中文'", String.raw`'escaped\'quote'`, '`a``b`', '"literal"']
    const source = `# retained comment\nSELECT ${literals.join(',')} FROM \`Mixed Case\`;`
    const output = formatSQLText(source, { tabSize: 2, insertSpaces: true }, engine)
    for (const literal of literals) assert.ok(output.includes(literal))
    assert.ok(output.includes('# retained comment'))
    assert.equal(formatSQLText(output, undefined, engine), output)
    assert.throws(() => formatSQLText('SELECT `unclosed', undefined, engine))
  }
  const oracleLiterals = ["q'[中文;保持]'", "nq'{单引号'和分号;}'", '"MiXeD Name"']
  const oracleSQL = `SELECT ${oracleLiterals.join(',')} FROM dual;`
  const oracleOutput = formatSQLText(oracleSQL, undefined, 'oracle')
  for (const literal of oracleLiterals) assert.ok(oracleOutput.includes(literal))
  assert.equal(formatSQLText(oracleOutput, undefined, 'oracle'), oracleOutput)
  console.log('SQL formatting checks passed: PostgreSQL, upper/lower/mixed keyword preservation, comments/literals, indentation, idempotence and rejected malformed input.')
} finally {
  await server.close()
}
