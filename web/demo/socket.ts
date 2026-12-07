import type { Host } from '@/apis/types'
import { databaseSocket } from './database'
import { canUseAgentTerminal, dockerContainers, dockerHostID, hosts } from './hosts'
import { copy } from './http'

const encoder = new TextEncoder()
const gibibytes = (bytes: string | undefined) => `${(Number(bytes) / 2 ** 30).toFixed(1)} GiB`

function command(line: string, host: Host) {
  const details = host.latest_metric!.details!
  const memory = details.memory!
  const disk = details.disks![0]
  switch (line) {
    case 'pwd': return '/home/demo'
    case 'ls':
    case 'ls -la': return 'reports/  README.txt'
    case 'whoami': return 'demo'
    case 'uname -a': return `Linux ${host.name} ${details.system?.kernel_version} #1 SMP x86_64 GNU/Linux`
    case 'uptime': return `up 9 days, 19:15, 1 user, load average: ${details.load!.load1!.toFixed(2)}, ${details.load!.load5!.toFixed(2)}, ${details.load!.load15!.toFixed(2)}`
    case 'free -h': return `              total      used      free\nMem:         ${gibibytes(memory.total)}    ${gibibytes(memory.used)}    ${gibibytes(memory.free)}`
    case 'df -h': return `Filesystem  Size      Used      Avail     Use%  Mounted on\n/dev/vda1   ${gibibytes(disk.total)}  ${gibibytes(disk.used)}  ${gibibytes(disk.free)}  ${Math.round(disk.used_percent!)}%   /`
    case 'docker ps':
    case 'docker ps -a':
      if (host.host_id !== dockerHostID) return copy('Docker is available on bookshop-reports.', 'Docker 演示位于 bookshop-reports。')
      return [
        'CONTAINER ID   STATUS                  NAMES',
        ...dockerContainers.filter(item => line.endsWith('-a') || item.state === 'running').map(item => {
          const status = item.state === 'exited' ? 'Exited' : item.health === 'unhealthy' ? 'Up (unhealthy)' : 'Up'
          return `${item.id.slice(0, 12)}   ${status.padEnd(22)}  ${item.name}`
        }),
      ].join('\n')
    case 'help': return 'pwd  ls  whoami  uname -a  uptime  free -h  df -h  docker ps  clear'
    default: return copy('This command is unavailable in the demo. Type help for supported commands.', '演示暂不支持该命令。输入 help 查看可用命令。')
  }
}

function terminal(host: Host, print: (text: string) => void) {
  const prompt = `\x1b[36mdemo@${host.name}\x1b[0m:~$ `
  const history: string[] = []
  let position = 0
  let input = ''
  const redraw = () => print(`\r\x1b[2K${prompt}${input}`)
  return {
    start() {
      print(copy('Simulated terminal. Type help.', '模拟终端。输入 help 查看可用命令。') + '\r\n\r\n' + prompt)
    },
    input(value: string) {
      for (const key of value.match(/\x1b\[[0-?]*[ -/]*[@-~]|\r\n|[\s\S]/gu) ?? []) {
        if (key === '\x1b[A' || key === '\x1b[B') {
          position = Math.max(0, Math.min(history.length, position + (key.endsWith('A') ? -1 : 1)))
          input = history[position] ?? ''
          redraw()
        } else if (key === '\x7f' || key === '\b') {
          input = [...input].slice(0, -1).join('')
          redraw()
        } else if (key === '\x03' || key === '\x15') {
          input = ''
          if (key === '\x03') print('^C\r\n' + prompt)
          else redraw()
        } else if (key === '\x0c') {
          print('\x1b[2J\x1b[H' + prompt + input)
        } else if (key === '\r' || key === '\n' || key === '\r\n') {
          const line = input.trim().replace(/\s+/g, ' ')
          input = ''
          if (line) history.push(line)
          if (history.length > 50) history.shift()
          position = history.length
          if (line === 'clear') print('\x1b[2J\x1b[H' + prompt)
          else {
            const current = hosts().find(item => item.host_id === host.host_id) ?? host
            const output = line ? command(line, current).replace(/\n/g, '\r\n') + '\r\n' : ''
            print('\r\n' + output + prompt)
          }
        } else if (!/[\x00-\x1f\x7f-\x9f]/.test(key) && input.length < 512) {
          input += key
          print(key)
        }
      }
    },
  }
}

export class DemoSocket extends EventTarget {
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSING = 2
  static readonly CLOSED = 3
  private state = DemoSocket.CONNECTING
  private session?: ReturnType<typeof terminal>
  readonly url: string
  binaryType: BinaryType = 'blob'
  onopen: ((event: Event) => void) | null = null
  onmessage: ((event: MessageEvent) => void) | null = null
  onerror: ((event: Event) => void) | null = null
  onclose: ((event: CloseEvent) => void) | null = null

  constructor(address: string | URL) {
    super()
    const url = new URL(address, location.href)
    this.url = url.href
    queueMicrotask(() => {
      if (this.state !== DemoSocket.CONNECTING) return
      const sameOrigin = url.origin === location.origin.replace(/^http/, 'ws')
      const agent = url.searchParams.get('agent')
      const host = sameOrigin && url.pathname === '/api/ws/terminal'
        ? hosts().find(item => item.agent_id === agent && canUseAgentTerminal(item.host_id))
        : undefined
      if (host) this.session = terminal(host, text => this.message(encoder.encode(text).buffer))
      if (!sameOrigin || (!host && !databaseSocket(url))) {
        const event = new Event('error')
        this.dispatchEvent(event)
        this.onerror?.(event)
        this.close(1008, 'Unavailable in the interactive demo')
        return
      }
      this.state = DemoSocket.OPEN
      const event = new Event('open')
      this.dispatchEvent(event)
      this.onopen?.(event)
      if (this.session) {
        this.message(JSON.stringify({ type: 'latency_ready' }))
        this.session.start()
      }
    })
  }

  get readyState() { return this.state }

  private message(data: unknown) {
    if (this.state !== DemoSocket.OPEN) return
    const event = new MessageEvent('message', { data })
    this.dispatchEvent(event)
    this.onmessage?.(event)
  }

  send(data: string | ArrayBufferView | ArrayBuffer) {
    if (this.state !== DemoSocket.OPEN || !this.session) return
    if (typeof data === 'string') {
      try {
        const control = JSON.parse(data)
        if (control.type === 'latency_probe') {
          this.message(JSON.stringify({ type: 'latency', nonce: control.nonce, ok: true, remote_ms: 2 }))
        }
      } catch {
        // The terminal uses text frames only for JSON controls.
      }
      return
    }
    this.session.input(new TextDecoder().decode(data))
  }

  close(code = 1000, reason = '') {
    if (this.state >= DemoSocket.CLOSING) return
    this.state = DemoSocket.CLOSING
    queueMicrotask(() => {
      this.state = DemoSocket.CLOSED
      const event = new CloseEvent('close', { code, reason, wasClean: code === 1000 })
      this.dispatchEvent(event)
      this.onclose?.(event)
    })
  }
}
