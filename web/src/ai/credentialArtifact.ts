import { tr } from '@/i18n'

import type { AIExecutionProgress, AIToolCall, AITurn } from '@/apis/ai'
import { progressForTool, type ExecutionSnapshots } from './execution'
import { canonicalToolName } from './activity'

export interface CredentialArtifact {
  id: string
  label: string
}

// Only download metadata reaches this view. The download response is handled by
// the browser, without fetching credential content into application JavaScript.
export function credentialArtifact(tool: AIToolCall, progress?: AIExecutionProgress): CredentialArtifact | undefined {
  if (!['execute_shell', 'get_execution_output'].includes(canonicalToolName(tool.name))) return
  const result = progress?.result ?? tool.result
  if (!result || typeof result !== 'object') return
  const data = result as Record<string, unknown>
  const artifact = data.credential_artifact
  if (!artifact || typeof artifact !== 'object') return
  const metadata = artifact as Record<string, unknown>
  if (typeof metadata.id !== 'string' || !metadata.id) return
  return {
    id: metadata.id,
    label: typeof metadata.label === 'string' && metadata.label.trim() ? metadata.label.trim() : tr('ai.credentialArtifact.pingJu'),
  }
}

export function turnCredentialArtifacts(turn: AITurn, snapshots: ExecutionSnapshots = {}): CredentialArtifact[] {
  const artifacts = new Map<string, CredentialArtifact>()
  for (const tool of turn.tools ?? []) {
    const artifact = credentialArtifact(tool, progressForTool(tool, snapshots))
    if (artifact) artifacts.set(artifact.id, artifact)
  }
  return [...artifacts.values()]
}

export function credentialDownloadURL(conversation: string, artifact: string): string {
  return `/api/ai/conversations/${encodeURIComponent(conversation)}/execution/credentials/${encodeURIComponent(artifact)}/download`
}
