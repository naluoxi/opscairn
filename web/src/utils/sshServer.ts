import type { SSHServerConfig, SSHTarget, SSHTargets } from '@/apis/sshGateway'

function integer(value: number, max: number) {
  return Number.isInteger(value) && value >= 1 && value <= max
}

function ipAddress(host: string) {
  if (/^(?:\d{1,3}\.){3}\d{1,3}$/.test(host)) {
    return host.split('.').every(part => String(Number(part)) === part && Number(part) <= 255)
  }
  if (!host.includes(':') || !/^[a-f\d:.]+$/i.test(host)) return false
  try {
    new URL(`http://[${host}]/`)
    return true
  } catch { return false }
}

function publicHost(host: string) {
  if (ipAddress(host)) return true
  if (host.length > 253 || /^[\d.]+$/.test(host)) return false
  return host.replace(/\.$/, '').split('.').every(label => /^[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?$/i.test(label))
}

// Never include the status, public key, or other response-only fields in a write.
export function serverConfig(value: SSHServerConfig): SSHServerConfig {
  return {
    enabled: value.enabled, listen_ip: value.listen_ip.trim(), listen_port: value.listen_port,
    public_host: value.public_host.trim(), public_port: value.public_port, public_key_auth: value.public_key_auth,
    keyboard_interactive: value.keyboard_interactive, require_key_totp: value.require_key_totp,
    idle_minutes: value.idle_minutes, max_connections_per_user: value.max_connections_per_user, version: value.version,
  }
}

export function serverConfigError(config: SSHServerConfig) {
  if (!ipAddress(config.listen_ip) || !integer(config.listen_port, 65535)) return 'settings.sshGateway.invalidListen'
  if (((config.enabled || config.public_host) && !publicHost(config.public_host)) || !integer(config.public_port, 65535)) {
    return 'settings.sshGateway.invalidHost'
  }
  if (!config.public_key_auth && (!config.keyboard_interactive || config.require_key_totp)) return 'settings.sshGateway.invalidAuth'
  if (!integer(config.idle_minutes, 1440) || !integer(config.max_connections_per_user, 100)) return 'settings.sshGateway.invalidLimits'
}

// SSH accepts config directives and shell metacharacters. Only copy validated endpoint
// and login fields. Host and connection display names never belong in either snippet.
export function sshConnection(server: SSHTargets, target: SSHTarget) {
  const { public_host: host, public_port: port } = server
  const { login, host_number, connection_number } = target
  if (!server.enabled || !login || !publicHost(host) || !integer(port, 65535)) return
  if (!/^[a-z\d][a-z\d_.-]{1,63}\+\d{3,}\+\d{2,}$/i.test(login) || !login.endsWith(`+${host_number}+${connection_number}`)) return
  if (!/[1-9]/.test(host_number) || !/[1-9]/.test(connection_number)) return
  const destination = `${login}@${host}`
  const config = [
    `Host opscairn-${login}`, `    HostName ${host}`, `    Port ${port}`, `    User ${login}`, '    ControlPath none',
  ].join('\n')
  const terminal = `ssh -o ControlPath=none -p ${port} ${destination}`
  return { login, config, terminal }
}
