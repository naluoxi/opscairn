<script setup lang="ts">
import { computed } from 'vue'
import { locale, tr } from '@/i18n'
import type { PublicNodeDetail } from '@/apis/publicMonitor'
import { bytes, percent } from '@/apis/monitoring'
import { formatNetworkRates } from '@/networkRates'

const props = defineProps<{ node: PublicNodeDetail }>()
const rates = computed(() => formatNetworkRates(props.node))
const loadWindow = computed(() =>
  new Intl.NumberFormat(locale.value, { style: 'unit', unit: 'minute', unitDisplay: 'short' }).format(15),
)
const load = computed(() =>
  props.node.load
    ?.map((value) => value.toLocaleString(locale.value, { minimumFractionDigits: 2, maximumFractionDigits: 2 }))
    .join(' / '),
)
</script>

<template>
  <div class="detail-metrics">
    <dl class="detail-resources">
      <div data-public-metric="cpu">
        <dt>CPU</dt>
        <dd>{{ percent(node.cpu) }}</dd>
      </div>
      <div>
        <dt>Load <span class="load-window">1 / 5 / {{ loadWindow }}</span></dt>
        <dd>{{ load ?? '—' }}</dd>
      </div>
      <div
        v-for="item in [
          { key: 'memory', label: tr('monitoring.dashboardView.neiCun'), capacity: node.memory_capacity },
          { key: 'disk', label: tr('monitoring.dashboardView.ciPan'), capacity: node.disk_capacity },
        ]"
        :key="item.key"
        :data-public-metric="item.key"
      >
        <dt>{{ item.label }}</dt>
        <dd v-if="item.capacity" class="capacity-value">
          <span>{{ bytes(item.capacity.used) }}</span>
          <span class="capacity-total">/ {{ bytes(item.capacity.total) }}</span>
        </dd>
        <dd v-else>—</dd>
      </div>
    </dl>
    <table class="detail-network" :aria-label="tr('monitoring.public.network')">
      <thead>
        <tr>
          <td aria-hidden="true" />
          <th scope="col">{{ tr('monitoring.public.live') }}</th>
          <th scope="col">{{ tr('monitoring.public.traffic') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="item in [
            { up: true, label: tr('monitoring.public.upload'), speed: rates.send, total: node.bytes_sent },
            { up: false, label: tr('monitoring.public.download'), speed: rates.receive, total: node.bytes_recv },
          ]"
          :key="item.label"
        >
          <th scope="row">
            <b aria-hidden="true" :class="{ upload: item.up }">{{ item.up ? '↑' : '↓' }}</b>
            {{ item.label }}
          </th>
          <td>{{ item.speed }}</td>
          <td>{{ bytes(item.total) }}</td>
        </tr>
      </tbody>
    </table>
  </div>
</template>
