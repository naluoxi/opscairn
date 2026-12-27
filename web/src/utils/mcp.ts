import type { GrantAccess, MCPScope } from '@/apis/mcp'
import type { MessageKey } from '@/i18n'

export const scopeLabels: Record<MCPScope, MessageKey> = {
  monitor: 'settings.mcp.monitor',
  shell: 'settings.mcp.shell',
  'files.read': 'settings.mcp.filesRead',
  'files.write': 'settings.mcp.filesWrite',
  'database.read': 'settings.mcp.databaseRead',
  'database.write': 'settings.mcp.databaseWrite',
  memory: 'settings.mcp.memory',
  alerts: 'settings.mcp.alerts',
  'ssh.certificates': 'settings.mcp.sshCertificates',
  'assets.create': 'settings.mcp.assetsCreate',
  'database.create': 'settings.mcp.databaseCreate',
  'credentials.manage': 'settings.mcp.credentialsManage',
}

export function availableScopes(supported: MCPScope[]) {
  // File edits require a read snapshot.
  return (Object.keys(scopeLabels) as MCPScope[]).filter(scope =>
    supported.includes(scope) && (scope !== 'files.write' || supported.includes('files.read')),
  )
}

export function scopeTargets(scopes: MCPScope[]) {
  const requireHosts = scopes.some(scope =>
    ['monitor', 'shell', 'files.read', 'files.write', 'alerts', 'ssh.certificates'].includes(scope),
  )
  return {
    requireHosts,
    hosts: requireHosts || scopes.includes('memory') || scopes.includes('assets.create') || scopes.includes('database.create'),
    databases: scopes.some(scope => scope === 'database.read' || scope === 'database.write'),
  }
}

// Hidden selectors must never submit a stale wider grant.
export function consentAccess(input: GrantAccess): GrantAccess {
  const targets = scopeTargets(input.scopes)
  return {
    scopes: input.scopes,
    all_resources: (targets.hosts || targets.databases) && input.all_resources,
    host_ids: targets.hosts && !input.all_resources ? input.host_ids : [],
    database_ids: targets.databases && !input.all_resources ? input.database_ids : [],
  }
}

function isWebURL(url: URL) {
  return !url.username && !url.password && (url.protocol === 'https:' ||
    (url.protocol === 'http:' && ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname)))
}

export function mcpOrigin(input: string) {
  const value = input.trim()
  if (!/^https?:\/\/[^/?#\\@\s]+\/?$/i.test(value)) return ''
  try {
    const url = new URL(value)
    return isWebURL(url) ? url.origin : ''
  } catch {
    return ''
  }
}

export function callbackURL(value: string) {
  try {
    const url = new URL(value)
    if (isWebURL(url) && !url.hash) return url
  } catch {
    return undefined
  }
}

// Follow only a server-issued response to the callback the user just reviewed.
export function matchesCallback(registered: string, response: string) {
  const target = callbackURL(registered)
  const actual = callbackURL(response)
  return !!target && !!actual && target.origin === actual.origin && target.pathname === actual.pathname
}
