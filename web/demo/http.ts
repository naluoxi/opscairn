import { locale } from '@/i18n'

export type DemoRequest = {
  url: URL
  method: string
  body: Record<string, unknown>
  signal?: AbortSignal
}

export function copy(en: string, zh: string) {
  return locale.value === 'zh-CN' ? zh : en
}

export const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), {
  status,
  headers: { 'Content-Type': 'application/json' },
})

export function problem(error: string, status = 422, code = 'demo_unavailable') {
  return json({ error, code }, status)
}

export function unavailable() {
  return problem(copy('This feature is unavailable in the interactive demo.', '交互演示暂不提供这项功能。'), 403)
}

export const missing = () => problem(copy('This demo item could not be found.', '找不到这项演示数据。'), 404)
export const unchanged = () => new Response(null, { status: 204 })
