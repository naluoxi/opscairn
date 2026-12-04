import type { AIFileChange, AITurn } from '@/apis/ai'

// These are server projections of confirmed file-tool effects. Never infer a
// successful edit from model prose, a proposed approval or ordinary Shell output.
export function turnFileChanges(turn: AITurn): AIFileChange[] {
  if (turn.status === 'running') return []
  return (turn.file_changes ?? []).filter(change =>
    !change.net_known || change.before !== change.after,
  )
}

export function fileChangeAssetLabel(change: AIFileChange, changes: AIFileChange[]): string {
  if (!change.asset_name) return change.asset_id
  const ambiguous = changes.some(other =>
    other.asset_name === change.asset_name && other.asset_id !== change.asset_id,
  )
  return ambiguous ? `${change.asset_name} · ${change.asset_id}` : change.asset_name
}
