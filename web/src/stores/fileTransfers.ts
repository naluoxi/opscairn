import { tr } from '@/i18n'

import { computed, reactive } from 'vue'

export interface FileTransfer {
  id: number
  title: string
  state: string
  active: boolean
  failed: boolean
  percentage: number
  loaded: number
  total: number
  completed: number
  count: number
  details: string[]
  outcomeTone?: 'cancelled' | 'warning'
  cancel?: () => void
}

export function fileTransferTone(task: Pick<FileTransfer, 'active' | 'failed' | 'outcomeTone'>) {
  if (task.active) return 'active'
  return task.outcomeTone ?? (task.failed ? 'error' : 'success')
}

const tasks = reactive<FileTransfer[]>([])
let nextID = 0
export function startFileTransfer(title: string, cancel?: () => void) {
  const task = reactive<FileTransfer>({
    id: ++nextID,
    title,
    state: tr('files.fileTransfers.zhunBeiZhong'),
    active: true,
    failed: false,
    percentage: 0,
    loaded: 0,
    total: -1,
    completed: 0,
    count: 1,
    details: [],
    cancel,
  })
  tasks.push(task)
  // Retain active and recent results without an unbounded browser history.
  while (tasks.filter((item) => !item.active).length > 20) {
    const index = tasks.findIndex((item) => !item.active)
    tasks.splice(index, 1)
  }
  return task
}
export function finishFileTransfer(task: FileTransfer, state: string, failed = false, outcomeTone?: FileTransfer['outcomeTone']) {
  task.active = false
  task.cancel = undefined
  task.state = state
  task.failed = failed
  task.outcomeTone = outcomeTone
  if (!failed) task.percentage = 100
}
export function dismissFileTransfer(id: number) {
  const index = tasks.findIndex((task) => task.id === id && !task.active)
  if (index !== -1) tasks.splice(index, 1)
}
export const fileTransfers = computed(() => tasks)

export function clearFileTransfers() {
  for (const task of tasks) task.cancel?.()
  tasks.splice(0)
}
