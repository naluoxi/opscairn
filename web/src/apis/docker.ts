import { tr } from '@/i18n'

import request from '@/utils/request'

export interface DockerContainer {
  id: string
  name: string
  image: string
  state: string
  health: string
  agent_self?: boolean
}
export interface DockerResponse {
  code?: string
  sampled_at: string
  version?: string
  containers?: DockerContainer[]
  container?: DockerContainer
  truncated?: boolean
  chunk?: string
  done?: boolean
}
export type DockerAction = 'start' | 'stop' | 'restart'
export class DockerLogsPermissionError extends Error {}

export const dockerMessages: Record<string, string> = {
  get agent_updating() { return tr('common.forms.agentUpdating') },
  get unsupported_or_offline() { return tr('docker.docker.agentLiXianHuoUnsupportedDockerJianChaVersion') },
  get unsupported() { return tr('docker.docker.jinZhiChiLinuxAgent') },
  get socket_missing() { return tr('docker.docker.weiZhaoDaoDockerSocket') },
  get invalid_socket() { return tr('docker.docker.dockerSocketConfigWuXiaoXuYongUnixSocket') },
  get permission_denied() { return tr('docker.docker.agentYunXingZhangHaoMeiFangWenPermission') },
  get unavailable() { return tr('docker.docker.cannotReadDockerStatusQingJianWuHeSocket') },
  get not_found() { return tr('docker.docker.containerYiBuCunZaiQingRefresh') },
  get conflict() { return tr('docker.docker.containerStatusChongTuQingRefreshHeDui') },
  get changed() { return tr('docker.docker.containerShenFenYiBianHuaHouAgainChoose') },
  get outcome_unknown() { return tr('docker.docker.actionResultDaiConfirmQingRefreshZhongFuAction') },
  get audit_unavailable() { return tr('docker.docker.shenJiWeiWanChengQingAgainQuery') },
  get stream_interrupted() { return tr('docker.docker.riZhiReadZhongDuanQingAgainRead') },
  get invalid_response() { return tr('docker.docker.returnShuJuCannotConfirmQingRefreshHeShi') },
}
function endpoint(host: string, suffix = '') {
  return `/api/hosts/${host}/docker${suffix}`
}
export const dockerApi = {
  status: (host: string, agent: string, signal: AbortSignal) =>
    request<DockerResponse>({ url: endpoint(host), params: { agent_id: agent }, signal }),
  list: (host: string, agent: string, signal: AbortSignal) =>
    request<DockerResponse>({
      url: endpoint(host, '/containers'),
      params: { agent_id: agent },
      signal,
    }),
  inspect: (host: string, agent: string, id: string, signal: AbortSignal) =>
    request<DockerResponse>({
      url: endpoint(host, `/containers/${id}`),
      params: { agent_id: agent },
      signal,
    }),
  control: (host: string, agent: string, id: string, action: DockerAction) =>
    request<DockerResponse>({
      url: endpoint(host, `/containers/${id}/actions/${action}`),
      params: { agent_id: agent },
      method: 'POST',
      data: { confirmed: true },
      timeout: 40000,
    }),
  async logs(
    host: string,
    agent: string,
    id: string,
    tail: number,
    follow: boolean,
    signal: AbortSignal,
    receive: (event: DockerResponse) => void,
  ) {
    const query = new URLSearchParams({
      agent_id: agent,
      tail: String(tail),
      follow: String(follow),
    })
    const response = await fetch(endpoint(host, `/containers/${id}/logs`) + '?' + query, {
      credentials: 'same-origin',
      signal,
    })
    if (response.status === 401) window.dispatchEvent(new Event('opscairn:unauthorized'))
    if (response.status === 403) throw new DockerLogsPermissionError(tr('docker.docker.meiYouContainerRiZhiPermission'))
    if (response.status === 503) {
      const failure = await response.json().catch(() => undefined)
      if (failure?.code === 'agent_updating') {
        receive({ code: failure.code, done: true, sampled_at: '' })
        return
      }
    }
    if (!response.ok || !response.body) throw new Error(tr('docker.docker.riZhiReadFailedHttp', { status: response.status }))
    const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
    let pending = ''
    let bytes = 0
    try {
      while (true) {
        const { value, done } = await reader.read()
        if (done) throw new Error(tr('docker.docker.riZhiReadWeiWanZhengJieShu'))
        bytes += new TextEncoder().encode(value).length
        if (bytes > 8 * 1024 * 1024) throw new Error(tr('docker.docker.riZhiXiangYingChaoChuXianZhi'))
        pending += value
        let newline = pending.indexOf('\n')
        while (newline >= 0) {
          const event = JSON.parse(pending.slice(0, newline)) as DockerResponse
          pending = pending.slice(newline + 1)
          receive(event)
          if (event.done) return
          newline = pending.indexOf('\n')
        }
      }
    } finally {
      await reader.cancel().catch(() => {})
    }
  },
}
