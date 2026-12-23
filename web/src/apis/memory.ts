import request from '@/utils/request'

export type MemoryKind = 'machine' | 'environment' | 'personal'
export type MemoryFactType = 'fact' | 'historical' | 'hypothesis'
export type MemoryEmbeddingStatus = 'disabled' | 'pending' | 'processing' | 'ready' | 'failed'
export type MemoryEmbeddingAction = 'retry' | 'rebuild'
export interface MemoryEmbeddingCounts {
  pending: string
  processing: string
  ready: string
  failed: string
  dimension_mismatch: string
}

export interface MemoryEmbeddingIndexStatus extends MemoryEmbeddingCounts {
  version: string
  batch?: MemoryEmbeddingCounts & { id: string }
}

export interface MemoryEmbeddingRebuildFailure {
  id: string
  summary: string
  reason: 'provider_failed' | 'dimension_mismatch'
  can_write: boolean
}

interface MemoryEmbeddingQueueReceipt {
  queued: string
  batch_id?: string
}
export type MemoryAction = 'created' | 'updated' | 'deleted' | 'restored'

export interface MemorySource {
  kind: 'manual' | 'ai' | 'mcp'
  conversation_id?: string
  turn_id?: string
  tool_call_id?: string
}

export interface MemoryEntry {
  id: string
  kind: MemoryKind
  content: string
  fact_type: MemoryFactType
  owner_id: string
  host_id?: string
  host_name?: string
  related_host_ids: string[]
  version: string
  created_at: string
  updated_at: string
  deleted_at?: string
  can_write: boolean
  embedding_status?: MemoryEmbeddingStatus
  embedding_failure?: 'provider_failed' | 'dimension_mismatch'
  source: MemorySource
}

export interface MemoryInput {
  kind: MemoryKind
  host_id?: string
  related_host_ids?: string[]
  content: string
  fact_type: MemoryFactType
  version?: string
}

export interface MemoryList {
  items: MemoryEntry[]
  next_offset?: number | null
}

export interface MemoryRevision {
  version: string
  action: string
  actor_id: string
  actor_name?: string
  created_at: string
  entry: MemoryEntry
}

export interface MemoryMutation {
  entry: MemoryEntry
  changed: boolean
  replayed: boolean
}

// Conversation history includes the original fields of each saved version.
type MemoryChangeSnapshot = Omit<MemoryEntry, 'content'> & { summary: string; body?: string }

export interface AIMemoryChange {
  id: string
  kind: MemoryKind
  summary: string
  action: MemoryAction
  version: string
  before?: MemoryChangeSnapshot
  after: MemoryChangeSnapshot
}

export const memoryApi = {
  queueEmbedding(id: string, action: MemoryEmbeddingAction): Promise<{ queued: string }> {
    return request({ url: `/api/memories/${encodeURIComponent(id)}/embedding/${action}`, method: 'POST' })
  },
  rebuildEmbeddings(): Promise<MemoryEmbeddingQueueReceipt> {
    return request({ url: '/api/memories/embeddings/rebuild', method: 'POST' })
  },
  embeddingStatus(signal: AbortSignal): Promise<MemoryEmbeddingIndexStatus> {
    return request({ url: '/api/memories/embeddings/status', signal })
  },
  embeddingRebuildFailures(batch: string, after: string | undefined, signal: AbortSignal): Promise<{
    items: MemoryEmbeddingRebuildFailure[]
    next?: string
  }> {
    return request({ url: `/api/memories/embeddings/rebuild/${encodeURIComponent(batch)}/failures`, params: { after }, signal })
  },
  retryEmbeddingRebuildTarget(batch: string, id: string): Promise<MemoryEmbeddingQueueReceipt> {
    return request({
      url: `/api/memories/embeddings/rebuild/${encodeURIComponent(batch)}/targets/${encodeURIComponent(id)}`,
      method: 'POST',
    })
  },
  list(params: {
    kind: MemoryKind
    host_id?: string
    query?: string
    include_deleted?: boolean
    offset?: number
    limit?: number
  }, signal?: AbortSignal): Promise<MemoryList> {
    return request({ url: '/api/memories', params, signal })
  },
  read(id: string, signal?: AbortSignal): Promise<MemoryEntry> {
    return request({ url: `/api/memories/${encodeURIComponent(id)}`, signal })
  },
  save(id: string | undefined, input: MemoryInput, key: string): Promise<MemoryMutation> {
    return request({
      url: `/api/memories${id ? `/${encodeURIComponent(id)}` : ''}`,
      method: id ? 'PUT' : 'POST',
      data: input,
      headers: { 'Idempotency-Key': key },
    })
  },
  remove(entry: MemoryEntry, key: string): Promise<MemoryMutation> {
    return request({
      url: `/api/memories/${encodeURIComponent(entry.id)}`,
      method: 'DELETE',
      data: { version: entry.version },
      headers: { 'Idempotency-Key': key },
    })
  },
  restore(entry: MemoryEntry, key: string, revision?: string): Promise<MemoryMutation> {
    return request({
      url: `/api/memories/${encodeURIComponent(entry.id)}/restore`,
      method: 'POST',
      data: { version: entry.version, ...(revision ? { revision } : {}) },
      headers: { 'Idempotency-Key': key },
    })
  },
  history(id: string, signal?: AbortSignal): Promise<{ items: MemoryRevision[] }> {
    return request({ url: `/api/memories/${encodeURIComponent(id)}/history`, signal })
  },
  readers(id: string, signal?: AbortSignal): Promise<{ user_ids: string[] }> {
    return request({ url: `/api/memories/${encodeURIComponent(id)}/readers`, signal })
  },
  setReaders(entry: MemoryEntry, userIds: string[]): Promise<MemoryEntry> {
    return request({
      url: `/api/memories/${encodeURIComponent(entry.id)}/readers`,
      method: 'PUT',
      data: { version: entry.version, user_ids: userIds },
    })
  },
}
