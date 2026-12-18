// Local to the command preview. Never send proxy settings or GHProxy trust to Panel.
export function downloadOptions() {
  return { proxy: '', separate: false, httpProxy: '', ghProxy: '', trusted: false }
}

export type DownloadOptions = ReturnType<typeof downloadOptions>

export function releaseTag(version?: string) {
  return !!version && /^v\d+\.\d+\.\d+(?:-rc\.\d+)?$/.test(version)
}

// Restrict values to simple URL components safe in both shell and PowerShell
// single quotes. Credentials would otherwise end up in command history.
function address(value: string, prefix = false): string | undefined {
  const raw = value.trim()
  if (!raw) return ''
  if (!/^https?:\/\/([a-z0-9.-]+|\[[a-f0-9:]+\])(:\d+)?(\/[a-z0-9._~/-]*)?$/i.test(raw)) return
  if (/\/\.{1,2}(?:\/|$)/.test(raw)) return
  try {
    const url = new URL(raw)
    if (!url.hostname || /^\.+$/.test(url.hostname) || url.port === '0') return
    if (prefix) {
      if (url.protocol !== 'https:') return
      return url.href.replace(/\/+$/, '') + '/'
    }
    // Keep explicit default ports. Dropping :80 can make curl use port 1080.
    if (url.pathname === '/') return raw.replace(/\/$/, '')
  } catch {
    return
  }
}

export function ghProxyPrefix(value: string) {
  return address(value, true)
}

export function downloadCommand(command: string, options: DownloadOptions, windows: boolean) {
  const proxy = address(options.proxy)
  const separate = !windows && options.separate
  const http = separate ? address(options.httpProxy) : ''
  const prefix = ghProxyPrefix(options.ghProxy)
  if (proxy === undefined || http === undefined) return { error: 'proxy' } as const
  if (prefix === undefined) return { error: 'prefix' } as const
  if (prefix && !options.trusted) return { error: 'trust' } as const
  if (!command || (!proxy && !http && !prefix)) return { command }

  // Only rewrite the bootstrap URL. Pass package options to the installer
  // explicitly because curl's environment doesn't cross the pipe or sudo.
  const script = command.match(/'https:\/\/github\.com\/naluoxi\/opscairn\/releases\/download\/v\d+\.\d+\.\d+(?:-rc\.\d+)?\/[\w.-]+\.(?:sh|ps1)'/)
  if (!script || script.index === undefined) return { error: 'unsupported' } as const
  const before = command.slice(0, script.index)
  const after = command.slice(script.index + script[0].length)
  const url = "'" + prefix + script[0].slice(1)
  if (windows) {
    if (before !== '& ([scriptblock]::Create([Text.Encoding]::UTF8.GetString((iwr -UseBasicParsing -ErrorAction Stop -Uri ') return { error: 'unsupported' } as const
    const args = proxy ? before.replace(/ -Uri $/, ` -Proxy '${proxy}' -Uri `) : before
    const installer = (proxy ? ` -Proxy '${proxy}'` : '') + (prefix ? ` -GHProxy '${prefix}'` : '')
    return { command: args + url + after + installer }
  }
  if (before !== "curl --disable -fsSL --proto '=https' ") return { error: 'unsupported' } as const
  const env = (http ? `http_proxy='${http}' ` : '') + (separate && proxy ? `https_proxy='${proxy}' ` : '')
  const args = !separate && proxy ? `--proxy '${proxy}' ` : ''
  const installer = (proxy ? ` --proxy '${proxy}'` : '') + (prefix ? ` --ghproxy '${prefix}'` : '')
  return { command: env + before + args + url + after + installer }
}
