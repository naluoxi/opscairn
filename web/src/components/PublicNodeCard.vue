<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { tr } from '@/i18n'
import type { PublicNode } from '@/apis/publicMonitor'
import { percent } from '@/apis/monitoring'
import { formatNetworkRates } from '@/networkRates'
import { reportTime, resourceMetrics } from '@/publicMonitorMetrics'
import HostIcon from './HostIcon.vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ node: PublicNode }>()
const rates = computed(() => formatNetworkRates(props.node))
</script>

<template>
  <RouterLink class="public-card" :data-public-node="node.key" :to="{ name: 'public-monitor', params: { key: node.key } }">
    <div class="node-heading">
      <HostIcon :icon-key="node.icon" framed />
      <h3>{{ node.name }}</h3>
      <span class="node-state" :class="{ online: node.online }">
        <span>{{ tr(node.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') }}</span>
      </span>
    </div>
    <div class="node-resources">
      <div v-for="metric in resourceMetrics" :key="metric.key" class="node-resource" :data-public-metric="metric.key">
        <span>{{ metric.label() }}</span>
        <strong>{{ percent(node[metric.key]) }}</strong>
        <div class="resource-track" aria-hidden="true">
          <i class="oc-chart-grow" :style="{ width: (node[metric.key] ?? 0) + '%', background: metric.color }" />
        </div>
      </div>
    </div>
    <div class="node-tail">
      <template v-if="node.online">
        <span :aria-label="tr('monitoring.public.upload')"><b>↑</b> {{ rates.send }}</span>
        <span :aria-label="tr('monitoring.public.download')"><b>↓</b> {{ rates.receive }}</span>
      </template>
      <span v-else
        >{{ tr('monitoring.public.lastReport') }}
        <time :datetime="node.reported_at">{{ reportTime(node.reported_at) }}</time></span
      >
      <AppIcon name="arrowRight" :size="16" />
    </div>
  </RouterLink>
</template>
