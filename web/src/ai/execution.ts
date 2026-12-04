import { tr } from '@/i18n'

import type { AIExecutionProgress, AIToolCall } from '@/apis/ai'

export type ExecutionSnapshots = Record<string, AIExecutionProgress>

export function updateExecutionSnapshot(
  snapshots: ExecutionSnapshots,
  progress: AIExecutionProgress,
): ExecutionSnapshots {
  const next = { ...snapshots }
  delete next[progress.execution_id]
  next[progress.execution_id] = progress
  const ids = Object.keys(next)
  for (const id of ids.slice(0, Math.max(0, ids.length - 64))) delete next[id]
  return next
}

function finalToolResult(tool: AIToolCall): boolean {
  if (!tool.result || typeof tool.result !== 'object') return false
  const data = tool.result as Record<string, unknown>
  if (data.code === 'outcome_unknown') return true
  if (typeof data.status === 'string' && ['completed', 'failed', 'unknown', 'cancelled'].includes(data.status))
    return true
  const result = data.result as Record<string, unknown> | undefined
  return data.running !== true && result?.outcome_known === true
}

export function progressForTool(
  tool: AIToolCall,
  snapshots: ExecutionSnapshots,
): AIExecutionProgress | undefined {
  if (finalToolResult(tool)) return undefined
  const result = tool.result as Record<string, unknown> | undefined
  const id = tool.arguments.execution_id ?? result?.execution_id
  if (typeof id === 'string' && snapshots[id]) return snapshots[id]
  return Object.values(snapshots).find((item) => item.tool_id === tool.id)
}

export function executionOutput(tool: AIToolCall, snapshots: ExecutionSnapshots): string {
  const progress = progressForTool(tool, snapshots)
  const data = progress?.result ?? tool.result
  if (!data || typeof data !== 'object') return ''
  const result = (data as Record<string, unknown>).result
  if (!result || typeof result !== 'object') return ''
  const output = result as Record<string, unknown>
  const stdout = typeof output.stdout === 'string' ? output.stdout : ''
  const stderr = typeof output.stderr === 'string' ? output.stderr : ''
  const preview = typeof output.preview === 'string' ? output.preview : ''
  const text = stdout + (stderr ? `${stdout ? '\n[stderr]\n' : ''}${stderr}` : '') || preview
  return output.truncated === true ? tr('ai.execution.outputYiJieDuan', { text }) : text
}
