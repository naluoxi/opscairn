<script setup lang="ts">
import { computed } from 'vue'
import type { DashboardStorage } from '@/apis/dashboard'
import { bytes } from '@/apis/monitoring'
import { tr } from '@/i18n'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ usage?: DashboardStorage; failed: boolean }>()
const personal = computed(() => props.usage?.personal_space)
const usedRatio = computed(() => {
  const capacity = Number(personal.value?.capacity_bytes)
  return capacity > 0 ? Number(personal.value?.used_bytes ?? 0) / capacity : 0
})
</script>

<template>
  <section class="oc-panel dashboard-storage" aria-labelledby="dashboard-storage-title">
    <header>
      <h2 id="dashboard-storage-title">{{ tr('monitoring.dashboardView.storageUsage') }}</h2>
    </header>
    <dl v-if="usage">
      <div v-if="usage.database" class="storage-row">
        <dt><AppIcon name="database" :size="17" />{{ tr('monitoring.dashboardView.panelDatabase') }}</dt>
        <dd v-if="usage.database.used_bytes !== undefined">{{ bytes(usage.database.used_bytes) }}</dd>
        <dd v-else class="storage-status">{{ tr('monitoring.dashboardView.zanUnavailable') }}</dd>
      </div>
      <div v-if="personal" class="storage-row">
        <dt><AppIcon name="folder" :size="17" />{{ tr('navigation.app.personalSpace') }}</dt>
        <dd v-if="personal.state === 'ready'">
          {{ bytes(personal.used_bytes) }} <span>/ {{ bytes(personal.capacity_bytes) }}</span>
        </dd>
        <dd v-else class="storage-status">{{
          personal.state === 'disabled'
            ? tr('monitoring.dashboardView.personalSpaceDisabled')
            : tr('monitoring.dashboardView.zanUnavailable')
        }}</dd>
        <div v-if="personal.state === 'ready'" class="storage-meter" :class="{ exceeded: usedRatio > 1 }" aria-hidden="true">
          <i class="oc-chart-grow" :style="{ width: Math.min(usedRatio * 100, 100) + '%' }" />
        </div>
      </div>
    </dl>
    <p v-else class="storage-status" role="status">{{
      tr(failed ? 'monitoring.dashboardView.zanUnavailable' : 'common.collectionState.loading')
    }}</p>
  </section>
</template>

<style scoped>
.dashboard-storage {
  min-width: 0;
  padding: 16px 20px;
}

h2 {
  margin: 0 0 8px;
  font-size: 15px;
  font-weight: 650;
}

dl {
  margin: 0;
}

.storage-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 8px 12px;
  padding-block: 12px;
}

.storage-row + .storage-row {
  border-top: 1px solid var(--oc-border);
}

dt {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--oc-secondary);
  font-size: 13px;
  overflow-wrap: anywhere;
}

dt svg {
  flex: none;
  color: var(--oc-muted);
}

dd {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
  text-align: end;
  font-variant-numeric: tabular-nums;
}

dd span,
.storage-status {
  color: var(--oc-muted);
  font-size: 12px;
  font-weight: 400;
}

.storage-meter {
  grid-column: 1 / -1;
  height: 4px;
  border-radius: 2px;
  background: var(--oc-hover);
  overflow: hidden;
}

.storage-meter i {
  display: block;
  height: 100%;
  background: var(--oc-primary);
}

.storage-meter.exceeded i {
  background: var(--oc-danger);
}

@media (max-width: 600px) {
  .dashboard-storage {
    padding-inline: 14px;
  }
}
</style>
