import { punctuation, tr } from '@/i18n'

import { ref, watch } from 'vue'
import { useAuth } from '@/stores/auth'
import { copyEndpoints, FileCopyError, filesApi, type FileEndpoint } from '@/apis/files'
import { sameFileEndpoint, type SelectedCopyFile } from '@/utils/fileCopySelection'
import { startFileTransfer, finishFileTransfer } from '@/stores/fileTransfers'

export interface FileClipboard {
  mode: 'copy' | 'cut'
  source: FileEndpoint
  files: SelectedCopyFile[]
  unknown: boolean
}
// Intentionally no storage, server write or clipboard API: reload discards this state.
export const fileClipboard = ref<FileClipboard>()
export const clipboardBusy = ref(false)
export const clipboardChange = ref<{ source: FileEndpoint; destination: FileEndpoint }>()
window.addEventListener('beforeunload', event => {
  if (clipboardBusy.value) {
    event.preventDefault()
    event.returnValue = ''
  }
})
watch(useAuth().user, () => { fileClipboard.value = undefined })
export function captureFiles(mode: 'copy' | 'cut', source: FileEndpoint, files: SelectedCopyFile[]) {
  if (clipboardBusy.value || !files.length) return
  fileClipboard.value = {
    mode, source: { ...source, target: source.target ? { ...source.target } : undefined },
    files: files.map(file => ({ ...file })), unknown: false,
  }
}
export function clearFileClipboard() {
  if (!clipboardBusy.value) fileClipboard.value = undefined
}
export function pasteProblem(destination: FileEndpoint, moveSupported: boolean) {
  const clip = fileClipboard.value
  if (!clip) return tr('files.fileClipboard.jianTieBanWeiKong')
  if (clip.unknown) return tr('files.fileClipboard.shangCiResultWeiConfirmQingAgainChooseFile')
  if (clip.mode === 'cut' && (!sameFileEndpoint(clip.source, destination) || clip.source.kind !== 'asset')) return tr('files.fileClipboard.jianQieZhiNengZhanTieYiAssetConnection')
  if (clip.mode === 'cut' && !moveSupported) return tr('files.fileClipboard.ciTongDaoUnsupportedAnQuanDeLinuxAgent')
  if (!sameFileEndpoint(clip.source, destination)) return ''
  const target = destination.path.replace(/\/+$/, '') || '/'
  if ((clip.source.path.replace(/\/+$/, '') || '/') === target) return tr('files.fileClipboard.yuanDirectoryHeMuBiaoDirectoryXiangTong')
  if (clip.files.some(file => file.directory && (target === file.path || target.startsWith(file.path.replace(/\/+$/, '') + '/')))) return tr('files.fileClipboard.buNengZhanTieDaoDirectoryQiZiDirectory')
  return ''
}
export async function pasteFiles(destination: FileEndpoint, moveSupported: boolean) {
  const clip = fileClipboard.value
  if (!clip || clipboardBusy.value || pasteProblem(destination, moveSupported)) return
  clipboardBusy.value = true
  const controller = new AbortController()
  const task = startFileTransfer(clip.mode === 'cut' ? tr('files.fileClipboard.yiDongFile') : tr('files.fileClipboard.zhanTieFile'), () => controller.abort())
  const queue = [...clip.files]
  const successful = new Set<string>()
  task.count = queue.length
  let unknown = false
  let failures = 0
  try {
    for (const file of queue) {
      if (controller.signal.aborted) break
      task.state = clip.mode === 'cut' ? tr('files.fileClipboard.movingFile', { name: file.name })
        : tr('files.fileClipboard.copyingFile', { name: file.name })
      const path = `${destination.path.replace(/\/$/, '')}/${file.name}`
      let moving = false
      try {
        if (clip.mode === 'cut') {
          const attributes = await filesApi.moveAttributes(clip.source.target!, file.path)
          if (controller.signal.aborted) break
          moving = true
          await filesApi.move(clip.source.target!, file.path, path, attributes.version)
        } else {
          moving = true
          const result = await copyEndpoints({ ...clip.source, path: file.path }, { ...destination, path }, controller.signal, event => {
            task.loaded = event.loaded
            task.total = event.total
          })
          for (const name of result?.skipped ?? []) task.details.push(tr('files.fileClipboard.yiTiaoGuoLianJieHuoTeShuFile', { name }))
        }
        successful.add(file.path)
        task.completed++
      } catch (error) {
        const failure = error as { message?: string; response?: { status?: number; data?: { code?: string } } } | undefined
        failures++
        const code = failure?.response?.data?.code
        const status = failure?.response?.status
        unknown = error instanceof FileCopyError ? error.unknown : moving && code !== 'agent_updating' && (!status || status === 408 || status >= 500 || code === 'outcome_unknown')
        const detail = unknown ? tr('files.fileClipboard.resultWeiConfirm')
          : code === 'agent_updating' ? tr('common.forms.agentUpdating') : failure?.message ?? tr('files.fileClipboard.partlyFailed')
        task.details.push(`${file.path}${punctuation.value.colon}${detail}`)
        if (error instanceof FileCopyError) for (const name of error.skipped) task.details.push(tr('files.fileClipboard.yiTiaoGuoLianJieHuoTeShuFile', { name }))
        if (unknown || status === 401 || status === 403) break
      }
      task.percentage = (task.completed + failures) / queue.length * 100
    }
    clip.unknown = unknown
    if (clip.mode === 'cut') clip.files = clip.files.filter(file => !successful.has(file.path))
    if (!clip.files.length) fileClipboard.value = undefined
    const cancelled = !unknown && !failures && controller.signal.aborted && task.completed < queue.length
    const warning = unknown || failures > 0 || task.details.length > 0
    const state = unknown ? tr('common.status.unknown')
      : failures ? tr('files.fileClipboard.partlyFailed')
        : cancelled ? tr('files.fileClipboard.cancelled')
          : task.details.length ? tr('files.fileClipboard.partlySkipped') : tr('files.fileClipboard.completed')
    finishFileTransfer(task, state, unknown || failures > 0 || cancelled,
      cancelled ? 'cancelled' : warning ? 'warning' : undefined)
  } finally {
    clipboardChange.value = { source: clip.source, destination }
    clipboardBusy.value = false
  }
}
