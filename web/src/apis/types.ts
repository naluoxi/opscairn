import type { Locale } from '@/i18n'

import type { HostDetails } from './monitoring'

// API 契约类型：与后端 JSON 结构一一对应（snake_case）。
// 多页面共享的类型放这里；单一接口自用的类型可跟在 api 模块内。
//
// 约定（D045）：后端所有 64 位整数（雪花 ID、uptime 等）都以字符串出网
// —— JS 的 number 只有 53 位精度，直接解析会失真。

export interface User {
  id: string
  username: string
  nickname?: string
  locale?: Locale
  locale_unset?: boolean
  role: 'admin' | 'user'
  enabled: boolean
  ssh_access_enabled?: boolean
}

export interface HostMetric {
  cpu_usage: number
  memory_usage: number
  disk_usage: number
  uptime_seconds: string
  details?: HostDetails
  sampled_at: string
}

export interface Host {
  icon_key?: string
  maintenance_ends_at?: string | null
  host_id: string
  name: string
  address: string
  description: string
  group_id: string | null
  allow_personal_space_mount: boolean
  smart_enabled: boolean
  ssh_count: number
  created_at: string
  agent_id: string | null
  agent_version: string | null
  agent_os?: string
  last_seen_at: string | null
  online: boolean
  can_agent_terminal: boolean
  can_ssh_terminal: boolean
  can_docker_view: boolean
  can_docker_logs: boolean
  can_docker_control: boolean
  docker_supported: boolean
  can_vnc: boolean
  can_rdp: boolean
  can_manage_ssh: boolean
  latest_metric: HostMetric | null
}
