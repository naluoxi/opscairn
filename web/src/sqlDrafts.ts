import { tr } from '@/i18n'

import request from '@/utils/request'

export interface QueryDraft { id: string; title: string; sql: string; closed?: boolean }
export interface Drafts { tabs: QueryDraft[]; active: string }
export interface SavedDrafts extends Drafts { revision: number }

export function newDraftID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(12)), n => n.toString(16).padStart(2, '0')).join('')
}
export function loadDrafts(id: string, owner: string) {
  return request<SavedDrafts>({ url: `/api/databases/${id}/query-workspace`, params: { owner_id: owner } })
}
export function saveDrafts(id: string, owner: string, revision: number, drafts: Drafts) {
  return request<{ revision: number }>({ url: `/api/databases/${id}/query-workspace`, method: 'PUT',
    data: { ...drafts, owner_id: owner, revision } })
}

// Reconcile against the last acknowledged document, including deletes and renames.
// Divergent edits to the same field keep both versions as separate worksheets.
export function mergeDrafts(base: Drafts, local: Drafts, remote: Drafts): Drafts {
  const order = (d: Drafts) => d.tabs.map(t => t.id)
  const changedOrder = JSON.stringify(order(local)) !== JSON.stringify(order(base))
  const ids = new Set([...order(changedOrder ? local : remote), ...order(remote), ...order(local)])
  const tabs: QueryDraft[] = []
  for (const id of ids) {
    const before = base.tabs.find(t => t.id === id)
    const here = local.tabs.find(t => t.id === id)
    const there = remote.tabs.find(t => t.id === id)
    if (!here || !there) {
      const remaining = here ?? there
      if (remaining && (!before || before.sql !== remaining.sql || before.title !== remaining.title)) tabs.push({ ...remaining })
      continue
    }
    const conflicts = (['title', 'sql'] as const).some(k =>
      here[k] !== there[k] && here[k] !== before?.[k] && there[k] !== before?.[k])
    if (conflicts) {
      tabs.push({ ...here }, { ...there, id: newDraftID(), title: tr('database.sqlDrafts.otherDeviceTitle', { title: Array.from(there.title).slice(0, 24).join('') }) })
    } else {
      tabs.push({ id, title: here.title === before?.title ? there.title : here.title,
        sql: here.sql === before?.sql ? there.sql : here.sql,
        closed: !!here.closed === !!before?.closed ? there.closed : here.closed })
    }
  }
  const active = local.active === base.active ? remote.active : local.active
  return { tabs, active: tabs.some(t => !t.closed && t.id === active) ? active : (tabs.find(t => !t.closed)?.id ?? '') }
}
