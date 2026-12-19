import { punctuation, tr } from '@/i18n'

import { copyEndpoints, FileCopyError, type FileEndpoint } from '@/apis/files'
import { startFileTransfer, finishFileTransfer } from '@/stores/fileTransfers'

export async function runFileCopyBatch(source: FileEndpoint, destination: FileEndpoint, queue: { name: string; path: string }[], signal: AbortSignal, cancel: () => void) {
  const task = startFileTransfer(tr('files.fileCopyBatch.copyFile'), cancel)
  task.count = queue.length
  let completed = 0
  let processed = 0
  let loaded = 0
  let failures = 0
  let interrupted = false
  let inFlight = false
  try {
    for (const file of queue) {
      signal.throwIfAborted()
      task.state = tr('files.fileCopyBatch.ongoingCopy', { name: file.name })
      let currentLoaded = 0
      try {
        inFlight = true
        const result = await copyEndpoints({ ...source, path: file.path }, { ...destination, path: `${destination.path.replace(/\/$/, '')}/${file.name}` }, signal, (event) => {
          if (queue.length === 1) task.total = event.total
          currentLoaded = event.loaded
          task.loaded = loaded + event.loaded
          task.percentage = (processed + (event.total > 0 ? Math.min(.99, event.loaded / event.total) : 0)) / queue.length * 100
        })
        inFlight = false
        for (const filename of result?.skipped ?? []) task.details.push(tr('files.fileCopyBatch.yiTiaoGuoLianJieHuoTeShuFile', { filename }))
        completed++
      } catch (error) {
        if (signal.aborted) throw error
        inFlight = false
        failures++
        const detail = error instanceof FileCopyError ? error.message : tr('files.fileCopyBatch.copyResultWeiConfirmQingRefreshHeShi')
        task.details.push(`${file.path}${punctuation.value.colon}${detail}`)
        if (error instanceof FileCopyError) {
          for (const filename of error.skipped) task.details.push(tr('files.fileCopyBatch.yiTiaoGuoLianJieHuoTeShuFile', { filename }))
        }
        if (!(error instanceof FileCopyError) || error.unknown) {
          interrupted = true
          break
        }
      }
      loaded += currentLoaded
      processed++
      task.completed = completed
      task.percentage = processed / queue.length * 100
    }
    task.completed = completed
    const state = interrupted ? tr('common.status.unknown') : failures ? tr('files.fileCopyBatch.partlyFailed') : task.details.length ? tr('files.fileCopyBatch.partlySkipped') : tr('files.fileCopyBatch.completed')
    finishFileTransfer(task, state, failures > 0 || interrupted, interrupted || failures > 0 || task.details.length ? 'warning' : undefined)
  } catch {
    const cancelled = signal.aborted && !inFlight
    if (!cancelled) task.details.push(tr('files.fileCopyBatch.copyResultWeiConfirmQingRefreshHeShi'))
    finishFileTransfer(task, cancelled ? tr('files.fileCopyBatch.cancelled') : tr('common.status.unknown'),
      true, cancelled ? 'cancelled' : 'warning')
  }
  return task
}
