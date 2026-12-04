import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const { hasCSVFormula, serializeCSV } = await server.ssrLoadModule('/src/utils/csv.ts')
  assert.equal(
    serializeCSV(['逗,号', '引"号', '换\r\n行'], [
      ['中😀文', 'a"b,c', 'one\r\ntwo\nthree'],
      [null, '', 'NULL'],
      ['9007199254740993', '000123', '2026-10-26 12:34:56.123456+08'],
    ]),
    '"逗,号","引""号","换\r\n行"\r\n'
      + '"中😀文","a""b,c","one\r\ntwo\nthree"\r\n'
      + ',"","NULL"\r\n'
      + '"9007199254740993","000123","2026-10-26 12:34:56.123456+08"\r\n',
  )
  assert.equal(serializeCSV(['empty result'], []), '"empty result"\r\n')
  assert.equal(serializeCSV(['formula'], [['=1+1']]), '"formula"\r\n"=1+1"\r\n')
  assert.equal(serializeCSV(['null row'], [[null]]), '"null row"\r\n\r\n')
  for (const value of ['=1+1', '+1', '-1', '@SUM(A1)', '  =1', '\ttext', '\rtext', '\ntext']) {
    assert.equal(hasCSVFormula([value], []), true)
    assert.equal(hasCSVFormula(['value'], [[value]]), true)
  }
  assert.equal(hasCSVFormula(['ordinary'], [[null], [''], ['a=b'], ['9007199254740993']]), false)
  console.log('CSV checks passed: quoted fields, Unicode, CR/LF, NULL vs empty text, exact string values and header-only results.')
} finally {
  await server.close()
}
