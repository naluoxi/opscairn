import request from '@/utils/request'
import type { Host } from './types'

// 资产与运行状态接口。按领域一文件一对象，方法只声明 url/method/参数。
export const hostApi = {
  /** 资产列表：含在线状态与最新一条指标快照 */
  list(signal?: AbortSignal): Promise<Host[]> {
    return request<Host[]>({ url: '/api/hosts', method: 'GET', signal })
  },
}
