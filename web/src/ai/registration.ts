import { tr, type MessageKey } from '@/i18n'
import type { RegistrationPreview } from '@/apis/ai'

export const registrationActions: Record<string, [MessageKey, string]> = {
  asset_create: ['ai.registration.host', 'server'],
  asset_add_ssh_connection: ['ai.registration.ssh', 'terminal'],
  credential_list: ['ai.registration.credentials', 'key'],
  credential_generate_ssh_key: ['ai.registration.generate', 'key'],
  credential_get_public_key: ['ai.registration.getPublicKey', 'key'],
  database_create_connection: ['ai.registration.database', 'database'],
  database_list_drivers: ['ai.registration.drivers', 'database'],
  database_install_driver: ['ai.registration.install', 'database'],
}

// Only display known fields, even when loading an old or malformed transcript.
export function registrationFields(input: RegistrationPreview) {
  const fields: { label: string; value: string }[] = []
  function add(label: string, value?: string) {
    if (typeof value === 'string' && value) fields.push({ label, value: value.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, '�') })
  }
  add(tr('ai.toolPresentation.name'), input.name)
  add(tr('settings.mcp.hosts'), input.host_id)
  add(tr('assets.hostsView.fenZu2'), input.group_id)
  if (typeof input.address === 'string' && input.address) {
    const host = input.address.includes(':') && !input.address.startsWith('[') ? '[' + input.address + ']' : input.address
    add(tr('assets.hostsView.address'), input.port ? `${host}:${input.port}` : host)
  }
  if (input.port) {
    const route = input.gateway
    add(tr('ai.toolPresentation.connectionFangShi'), route?.agent_host_id ? `Agent #${route.agent_host_id}`
      : route?.ssh_connection_id ? `SSH #${route.ssh_connection_id}` : tr('common.gatewaySelector.zhiLian'))
  }
  add(tr('ai.toolPresentation.database'), [input.engine, input.database].filter(Boolean).join(' · '))
  add('TLS', input.tls_mode)
  const driver = input.driver_id || input.jdbc_driver_id
  add(tr('database.databasesView.databaseQuDong'), driver === 'builtin' ? tr('database.databasesView.neiZhiQuDong') : driver)
  add(tr('ai.private.username'), input.username)
  if (input.credential_id) {
    add(tr('credentials.credentialsView.sshSiYao'), [input.credential_name, `#${input.credential_id}`].filter(Boolean).join(' · '))
  }
  add(tr('ai.toolPresentation.type'), input.algorithm)
  add(tr('assets.assetEditor.beiZhu'), input.description)
  return fields
}
