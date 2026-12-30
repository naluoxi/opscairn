import { tr } from '@/i18n'

import request from '@/utils/request'

export interface MemoryStats {
  total?: string
  used?: string
  used_percent?: number
  free?: string
  cached?: string
}

export interface DiskStats extends MemoryStats {
  mountpoint?: string
  filesystem?: string
}

export interface NetworkTotals {
  bytes_sent?: string
  bytes_recv?: string
  send_rate?: number
  recv_rate?: number
}

export interface NetworkStats extends NetworkTotals {
  name?: string
  addresses?: string[]
  packets_sent?: string
  packets_recv?: string
  loopback?: boolean
  role?: 'NETWORK_ROLE_UPLINK' | 'NETWORK_ROLE_LOGICAL' | 'NETWORK_ROLE_INTERNAL' | 'NETWORK_ROLE_UNKNOWN'
  master?: string
}

export interface HostDetails {
  system?: {
    hostname?: string
    os?: string
    platform?: string
    platform_version?: string
    kernel_version?: string
    architecture?: string
    virtualization_system?: string
    virtualization_role?: string
    cpu_model?: string
    logical_cpus?: number
    physical_cpus?: number
  }
  cpu_core_usage?: number[]
  memory?: MemoryStats
  swap?: MemoryStats
  disks?: DiskStats[]
  networks?: NetworkStats[]
  network_uplinks?: NetworkTotals
  load?: { load1?: number; load5?: number; load15?: number }
  connection_count?: number
  tcp_connection_count?: number
  udp_connection_count?: number
  process_count?: number
  unavailable?: string[]
}

export interface ChartPoint {
  bucket_start?: string
  bucket_end?: string
  maximum?: Record<string, number> | null
  at: string
  resolution: number
  break_before?: boolean
  values: Record<string, number>
  network_bytes?: { sent: string; received: string; complete: boolean; interval_start?: string }
  series_break_before?: Record<string, boolean>
}

export interface HistoryPoint extends ChartPoint {
  minimum: Record<string, number>
  maximum: Record<string, number>
  samples: Record<string, number>
}

export const monitoringApi = {
  history(host: string, start: Date, end: Date): Promise<{ points: HistoryPoint[] }> {
    return request({
      url: `/api/hosts/${host}/metrics`,
      params: { start: start.toISOString(), end: end.toISOString() },
    })
  },
}

function diskBytes(value: string | number | undefined): bigint | undefined {
  if (typeof value === 'string' && /^\d+$/.test(value)) return BigInt(value)
  if (typeof value === 'number' && Number.isSafeInteger(value) && value >= 0) return BigInt(value)
}

export function diskUsagePercent(disks: DiskStats[] = []): number | undefined {
  let total = 0n
  let used = 0n
  for (const disk of disks) {
    const size = diskBytes(disk.total)
    // Protobuf JSON omits the used field when the byte count is zero.
    const occupied = diskBytes(disk.used ?? '0')
    if (size === undefined || size === 0n || occupied === undefined || occupied > size) continue
    total += size
    used += occupied
  }
  if (total === 0n) return undefined
  return Number(used) / Number(total) * 100
}

export function bytes(value: string | number | undefined): string {
  if (value === undefined) return '—'
  let number = Number(value)
  if (!Number.isFinite(number)) return '—'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let unit = 0
  while (number >= 1024 && unit < units.length - 1) {
    number /= 1024
    unit++
  }
  return `${number.toFixed(unit ? 1 : 0)} ${units[unit]}`
}

export function percent(value: number | undefined): string {
  return value === undefined ? '—' : `${value.toFixed(1)}%`
}

export function isPrimaryNetwork(network: NetworkStats) {
  return network.role === 'NETWORK_ROLE_UPLINK' || network.role === 'NETWORK_ROLE_LOGICAL'
}

export function networkRoleLabel(network: NetworkStats) {
  const member = network.master ? tr('monitoring.monitoringView.chengYuan', { master: network.master }) : ''
  return [networkRole(network), member].filter(Boolean).join(' · ')
}

function networkRole(network: NetworkStats) {
  if (network.role === 'NETWORK_ROLE_UPLINK') return tr('monitoring.monitoring.jiRuShangLianZongLiang')
  if (network.role === 'NETWORK_ROLE_LOGICAL') return tr('monitoring.monitoring.luoJiJieKou')
  if (network.role === 'NETWORK_ROLE_INTERNAL' || network.loopback) return tr('monitoring.monitoring.neiBuJieKou')
  return ''
}
