import { tr } from '@/i18n'
import { onBeforeUnmount, watch, type Ref } from 'vue'
import { startFileTransfer, finishFileTransfer, type FileTransfer } from '@/stores/fileTransfers'

export interface FileUploadProgress {
  name: string
  loaded: number
  total: number
  state: string
  phase: 'transferring' | 'saving' | 'confirming' | 'completed' | 'cancelled' | 'unconfirmed' | 'error'
}

export function updateUploadProgress(progress: FileUploadProgress | undefined, phase: FileUploadProgress['phase'], state: string) {
  if (!progress) return
  progress.phase = phase
  progress.state = state
}

const phaseLabels = {
  get saving() { return tr('files.useFileTransferProgress.dengDaiSave') },
  get confirming() { return tr('files.useFileTransferProgress.dengDaiConfirm') },
  get completed() { return tr('files.useFileTransferProgress.completed') },
  get cancelled() { return tr('files.useFileTransferProgress.cancelled') },
  get unconfirmed() { return tr('common.status.unknown') },
}

export function useFileTransferProgress(transfer: Ref<FileUploadProgress | undefined>, controller: Ref<AbortController | undefined>, pending: () => boolean = () => false) {
  let current: FileUploadProgress | undefined
  let task: FileTransfer | undefined
  watch([transfer, controller, pending], () => {
    const progress = transfer.value
    if (!progress) return
    if (current === progress && task && !task.active && controller.value) return
    if (current !== progress) {
      current = progress
      task = startFileTransfer(tr('files.useFileTransferProgress.uploadingFileTitle', { name: progress.name }))
    }
    if (!task) return
    task.loaded = progress.loaded
    task.total = progress.total
    task.state = progress.phase === 'transferring' || progress.phase === 'error'
      ? progress.state
      : phaseLabels[progress.phase]
    task.active = !!controller.value || pending()
    task.cancel = controller.value ? () => controller.value?.abort() : undefined
    task.percentage = progress.total > 0 ? Math.min(99, progress.loaded / progress.total * 100) : 0
    if (!task.active) {
      const tone = progress.phase === 'cancelled' ? 'cancelled'
        : progress.phase === 'unconfirmed' ? 'warning' : undefined
      if (progress.phase === 'unconfirmed') task.details = [progress.state]
      finishFileTransfer(task, task.state, progress.phase !== 'completed', tone)
    }
  }, { deep: true })
  onBeforeUnmount(() => {
    if (task?.active) finishFileTransfer(task, phaseLabels.unconfirmed, true, 'warning')
  })
}
