<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed } from 'vue'
import type { MemoryEntry, MemoryFactType } from '@/apis/memory'

const props = defineProps<{ entry: MemoryEntry; hostNames: Record<string, string> }>()
const visibleHosts = computed(() => (props.entry.related_host_ids ?? []).flatMap(id => props.hostNames[id] ? [props.hostNames[id]!] : []))
const hiddenHostCount = computed(() => (props.entry.related_host_ids?.length ?? 0) - visibleHosts.value.length)
const factLabels: Record<MemoryFactType, string> = {
  get fact() { return tr('memory.memoryEntryContent.shiShi') },
  get historical() { return tr('memory.memoryEntryContent.liShiJieLun') },
  get hypothesis() { return tr('memory.memoryEntryContent.daiVerifyTuiCe') },
}
</script>

<template>
  <section class="memory-content">
    <h3>{{ entry.summary }}</h3>
    <div class="memory-meta">
      <span>{{ factLabels[entry.fact_type] }}</span>
      <span v-if="entry.source?.kind === 'ai'">{{ tr('memory.memoryEntryContent.aiWeiHu') }}</span>
      <span v-else-if="entry.source?.kind === 'manual'">{{ tr('memory.memoryEntryContent.renGongWeiHu') }}</span>
      <span>{{ tr('memory.memoryEntryContent.version', { version: entry.version }) }}</span>
      <span v-if="entry.deleted_at" class="deleted">{{ tr('memory.memoryEntryContent.deleted') }}</span>
    </div>
    <p v-if="entry.body" class="memory-body">{{ entry.body }}</p>
    <div v-if="entry.related_host_ids?.length" class="related-hosts">
      <span class="oc-muted">{{ tr('memory.memoryEntryContent.guanLianAsset') }}</span>
      <span v-for="(name, index) in visibleHosts" :key="index">{{ name }}</span>
      <span v-if="hiddenHostCount">{{ tr('memory.memoryEntryContent.geBuKeJianAsset', { hiddenHostCount }) }}</span>
    </div>
    <dl class="memory-times">
      <dt>{{ tr('memory.memoryEntryContent.chuangJianTime') }}</dt>
      <dd>{{ new Date(entry.created_at).toLocaleString(locale) }}</dd>
      <dt>{{ tr('memory.memoryEntryContent.updatedAt') }}</dt>
      <dd>{{ new Date(entry.updated_at).toLocaleString(locale) }}</dd>
    </dl>
  </section>
</template>

<style scoped>
h3 {
  margin: 0;
  color: var(--oc-text);
  font-size: 15px;
  font-weight: 500;
  line-height: 1.8;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.memory-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 16px;
  margin-top: 10px;
  color: var(--oc-muted);
  font-size: 12px;
}
.memory-body {
  margin: 24px 0;
  color: var(--oc-text);
  font-size: 13px;
  line-height: 1.85;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.related-hosts {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 14px;
  margin-top: 24px;
  overflow-wrap: anywhere;
}
.memory-times {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: 9px 16px;
  margin: 24px 0 0;
  color: var(--oc-secondary);
  font-size: 12px;
}
dt {
  color: var(--oc-muted);
}
dd {
  margin: 0;
  overflow-wrap: anywhere;
}
.deleted {
  color: var(--el-color-danger);
}

@media (max-width: 600px) {
  .memory-meta,
  .memory-times {
    font-size: 13px;
  }

  .memory-body {
    font-size: 14px;
  }
}
</style>
