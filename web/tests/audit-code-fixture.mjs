import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

export const auditLocales = ['zh-CN', 'en-US', 'zh-TW', 'ja-JP', 'ko-KR', 'es-ES', 'pt-BR', 'fr-FR', 'de-DE']

export async function auditLabelPack(locale) {
  return JSON.parse(await readFile(new URL(`../src/i18n/${locale}/audit-labels.json`, import.meta.url), 'utf8'))
}

export async function auditCodeOptions() {
  const source = await readFile(new URL('../../controlplane/internal/auth/audit_options.go', import.meta.url), 'utf8')
  const readCodes = name => {
    const definition = source.match(new RegExp(`var ${name} = \\[\\]string\\{([\\s\\S]*?)\\n\\}`))
    assert.ok(definition, `missing backend audit catalogue ${name}`)
    const codes = [...definition[1].matchAll(/^\s*"([^"]+)",\s*$/gm)].map(([, value]) => ({ value }))
    assert.ok(codes.length)
    assert.equal(new Set(codes.map(({ value }) => value)).size, codes.length)
    return codes
  }
  return {
    sources: readCodes('auditSourceCodes'),
    actions: readCodes('auditActionCodes'),
    resource_types: readCodes('auditResourceCodes'),
  }
}
