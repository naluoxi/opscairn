import axios, { type AxiosRequestConfig, type AxiosResponse } from 'axios'
import { transportAdapter } from '@/utils/transportAdapter'

// 统一请求封装：所有 API 经此处出入。
//
//   - 响应拦截器统一剥离 data 层，业务代码直接拿到数据本体；
//   - 请求错误原样返回，由对应界面展示原因。
const service = axios.create({
  // 开发期经 vite 代理同源访问；分离部署时用 VITE_API_BASE_URL 指定。
  baseURL: import.meta.env.VITE_API_BASE_URL ?? '',
  timeout: 20000,
  ...(transportAdapter && { adapter: transportAdapter }),
})

service.interceptors.request.use(
  (config) => {
    if (typeof FormData !== 'undefined' && config.data instanceof FormData) {
      // Let the browser supply the multipart boundary without JSON conversion.
      config.headers.delete('Content-Type')
    } else if (!config.headers['Content-Type']) {
      config.headers['Content-Type'] = 'application/json'
    }
    return config
  },
  (error) => Promise.reject(error),
)

service.interceptors.response.use(
  (response: AxiosResponse) => response.data,
  (error) => {
    // Closing a panel or explicitly cancelling a transfer is not a failure.
    if (axios.isCancel(error)) return Promise.reject(error)
    const status = error.response?.status
    if (status === 401 && String(error.config?.url ?? '').split('?')[0] !== '/api/auth/login') {
      // 会话失效：广播事件让 auth store 回收状态，UI 回登录页。
      // 登录接口自身的 401 不广播（那只是密码错误）。
      window.dispatchEvent(new Event('opscairn:unauthorized'))
    }
    return Promise.reject(error)
  },
)

// request 是 apis/ 下各模块的统一入参签名：只描述「调什么」，
// 传输细节（baseURL、拦截器）全部收口在本文件。
export default function request<T = unknown>(config: AxiosRequestConfig): Promise<T> {
  return service(config) as Promise<T>
}
