import { tr } from '@/i18n'

import type { AITurn } from '@/apis/ai'
import type { AIMemoryChange, MemoryKind } from '@/apis/memory'

export const memoryKindLabels: Record<MemoryKind, string> = {
  get machine() { return tr('ai.memoryChanges.machineMemory') },
  get environment() { return tr('ai.memoryChanges.environmentMemory') },
  get personal() { return tr('ai.memoryChanges.personalMemory') },
}

export const memoryActionLabels: Record<AIMemoryChange['action'], string> = {
  get created() { return tr('ai.memoryChanges.xinZeng') },
  get updated() { return tr('ai.memoryChanges.update') },
  get deleted() { return tr('ai.memoryChanges.delete') },
  get restored() { return tr('ai.memoryChanges.restore') },
}

// Only backend projections of persisted, authorized revisions count as effects.
export function turnMemoryChanges(turn: AITurn): AIMemoryChange[] {
  return turn.status === 'running' ? [] : (turn.memory_changes ?? [])
}
