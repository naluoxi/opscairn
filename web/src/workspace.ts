export const sessionIcons = { Agent: 'treeAgent', SSH: 'treeSSH', VNC: 'treeVNC', RDP: 'treeRDP' } as const

// 工作区链接可由浏览器直接在新标签页打开，不传递秘密。
export function workspaceURL(hostId?: string, connectionId?: string): string {
  if (!hostId) return '/workspace'
  const base = `/workspace/${encodeURIComponent(hostId)}`
  return connectionId ? `${base}/ssh/${encodeURIComponent(connectionId)}` : base
}

export function vncWorkspaceURL(hostId: string, connectionId?: string): string {
  return `${workspaceURL(hostId)}/vnc${connectionId ? "/" + encodeURIComponent(connectionId) : ""}`
}

export function rdpWorkspaceURL(hostId: string, connectionId?: string): string {
  return `${workspaceURL(hostId)}/rdp${connectionId ? "/" + encodeURIComponent(connectionId) : ""}`
}
