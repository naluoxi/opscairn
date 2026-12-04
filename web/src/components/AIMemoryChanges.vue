<script setup lang="ts">
import { tr } from '@/i18n'
import type { AIMemoryChange, MemoryFactType } from '@/apis/memory'
import { memoryActionLabels, memoryKindLabels } from '@/ai/memoryChanges'
import AppIcon from './AppIcon.vue'

defineProps<{ changes: AIMemoryChange[] }>()

const factLabels: Record<MemoryFactType, string> = {
  get fact() { return tr('memory.aiMemoryChanges.shiShi') },
  get historical() { return tr('memory.aiMemoryChanges.liShiJieLun') },
  get hypothesis() { return tr('memory.aiMemoryChanges.daiVerifyTuiCe') },
}

function relatedHostsChanged(change: AIMemoryChange) {
  if (!change.before) return false
  const before = new Set(change.before.related_host_ids ?? [])
  const after = new Set(change.after.related_host_ids ?? [])
  return before.size !== after.size || [...before].some(id => !after.has(id))
}
</script>

<template>
  <section v-if="changes.length" class="memory-changes" :aria-label="tr('memory.aiMemoryChanges.benLunMemoryEdit')">
    <p class="changes-heading">{{ tr('memory.aiMemoryChanges.memoryEdit', { count: changes.length }) }}</p>
    <details
      v-for="change in changes"
      :key="`${change.id}:${change.version}`"
      class="memory-change"
    >
      <summary>
        <AppIcon name="chevronDown" :size="13" class="change-chevron" />
        <span class="change-caption">
          <span class="change-scope">{{ change.after.host_name || memoryKindLabels[change.kind] }}</span>
          <span :class="['change-action', change.action]">{{ memoryActionLabels[change.action] }}</span>
        </span>
        <span class="change-summary">{{ change.summary }}</span>
      </summary>
      <div class="change-snapshots">
        <div v-if="change.before" class="snapshot">
          <p class="snapshot-heading">{{ tr('memory.aiMemoryChanges.editQian') }}</p>
          <p class="snapshot-summary">{{ change.before.summary }}</p>
          <p v-if="change.before.body" class="snapshot-body">{{ change.before.body }}</p>
          <p v-if="change.before.fact_type !== change.after.fact_type" class="snapshot-state">{{ tr('memory.aiMemoryChanges.contentXingZhi', { factType: factLabels[change.before.fact_type] }) }}</p>
          <p v-if="relatedHostsChanged(change)" class="snapshot-state">{{ tr('memory.aiMemoryChanges.guanLianAssetGe', { count: change.before.related_host_ids?.length ?? 0 }) }}</p>
          <p v-if="change.before.deleted_at" class="snapshot-state">{{ tr('memory.aiMemoryChanges.deleted') }}</p>
        </div>
        <div class="snapshot">
          <p class="snapshot-heading">{{ change.action === 'created' ? tr('memory.aiMemoryChanges.xinZengContent') : tr('memory.aiMemoryChanges.editHou') }}</p>
          <p class="snapshot-summary">{{ change.after.summary }}</p>
          <p v-if="change.after.body && !change.after.deleted_at" class="snapshot-body">{{ change.after.body }}</p>
          <p v-if="change.before && change.before.fact_type !== change.after.fact_type" class="snapshot-state">{{ tr('memory.aiMemoryChanges.contentXingZhi', { factType: factLabels[change.after.fact_type] }) }}</p>
          <p v-if="relatedHostsChanged(change)" class="snapshot-state">{{ tr('memory.aiMemoryChanges.guanLianAssetYiDiaoZhengGe', { count: change.after.related_host_ids?.length ?? 0 }) }}</p>
          <p v-if="change.after.deleted_at" class="snapshot-state">{{ tr('memory.aiMemoryChanges.deleted') }}</p>
        </div>
      </div>
    </details>
  </section>
</template>

<style scoped>
.memory-changes {
  min-width: 0;
  font-size: 12px;
}
.changes-heading {
  margin: 0 0 7px;
  color: var(--oc-muted);
}
.memory-change + .memory-change {
  margin-top: 5px;
}
summary {
  display: grid;
  grid-template-columns: 13px minmax(0, 1fr);
  align-items: start;
  gap: 2px 8px;
  min-width: 0;
  color: var(--oc-secondary);
  line-height: 1.8;
  cursor: pointer;
  list-style: none;
}
summary:hover .change-scope,
summary:hover .change-chevron {
  color: var(--oc-text);
}
summary:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 2px;
}
summary::-webkit-details-marker {
  display: none;
}
.change-chevron {
  align-self: center;
  transform: rotate(-90deg);
}
.memory-change[open] .change-chevron {
  transform: rotate(0);
}
.change-caption {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0 8px;
}
.change-scope {
  overflow-wrap: anywhere;
}
.change-scope,
.snapshot-heading,
.snapshot-state {
  color: var(--oc-muted);
}
.change-summary {
  grid-column: 2;
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  min-width: 0;
  overflow: hidden;
  overflow-wrap: anywhere;
}
.memory-change[open] .change-summary {
  display: none;
}
.change-action {
  white-space: nowrap;
  color: var(--oc-primary);
}
.change-action.created,
.change-action.restored {
  color: var(--oc-success);
}
.change-action.deleted {
  color: var(--oc-danger);
}
.change-snapshots {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(260px, 100%), 1fr));
  gap: 14px;
  margin: 6px 0 10px 21px;
}
.snapshot {
  min-width: 0;
  padding-inline-start: 10px;
  border-inline-start: 1px solid var(--oc-border);
}
.snapshot p {
  margin: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.snapshot .snapshot-summary,
.snapshot .snapshot-body,
.snapshot .snapshot-state {
  margin-top: 6px;
}
.snapshot-summary {
  color: var(--oc-text);
}
.snapshot-body {
  line-height: 1.75;
}
</style>
