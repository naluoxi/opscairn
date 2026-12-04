import { tr } from '@/i18n'

export interface WorkspaceTarget {
  kind: 'host' | 'database'
  id: string
  name: string
}

export interface WorkspaceSelection {
  text: string
  startLine?: number
  endLine?: number
}

export interface WorkspaceExcerpt {
  source: WorkspaceTarget
  selection: WorkspaceSelection
}

export type WorkspaceReference =
  | { kind: 'target'; target: WorkspaceTarget }
  | { kind: 'terminal_excerpt'; source: WorkspaceTarget; text: string }
  | { kind: 'sql_excerpt'; source: WorkspaceTarget; text: string; start_line?: number; end_line?: number }

export interface WorkspaceAttachment {
  id: string
  reference: WorkspaceReference
}

export const WORKSPACE_ATTACHMENT_LIMIT = 4
export const WORKSPACE_SELECTION_LIMIT = 16 * 1024
export const WORKSPACE_MESSAGE_LIMIT = 64 * 1024

const encoder = new TextEncoder()
const size = (text: string) => encoder.encode(text).byteLength

export function workspaceResource(reference: WorkspaceReference): WorkspaceTarget {
  return reference.kind === 'target' ? reference.target : reference.source
}

export function workspaceReferenceTitle(reference: WorkspaceReference): string {
  const label = { target: tr('ai.workspaceContext.muBiao'), terminal_excerpt: tr('ai.workspaceContext.terminalPianDuan'), sql_excerpt: tr('ai.workspaceContext.sqlPianDuan') }
  return `${workspaceResource(reference).name} · ${label[reference.kind]}`
}

export function createWorkspaceAttachment(target: WorkspaceTarget, selection?: WorkspaceSelection): WorkspaceAttachment {
  if (!['host', 'database'].includes(target.kind) || !/^[1-9][0-9]*$/.test(target.id) ||
    !target.name.trim() || target.name.includes('\0') || size(target.name) > 1024) {
    throw new Error(tr('ai.workspaceContext.workspaceYinYongWuXiaoQingChooseMuBiao'))
  }
  const resource = Object.freeze({ kind: target.kind, id: target.id, name: target.name })
  let reference: WorkspaceReference = { kind: 'target', target: resource }
  if (selection) {
    const { text, startLine, endLine } = selection
    if (!text.trim() || text.includes('\0')) throw new Error(tr('ai.workspaceContext.xuanZhongDeTextWuXiaoQingAgainChoose'))
    if (size(text) > WORKSPACE_SELECTION_LIMIT) throw new Error(tr('ai.workspaceContext.xuanZhongTextChaoGuo16XiaoXuanQu'))
    if (target.kind === 'database') {
      if ((startLine !== undefined || endLine !== undefined) &&
        (!Number.isSafeInteger(startLine) || !Number.isSafeInteger(endLine) || startLine! < 1 || endLine! < startLine!)) {
        throw new Error(tr('ai.workspaceContext.xuanQuXingHaoWuXiaoAgainChooseText'))
      }
      reference = { kind: 'sql_excerpt', source: resource, text, start_line: startLine, end_line: endLine }
    } else {
      reference = { kind: 'terminal_excerpt', source: resource, text }
    }
  }
  return Object.freeze({ id: crypto.randomUUID(), reference: Object.freeze(reference) })
}

export function snapshotWorkspaceReferences(draft: string, attachments: readonly WorkspaceAttachment[]): readonly WorkspaceReference[] {
  if (attachments.length > WORKSPACE_ATTACHMENT_LIMIT) {
    throw new Error(tr('ai.workspaceContext.zuiDuoTianJia4TiaoChuYiTiao'))
  }
  const references = attachments.map(item => item.reference)
  const total = references.reduce((bytes, reference) => bytes + size(workspaceResource(reference).name) +
    (reference.kind === 'target' ? 0 : size(reference.text)), size(draft))
  if (total > WORKSPACE_MESSAGE_LIMIT) {
    throw new Error(tr('ai.workspaceContext.xiaoXiYuWorkspaceCanKaoChuCanKao'))
  }
  return Object.freeze(references)
}
