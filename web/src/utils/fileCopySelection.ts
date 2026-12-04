import { tr } from '@/i18n'

import type { FileEndpoint } from '@/apis/files'

export interface SelectedCopyFile {
  name: string
  path: string
  directory?: boolean
}

export function sameFileEndpoint(a: FileEndpoint, b: FileEndpoint) {
  return a.kind === b.kind && (a.kind === 'personal' ||
    a.target?.hostId === b.target?.hostId && a.target?.agentId === b.target?.agentId &&
    a.target?.connectionId === b.target?.connectionId)
}

export function copyDestinationProblem(source: FileEndpoint, destination: FileEndpoint, files: SelectedCopyFile[]) {
  if (source.kind === 'personal' && destination.kind === 'personal') return tr('files.fileCopySelection.chooseAssetZuoWeiMuBiao')
  if (!sameFileEndpoint(source, destination)) return ''
  const directory = destination.path.replace(/\/+$/, '') || '/'
  if ((source.path.replace(/\/+$/, '') || '/') === directory) return tr('files.fileCopySelection.yuanDirectoryHeMuBiaoDirectoryQiTaDirectory')
  if (files.some(file => file.directory && (directory === file.path || directory.startsWith(`${file.path.replace(/\/+$/, '')}/`)))) {
    return tr('files.fileCopySelection.buNengJiangDirectoryCopyDaoQiZiDirectory')
  }
  return ''
}
