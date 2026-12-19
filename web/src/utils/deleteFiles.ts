import { punctuation, tr } from '@/i18n'

import { removeEndpoint, type FileEndpoint } from '@/apis/files'
import { confirmDialog } from '@/utils/dialogs'
import { formError, hasFormErrorDetail } from '@/utils/forms'
import { startFileTransfer, finishFileTransfer } from '@/stores/fileTransfers'

export async function deleteFiles(endpoint: FileEndpoint, files: { name: string; path: string; directory?: boolean; symlink?: boolean }[]) {
  const consequences = [tr('files.deleteFiles.ciActionCannotCheXiao')]
  if (files.some(file => file.directory)) consequences.push(tr('files.deleteFiles.directoryJiQiContentJiangYiBingDelete'))
  if (files.some(file => file.directory || file.symlink)) consequences.push(tr('files.deleteFiles.deleteBuHuiGenSuiFuHaoLianJie'))
  const names = files.slice(0, 5).map(file => file.path)
  if (files.length > 5) names.push(tr('files.deleteFiles.lingYouXiang', { count: files.length - 5 }))
  const confirmed = await confirmDialog([...names, consequences.join('')].join('\n'), tr('files.deleteFiles.yongJiuDeleteXiang', { count: files.length }), {
    confirmButtonText: tr('files.deleteFiles.yongJiuDelete'), cancelButtonText: tr('files.deleteFiles.cancel'), type: 'warning', tone: 'danger', closeOnClickModal: false,
  }).then(() => true, () => false)
  if (!confirmed) return false
  const task = startFileTransfer(tr('files.deleteFiles.deleteFile'))
  task.count = files.length
  try {
    for (const file of files) {
      task.state = tr('files.deleteFiles.ongoingDelete', { name: file.name })
      await removeEndpoint({ ...endpoint, path: file.path })
      task.completed++
      task.percentage = task.completed / files.length * 100
    }
    finishFileTransfer(task, tr('files.deleteFiles.deleted'))
  } catch (error) {
    task.details.push(`${files[task.completed]?.path}${punctuation.value.colon}${formError(error, tr('files.deleteFiles.deleteResultWeiConfirmQingRefreshHeShi'))}`)
    if (hasFormErrorDetail(error)) finishFileTransfer(task, tr('files.deleteFiles.deleteWeiWanCheng'), true)
    else finishFileTransfer(task, tr('common.status.unknown'), true, 'warning')
  }
  return true
}
