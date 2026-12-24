import type { SSHCertificateConfig, SSHServerConfig, SSHTarget, SSHTargets } from '@/apis/sshGateway'

export function sshChannelLabel(target: SSHTarget) {
  const identity = target.transport === 'agent' ? 'Agent' : ['SSH', target.connection_name, target.remote_user].filter(Boolean).join(' · ')
  return `#${target.host_number}/${target.connection_number} · ${target.host_name} · ${identity}`
}

function integer(value: number, max: number) {
  return Number.isInteger(value) && value >= 1 && value <= max
}

function parseIP(host: string) {
  if (/^(?:\d{1,3}\.){3}\d{1,3}$/.test(host)) {
    if (host.split('.').every(part => String(Number(part)) === part && Number(part) <= 255)) return host
    return
  }
  if (!host.includes(':') || !/^[a-f\d:.]+$/i.test(host)) return
  try {
    return new URL(`http://[${host}]/`).hostname.slice(1, -1)
  } catch { return }
}

const mappedIPv4 = /^::ffff:([a-f\d]{1,4}):([a-f\d]{1,4})$/

function serverIP(host: string, listen = false) {
  const ip = parseIP(host)
  if (!ip || mappedIPv4.test(ip)) return false
  if (listen && (ip === '0.0.0.0' || ip === '::')) return true
  return !!forwardAddress(ip)
}

function publicHost(host: string) {
  if (serverIP(host)) return true
  if (host.length > 253 || /^[\d.]+$/.test(host)) return false
  return host.replace(/\.$/, '').split('.').every(label => /^[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?$/i.test(label))
}

// Never include the status, public key, or other response-only fields in a write.
export function serverConfig(value: SSHServerConfig): SSHServerConfig {
  return {
    enabled: value.enabled, listen_ip: value.listen_ip.trim(), listen_port: value.listen_port,
    public_host: value.public_host.trim(), public_port: value.public_port, public_key_auth: value.public_key_auth,
    keyboard_interactive: value.keyboard_interactive,
    allow_external_listen: value.allow_external_listen,
    idle_minutes: value.idle_minutes, max_connections_per_user: value.max_connections_per_user, version: value.version,
  }
}

export function serverConfigError(config: SSHServerConfig) {
  if (!serverIP(config.listen_ip, true) || !integer(config.listen_port, 65535)) return 'settings.sshGateway.invalidListen'
  if (((config.enabled || config.public_host) && !publicHost(config.public_host)) || !integer(config.public_port, 65535)) {
    return 'settings.sshGateway.invalidHost'
  }
  if (!config.public_key_auth && !config.keyboard_interactive) return 'settings.sshGateway.invalidAuth'
  if (!integer(config.idle_minutes, 1440) || !integer(config.max_connections_per_user, 100)) return 'settings.sshGateway.invalidLimits'
}

export function certificateConfig(value: SSHCertificateConfig): SSHCertificateConfig {
  const { enabled, default_minutes, max_minutes, version } = value
  return { enabled, default_minutes, max_minutes, version }
}

export function certificateConfigError(config: SSHCertificateConfig) {
  if (!integer(config.max_minutes, 1440) || !integer(config.default_minutes, config.max_minutes)) {
    return 'settings.sshGateway.invalidLifetime'
  }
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
  const base = `ssh -o ControlPath=none -p ${port}`
  const sftpHost = host.includes(':') ? `[${host}]` : host
  const sftp = `sftp -o ControlPath=none -P ${port} ${argument(login + '@' + sftpHost)}`
  return { login, config, base, destination, terminal: `${base} ${destination}`, sftp }
}

export type SSHForward = {
  address: string
  port: number
} & ({
  kind: 'local' | 'socks' | 'stdio' | 'jump'
  localPort: number
  username: string
} | {
  kind: 'reverse'
  listenAddress: string
  listenPort: number
})

export function forwardAddress(input: string) {
  const address = input.trim()
  if (address === 'localhost') return '127.0.0.1'
  let ip = parseIP(address)
  if (!ip) return
  if (ip.includes(':')) {
    // Check IPv4-mapped addresses against the same exclusions as their IPv4 form.
    const mapped = mappedIPv4.exec(ip)
    if (!mapped) {
      if (ip === '::' || /^(?:ff[\da-f]{2}|fe[89ab][\da-f]):/.test(ip)) return
      return ip
    }
    ip = mapped.slice(1).map(part => parseInt(part, 16)).flatMap(part => [part >> 8, part & 255]).join('.')
  }
  const first = Number(ip.split('.')[0])
  if (ip === '0.0.0.0' || ip === '255.255.255.255' || ip.startsWith('169.254.') || (first >= 224 && first < 240)) return
  return ip
}

export function hostPort(host: string, port: number) {
  return host.includes(':') ? `[${host}]:${port}` : `${host}:${port}`
}

// Square brackets in IPv6 arguments can be expanded by the user's shell.
function argument(value: string) {
  return value.includes('[') ? `"${value}"` : value
}

export function jumpUsername(value: string) {
  const name = value.trim()
  return /^[a-z\d_][a-z\d_.-]{0,63}$/i.test(name) ? name : ''
}

export function supportsReverse(target: SSHTarget) {
  const confirmed = target.transport === 'ssh' && (target.gateway_ports === 'no' || target.gateway_ports === 'clientspecified')
  return target.reverse_available && (target.transport === 'agent' || confirmed)
}

export function allowExternal(server: SSHTargets, target: SSHTarget) {
  return supportsReverse(target) && server.allow_external_listen && (target.transport === 'agent' || target.gateway_ports === 'clientspecified')
}

function listenAddress(input: string) {
  const ip = parseIP(input.trim())
  return ip === '0.0.0.0' || ip === '::' ? ip : forwardAddress(input)
}

export function isExternalListener(input: string) {
  const address = listenAddress(input)
  return !!address && address !== '::1' && !address.startsWith('127.')
}

export function sshForwardCommand(server: SSHTargets, target: SSHTarget, input: SSHForward) {
  const connection = sshConnection(server, target)
  if (!connection) return
  const { base, destination, login } = connection
  const tunnel = `${base} -N -o ExitOnForwardFailure=yes`
  if (input.kind === 'reverse') {
    if (!supportsReverse(target) || !integer(input.listenPort, 65535) || !integer(input.port, 65535)) return
    const listen = listenAddress(input.listenAddress)
    const local = forwardAddress(input.address)
    if (!listen || !local || (isExternalListener(listen) && !allowExternal(server, target))) return
    const binding = hostPort(listen, input.listenPort) + ':' + hostPort(local, input.port)
    return `${tunnel} -R ${argument(binding)} ${destination}`
  }
  if (!target.forward_available) return
  const { kind, localPort, port } = input
  const listen = `127.0.0.1:${localPort}`
  if ((kind === 'socks' || kind === 'local') && !integer(localPort, 65535)) return
  if (kind === 'socks') return `${tunnel} -D ${listen} ${destination}`
  const address = forwardAddress(input.address)
  if (!address || !integer(port, 65535)) return
  const endpoint = hostPort(address, port)
  if (kind === 'local') return `${tunnel} -L ${argument(listen + ':' + endpoint)} ${destination}`
  if (kind === 'stdio') return `${base} -W ${argument(endpoint)} ${destination}`
  const user = jumpUsername(input.username)
  if (kind !== 'jump' || !user) return
  const jump = `${login}@${hostPort(server.public_host, server.public_port)}`
  return `ssh -o ControlPath=none -J ${argument(jump)} -p ${port} ${user}@${address}`
}
