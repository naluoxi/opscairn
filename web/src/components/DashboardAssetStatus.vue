<script setup lang="ts">
import { computed } from 'vue'
import { tr } from '@/i18n'

const states = [
  { key: 'healthy', label: 'monitoring.dashboardView.healthyOnline' },
  { key: 'alerting', label: 'monitoring.dashboardView.alertZhong' },
  { key: 'offline', label: 'monitoring.dashboardView.offline' },
] as const
type AssetState = typeof states[number]['key']

const props = defineProps<{
  counts?: Record<AssetState, number>
  failed: boolean
  selected?: AssetState
}>()
defineEmits<{ select: [status: AssetState] }>()

const total = computed(() => props.counts ? props.counts.healthy + props.counts.alerting + props.counts.offline : 0)
const ring = computed(() => {
  if (!props.counts || !total.value) return
  const healthyEnd = 100 * props.counts.healthy / total.value
  const alertEnd = 100 * (props.counts.healthy + props.counts.alerting) / total.value
  return `conic-gradient(var(--asset-healthy) 0% ${healthyEnd}%, var(--asset-alerting) ${healthyEnd}% ${alertEnd}%, var(--asset-offline) ${alertEnd}% 100%)`
})
</script>

<template>
  <section class="dashboard-asset-status" aria-labelledby="dashboard-asset-status-title">
    <h2 id="dashboard-asset-status-title">{{ tr('monitoring.dashboardView.assetStatus') }}</h2>
    <div v-if="counts && total" class="asset-status-summary">
      <div class="asset-status-ring">
        <div class="asset-status-arc oc-chart-sweep" :style="{ background: ring }" aria-hidden="true" />
        <strong>
          <span aria-hidden="true">{{ total }}</span>
          <span class="oc-visually-hidden">{{ tr('monitoring.dashboardView.deployedCount', { count: total }) }}</span>
        </strong>
      </div>
      <ul class="asset-status-counts">
        <li v-for="state in states" :key="state.key">
          <button
            type="button"
            :class="['asset-status-filter', 'asset-status-' + state.key]"
            :aria-pressed="selected === state.key"
            @click="$emit('select', state.key)"
          >
            <span>{{ tr(state.label) }}</span>
            <strong>{{ counts[state.key] }}</strong>
          </button>
        </li>
      </ul>
    </div>
    <p v-else class="asset-status-message" role="status">{{
      tr(counts ? 'monitoring.dashboardView.noDeployedAgents'
        : failed ? 'monitoring.dashboardView.zanUnavailable' : 'common.collectionState.loading')
    }}</p>
  </section>
</template>

<style scoped>
.dashboard-asset-status {
  --asset-healthy: var(--oc-success);
  --asset-alerting: #d8a62c;
  --asset-offline: #98a4b4;
}

h2 {
  margin: 0;
  color: var(--oc-secondary);
  font-size: 12px;
  font-weight: 550;
}

.asset-status-summary {
  display: grid;
  grid-template-columns: 72px minmax(0, 1fr);
  align-items: center;
  gap: 14px;
  max-width: 230px;
  margin-top: 7px;
}

.asset-status-ring {
  position: relative;
  display: grid;
  aspect-ratio: 1;
  place-items: center;
  font-variant-numeric: tabular-nums;
}

.asset-status-arc {
  position: absolute;
  inset: 0;
  border-radius: 50%;
  --oc-ring-mask: radial-gradient(closest-side, transparent calc(100% - 9px), black calc(100% - 8px));
}

.asset-status-ring strong {
  font-size: 22px;
  font-weight: 650;
}

.asset-status-counts {
  margin: 0;
  padding: 0;
  list-style: none;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.asset-status-filter {
  --status-inline-padding: 4px;
  position: relative;
  display: grid;
  grid-template-columns: 7px minmax(0, 1fr) auto;
  align-items: center;
  gap: 6px;
  width: 100%;
  min-height: 24px;
  border: 0;
  border-radius: 4px;
  padding: 3px var(--status-inline-padding);
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  text-align: start;
  overflow-wrap: anywhere;
  cursor: pointer;
}

.asset-status-filter::before {
  content: '';
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background-color: var(--asset-status-color);
  transition: background-color 160ms ease;
}

.asset-status-filter > span {
  color: var(--asset-status-label-color, inherit);
  transform: skewX(var(--asset-status-label-skew, 0deg));
  transition: color 160ms ease, transform 160ms ease;
}

.asset-status-filter::after {
  position: absolute;
  inset-inline: var(--status-inline-padding);
  /* The one-pixel rule sits half a pixel below the row midpoint. */
  top: 50%;
  height: 1px;
  content: '';
  background-color: var(--oc-muted);
  pointer-events: none;
  transform: translate3d(0, 0, 0) scaleX(var(--asset-status-strike, 0));
  transform-origin: left center;
  transition: transform 160ms ease;
}

.asset-status-healthy {
  --asset-status-color: var(--asset-healthy);
}

.asset-status-alerting {
  --asset-status-color: var(--asset-alerting);
}

.asset-status-offline {
  --asset-status-color: var(--asset-offline);
}

.asset-status-counts:has([aria-pressed="true"]) .asset-status-filter[aria-pressed="false"] {
  --asset-status-color: color-mix(in srgb, var(--oc-muted) 80%, var(--oc-bg));
  --asset-status-label-color: var(--oc-muted);
  --asset-status-label-skew: -12deg;
  --asset-status-strike: 1;
}

.asset-status-filter strong {
  color: var(--oc-text);
  font-weight: 650;
}

.asset-status-message {
  /* Match the three status filters before the host counts arrive. */
  display: flex;
  align-items: center;
  min-height: 72px;
  margin: 7px 0 0;
  color: var(--oc-muted);
  font-size: 12px;
}

@media (hover: hover) {
  .asset-status-filter:hover {
    color: var(--oc-action-ink);
    background: var(--oc-selected);
  }
}

@media (prefers-reduced-motion: reduce) {
  .asset-status-filter::before,
  .asset-status-filter::after,
  .asset-status-filter > span {
    transition: none;
  }
}

@media (min-width: 761px) and (pointer: fine) {
  .asset-status-summary,
  .asset-status-message {
    align-self: center;
    margin-top: 0;
  }

  .asset-status-summary {
    grid-template-columns: 60px minmax(0, 1fr);
  }

  .asset-status-message {
    min-height: 60px;
  }

  .asset-status-ring strong {
    font-size: 20px;
  }

  .asset-status-filter {
    min-height: 20px;
    padding-block: 1px;
  }
}

@media (max-width: 760px) {
  .asset-status-summary {
    grid-template-columns: 56px minmax(0, 1fr);
    gap: 8px;
  }

  .asset-status-filter {
    gap: 4px;
  }

  .asset-status-ring strong {
    font-size: 18px;
  }
}
</style>
