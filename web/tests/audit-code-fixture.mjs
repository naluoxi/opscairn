import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

export const auditLocales = ['zh-CN', 'en-US', 'zh-TW', 'ja-JP', 'ko-KR', 'es-ES', 'pt-BR', 'fr-FR', 'de-DE']

export async function auditLabelPack(locale) {
  return JSON.parse(await readFile(new URL(`../src/i18n/${locale}/audit-labels.json`, import.meta.url), 'utf8'))
}

// Check display coverage against the server's tool names, independently of
// the frontend dictionary. Keep legacy protocol names for historical events.
export async function auditToolCodes() {
  const read = path => readFile(new URL('../../controlplane/internal/' + path, import.meta.url), 'utf8')
  const catalog = await read('mcpserver/catalog.go')
  const permissions = catalog.match(/var permissions = map\[string\]\[\]string\{([\s\S]*?)\n\}/)[1]
  const names = new Set([...permissions.matchAll(/^\s*"(\w+)":/gm)].map(match => match[1]))
  for (const file of ['registration.go', 'web_catalog.go', 'execution_catalog.go']) {
    const source = await read('aitools/' + file)
    for (const match of source.matchAll(/(?:\w+Tool\s*=|Name:)\s*"(\w+)"/g)) names.add(match[1])
  }
  const aliases = new Map([
    ['get_execution_output', 'execution_get_output'],
    ['cancel_execution', 'execution_cancel'],
    ['list_assets_inventory', 'asset_list'],
    ['list_background_executions', 'execution_list'],
  ])
  const versions = await read('aitools/tool_names.go')
  for (const [, legacy, name] of versions.matchAll(/\{"(\w+)", "(\w+)"\}/g)) {
    aliases.set(legacy, name)
    names.add(name)
  }
  for (const legacy of aliases.keys()) names.delete(legacy)
  const workspace = await read('aitools/workspace.go')
  const tools = [...workspace.matchAll(/add\(\s*"(workspace_\w+)"/g)].map(match => match[1])
  assert.equal(new Set(tools).size, 8)
  for (const tool of tools) names.add(tool)
  const transfer = await read('aitools/asset_transfer.go')
  for (const match of transfer.matchAll(/makeTool\(\s*"(asset_\w+_file)"/g)) names.add(match[1])
  assert.equal(names.size, 57)
  assert.equal(aliases.size, 22)
  return { names, aliases }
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
