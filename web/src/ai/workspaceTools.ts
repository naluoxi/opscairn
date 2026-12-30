import type { AITurn } from '@/apis/ai'
import { tr, type MessageKey } from '@/i18n'
import { libraryErrors } from './chatErrors'

export const workspaceActions: Record<string, [label: MessageKey, icon: string, completed: MessageKey]> = {
  workspace_execute_shell: ['ai.workspaceTools.execute', 'terminal', 'ai.workspaceTools.commandRun'],
  workspace_read_file: ['ai.workspaceTools.read', 'file', 'ai.workspaceTools.fileRead'],
  workspace_write_file: ['ai.workspaceTools.write', 'file', 'ai.workspaceTools.fileWritten'],
  workspace_edit_file: ['ai.workspaceTools.edit', 'edit', 'ai.workspaceTools.fileEdited'],
  workspace_list: ['ai.workspaceTools.list', 'folder', 'ai.workspaceTools.directoryListed'],
  workspace_search: ['ai.workspaceTools.search', 'search', 'ai.workspaceTools.searchDone'],
  workspace_import: ['ai.workspaceTools.import', 'upload', 'ai.workspaceTools.fileImported'],
  workspace_export: ['ai.workspaceTools.export', 'download', 'ai.workspaceTools.fileExported'],
}

export const assetFileActions: typeof workspaceActions = {
  asset_import_file: ['ai.library.assetImport', 'upload', 'ai.library.assetImported'],
  asset_export_file: ['ai.library.assetExport', 'download', 'ai.library.assetExported'],
}

export function workspaceTransferFields(action: string, request: Record<string, unknown>) {
  const incoming = action === 'workspace_import' || action === 'asset_import_file'
  if (!incoming && action !== 'workspace_export' && action !== 'asset_export_file') return []
  const clean = (value: unknown) => typeof value === 'string' ? value.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, '�') : ''
  const endpoint = request.agent_id ? 'Agent#' + clean(request.agent_id)
    : request.connection_id ? 'SSH#' + clean(request.connection_id) : ''
  const location = action.startsWith('workspace_')
    ? `${tr('settings.aiWorkspace.title')} · ${clean(request.path)}`
    : [endpoint, clean(request.path)].filter(Boolean).join(' · ')
  const other = request.space_path && action.startsWith('workspace_')
    ? tr('ai.aiExecutionApproval.geRenSpace', { spacePath: clean(request.space_path) })
    : [tr('ai.workspaceTools.attachment'), clean(request.library_name), clean(request.library_id ?? request.attachment_id)].filter(Boolean).join(' · ')
  return [
    { label: tr('ai.aiExecutionApproval.yuanFile'), value: incoming ? other : location },
    { label: tr('ai.aiExecutionApproval.muBiaoFile'), value: incoming ? location : other },
  ]
}

// Download links are scoped by the current conversation. Never accept a URL
// or an attachment identifier supplied in model arguments or file contents.
export function turnWorkspaceFiles(turn: AITurn) {
  const files = new Map<string, { id: string; name: string; deleted?: boolean; size?: number }>()
  for (const tool of turn.tools ?? []) {
    if (!['workspace_export', 'asset_export_file'].includes(tool.name) || tool.status !== 'completed' || tool.arguments.space_path) continue
    const result = tool.result as { bytes?: number; attachment?: { id?: string; name?: string; deleted?: boolean }; code?: string; error?: unknown } | undefined
    const file = result?.attachment
    if (result?.code || result?.error || typeof file?.id !== 'string' || !/^[1-9]\d{0,18}$/.test(file.id)) continue
    if (file.deleted === true) {
      files.set(file.id, { id: file.id, name: '', deleted: true })
      continue
    }
    if (typeof file.name !== 'string' || /[\\/]/.test(file.name)) continue
    // Mirror workspaceAttachmentName for exports in older chat histories.
    const unsafe = !file.name.trim() || file.name === '.' || file.name === '..' || /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u.test(file.name)
    const extension = file.name.match(/\.[a-zA-Z0-9]{1,16}$/)?.[0] ?? ''
    files.set(file.id, {
      id: file.id,
      name: unsafe ? `workspace-${file.id}${extension}` : file.name,
      ...(typeof result?.bytes === 'number' && result.bytes >= 0 && { size: result.bytes }),
    })
  }
  return Array.from(files.values())
}

const failures: Record<string, MessageKey> = {
  ...libraryErrors,
  destination_exists: 'files.fileCopyDialog.tongMingFileHuoDirectoryYiEditFileMing',
  no_space: 'ai.workspaceTools.personalSpaceLimit',
  access_denied: 'navigation.router.forbidden',
  workspace_invalid_request: 'ai.workspaceTools.invalid',
  workspace_attachment_limit: 'ai.library.full',
  workspace_file_changed: 'ai.library.changed',
  workspace_unavailable: 'settings.aiWorkspace.unavailable',
  workspace_concurrency_limit: 'ai.workspaceTools.concurrencyLimit',
  workspace_resource_limit: 'ai.workspaceTools.resourceLimit',
  workspace_disk_limit: 'ai.workspaceTools.diskLimit',
  workspace_storage_unavailable: 'ai.workspaceTools.storageUnavailable',
  workspace_network_policy: 'ai.workspaceTools.networkPolicy',
  workspace_cleanup_pending: 'ai.workspaceTools.cleanupPending',
  workspace_output_limit: 'ai.workspaceTools.outputLimit',
  workspace_timeout: 'ai.backgroundTasks.timedOut',
  workspace_cancelled: 'ai.activity.cancelled',
  workspace_invalid_path: 'ai.workspaceTools.invalidPath',
  workspace_unsafe_file: 'ai.workspaceTools.unsafeFile',
  workspace_not_text: 'ai.workspaceTools.notText',
  workspace_edit_conflict: 'ai.workspaceTools.editConflict',
  workspace_file_too_large: 'ai.library.tooLarge',
  workspace_file_access: 'navigation.router.forbidden',
  workspace_not_found: 'ai.toolPresentation.buCunZai',
}

export function workspaceFailure(codes: unknown[]) {
  for (const code of codes) {
    if (typeof code === 'string' && Object.prototype.hasOwnProperty.call(failures, code)) return tr(failures[code]!)
  }
}
