<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watchEffect } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { locale, tr } from '@/i18n'
import {
  publicMonitorApi,
  type MonitorWallpapers,
  type PublicBoard,
  type PublicNodeDetail,
} from '@/apis/publicMonitor'
import { bytes } from '@/apis/monitoring'
import { formatNetworkRates } from '@/networkRates'
import { reportTime } from '@/publicMonitorMetrics'
import { usePublicMonitorPoll } from '@/usePublicMonitorPoll'
import BrandLogo from '@/components/BrandLogo.vue'
import AppIcon from '@/components/AppIcon.vue'
import HostIcon from '@/components/HostIcon.vue'
import PublicNodeMetrics from '@/components/PublicNodeMetrics.vue'
import PublicNodeCard from '@/components/PublicNodeCard.vue'
import PublicMonitorTrends from '@/components/PublicMonitorTrends.vue'
import '@/styles/public-monitor.css'

const route = useRoute()
const key = computed(() => String(route.params.key || ''))
const {
  value: board,
  updated,
  error,
  refresh,
} = usePublicMonitorPoll<PublicBoard | { node: PublicNodeDetail; wallpapers: MonitorWallpapers }>(
  () => key.value,
  async (signal) => {
    if (!key.value) return publicMonitorApi.overview(signal)
    return publicMonitorApi.detail(key.value, signal)
  },
  3000,
)
const node = computed(() => (board.value && 'node' in board.value ? board.value.node : undefined))
const overview = computed(() => (board.value && 'nodes' in board.value ? board.value : undefined))
const liveRates = computed(() => formatNetworkRates(overview.value?.totals))
const mobileMedia = window.matchMedia('(max-width: 900px)')
const mobile = ref(mobileMedia.matches)
function updateViewport() {
  mobile.value = mobileMedia.matches
}
onMounted(() => mobileMedia.addEventListener('change', updateViewport))
onBeforeUnmount(() => mobileMedia.removeEventListener('change', updateViewport))
const wallpaper = computed(() => {
  const id = board.value?.wallpapers[mobile.value ? 'mobile' : 'desktop']
  return id ? publicMonitorApi.wallpaper(id) : undefined
})
const uptime = computed(() => {
  const seconds = node.value?.uptime_seconds
  if (seconds === undefined) return '—'
  const minutes = Math.floor(Number(seconds) / 60)
  const fmt = (n: number, unit: string) =>
    new Intl.NumberFormat(locale.value, { style: 'unit', unit, unitDisplay: 'short' }).format(n)
  if (minutes >= 1440)
    return `${fmt(Math.floor(minutes / 1440), 'day')} ${fmt(Math.floor(minutes / 60) % 24, 'hour')}`
  if (minutes >= 60) return `${fmt(Math.floor(minutes / 60), 'hour')} ${fmt(minutes % 60, 'minute')}`
  return minutes ? fmt(minutes, 'minute') : fmt(Number(seconds), 'second')
})
watchEffect(() => {
  document.title = `${node.value?.name ?? tr('monitoring.public.title')} · OpsCairn`
})
</script>

<template>
  <div class="public-monitor" :class="{ 'with-wallpaper': wallpaper }">
    <header class="public-topbar">
      <div class="public-width">
        <RouterLink to="/status" class="public-brand" aria-label="OpsCairn"><BrandLogo /></RouterLink>
        <span class="public-title">{{ tr('monitoring.public.title') }}</span>
        <time v-if="updated" class="public-updated" :datetime="updated.toISOString()">
          {{
            tr('monitoring.public.updated', { time: updated.toLocaleTimeString(locale, { hour12: false }) })
          }}
        </time>
      </div>
    </header>
    <div v-if="wallpaper" class="public-wallpaper" aria-hidden="true">
      <img :src="wallpaper" alt="" />
    </div>
    <main class="public-width public-body">
      <div v-if="!board" class="board-message" :role="error ? 'alert' : 'status'">
        {{
          error === 'unavailable'
            ? tr('monitoring.public.unavailable')
            : error
              ? tr('monitoring.dashboardView.monitoringLoadFailed')
              : tr('common.collectionState.loading')
        }}
        <el-button v-if="error === 'failed'" @click="refresh">{{
          tr('common.collectionState.retry')
        }}</el-button>
        <RouterLink v-if="key && error" to="/status">{{ tr('monitoring.public.overview') }}</RouterLink>
      </div>
      <template v-else-if="node">
        <div class="board-hero detail-hero">
          <RouterLink to="/status" class="public-back"
            ><AppIcon name="arrowLeft" :size="15" />{{ tr('monitoring.public.overview') }}</RouterLink
          >
          <div class="node-identity">
            <HostIcon :icon-key="node.icon" framed />
            <h1>{{ node.name }}</h1>
            <span class="node-state" :class="{ online: node.online }">
              <span>{{ tr(node.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') }}</span>
            </span>
          </div>
          <dl class="node-facts">
            <div>
              <dt>{{ tr('monitoring.monitoringView.actionSystem') }}</dt>
              <dd>{{ node.system ?? '—' }}</dd>
            </div>
            <div>
              <dt>{{ tr('monitoring.monitoringView.yunXingShiZhang') }}</dt>
              <dd>{{ uptime }}</dd>
            </div>
            <div>
              <dt>{{ tr('monitoring.public.lastReport') }}</dt>
              <dd>{{ reportTime(node.reported_at) }}</dd>
            </div>
          </dl>
        </div>
        <PublicNodeMetrics :node="node" />
      </template>
      <template v-else-if="overview">
        <div class="board-hero">
          <h1>{{ tr('monitoring.public.overview') }}</h1>
        </div>
        <dl class="board-summary">
          <div class="summary-presence">
            <dt>{{ tr('monitoring.public.onlineTotal') }}</dt>
            <dd>
              <strong>{{ overview.totals.online }}</strong
              ><span>/ {{ overview.nodes.length }}</span>
            </dd>
            <div class="presence-track" aria-hidden="true">
              <i
                class="oc-chart-grow"
                :style="{
                  width:
                    (overview.nodes.length ? (overview.totals.online / overview.nodes.length) * 100 : 0) +
                    '%',
                }"
              />
            </div>
          </div>
          <div
            v-for="stat in [
              {
                label: tr('monitoring.public.traffic'),
                up: bytes(overview.totals.bytes_sent),
                down: bytes(overview.totals.bytes_recv),
              },
              {
                label: tr('monitoring.public.live'),
                up: liveRates.send,
                down: liveRates.receive,
              },
            ]"
            :key="stat.label"
            class="summary-traffic"
          >
            <dt>{{ stat.label }}</dt>
            <dd>
              <div>
                <span><b>↑</b> {{ tr('monitoring.public.upload') }}</span
                ><strong>{{ stat.up }}</strong>
              </div>
              <div>
                <span><b>↓</b> {{ tr('monitoring.public.download') }}</span
                ><strong>{{ stat.down }}</strong>
              </div>
            </dd>
          </div>
        </dl>
        <section>
          <div class="section-heading">
            <h2>{{ tr('monitoring.public.nodes') }}</h2>
          </div>
          <div v-if="overview.nodes.length" class="public-nodes">
            <PublicNodeCard v-for="item in overview.nodes" :key="item.key" :node="item" />
          </div>
          <p v-else class="board-message">{{ tr('monitoring.public.noNodes') }}</p>
        </section>
      </template>
      <PublicMonitorTrends
        v-if="key"
        v-show="node"
        :key="key"
        :node-key="key"
        :node="node"
        :revoked="error === 'unavailable'"
        @unavailable="refresh"
      />
    </main>
  </div>
</template>
