import axios, { AxiosError, type AxiosAdapter, type AxiosResponse } from 'axios'
import type { User } from '@/apis/types'
import { panelBootstrap } from '../fixtures/panel.mjs'
import { aiRequest } from './ai'
import { dashboardRequest } from './dashboard'
import { databaseRequest } from './database'
import { hostRequest } from './hosts'
import { json, problem, unavailable, type DemoRequest } from './http'
import { DemoSocket } from './socket'

const localeKey = 'opscairn-demo.language'

function startingLocale(): 'zh-CN' | 'en-US' {
  const selected = new URLSearchParams(location.search).get('lang')
  try {
    if (selected === 'en-US' || selected === 'zh-CN') localStorage.setItem(localeKey, selected)
    return localStorage.getItem(localeKey) === 'zh-CN' ? 'zh-CN' : 'en-US'
  } catch {
    return selected === 'zh-CN' ? 'zh-CN' : 'en-US'
  }
}

const user: User = {
  id: '5001', username: 'demo', nickname: 'Trailhead Books', role: 'admin', enabled: true, locale: startingLocale(),
}
const defaults = new Map<string, unknown>(Object.entries(panelBootstrap))
defaults.set('/api/account/appearance', {
  ...panelBootstrap['/api/account/appearance'], primary_color: '',
  page_mask_opacity: 0, workspace_mask_opacity: 0, terminal_mask_opacity: 0,
  page_text_opacity: 100, workspace_text_opacity: 100, terminal_text_opacity: 100,
})
defaults.set('/api/account/preferences', { terminal_font_family: 'hack', terminal_font_size: 13, version: '0' })
defaults.set('/api/account/ai-preferences', { running_input_mode: 'queue', version: '1' })
defaults.set('/api/settings/sql-editor', { version: '0', format_shortcut: { windows_linux: 'Alt+Shift+F', mac: 'Alt+Shift+F' } })
defaults.set('/api/personal-space', { enabled: false, available: false })

function handle(request: DemoRequest): Response {
  const { url, method, body, signal } = request
  signal?.throwIfAborted()
  if (url.origin !== location.origin || !url.pathname.startsWith('/api/')) return unavailable()
  if (method === 'GET' && url.pathname === '/api/auth/me') return json(user)
  if (method === 'GET' && defaults.has(url.pathname)) return json(defaults.get(url.pathname))
  if (method === 'PUT' && url.pathname === '/api/account/preferences/locale') {
    if (body.locale !== 'zh-CN' && body.locale !== 'en-US') return unavailable()
    user.locale = body.locale
    localStorage.setItem(localeKey, user.locale)
    return json({ locale: user.locale })
  }
  return dashboardRequest(request, user.role === 'admin') ?? hostRequest(request, user.id) ?? databaseRequest(request) ?? aiRequest(request) ?? unavailable()
}

function bodyOf(data: unknown): DemoRequest['body'] {
  const body = typeof data === 'string' && data.length ? JSON.parse(data) : data
  return body && typeof body === 'object' ? body : {}
}

export const transportAdapter: AxiosAdapter = async config => {
  const result = handle({
    url: new URL(axios.getUri(config), location.href),
    method: config.method?.toUpperCase() ?? 'GET',
    body: bodyOf(config.data),
    signal: config.signal as AbortSignal | undefined,
  })
  const response: AxiosResponse = {
    data: result.status === 204 ? undefined : await result.json(),
    headers: Object.fromEntries(result.headers),
    status: result.status,
    statusText: result.statusText,
    config,
  }
  if (!result.ok) throw new AxiosError(response.data?.error, AxiosError.ERR_BAD_REQUEST, config, undefined, response)
  return response
}

export function installDemoTransport() {
  // The product uses Fetch directly for SSE, Docker logs and some file operations.
  // Only JSON requests from those supported business endpoints are handled here.
  window.fetch = async (input, init) => {
    const request = new Request(input, init)
    const url = new URL(request.url)
    if (url.origin !== location.origin || !url.pathname.startsWith('/api/')) return unavailable()
    let body: DemoRequest['body'] = {}
    if (request.body) {
      if (!request.headers.get('Content-Type')?.includes('application/json')) return unavailable()
      try { body = bodyOf(await request.text()) }
      catch { return problem('Invalid demo request.', 400) }
    }
    return handle({ url, method: request.method, body, signal: request.signal })
  }

  window.WebSocket = DemoSocket as unknown as typeof WebSocket
}
