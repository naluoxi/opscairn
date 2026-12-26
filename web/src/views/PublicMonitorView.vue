<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useTemplateRef, watch, watchEffect } from 'vue'
import { useReveal } from '@/directives/reveal'
import { RouterLink } from 'vue-router'
import { locale, tr } from '@/i18n'
import { publicMonitorApi } from '@/apis/publicMonitor'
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

const { vReveal, fadeOut, cancelFade } = useReveal()
const body = useTemplateRef<HTMLElement>('body')
const topbar = useTemplateRef<HTMLElement>('topbar')
let origin: { key: string; top: number; scroll: number } | undefined

function nodePanel(id: string) {
  return body.value?.querySelector<HTMLElement>(`[data-public-node="${CSS.escape(id)}"]`) ?? undefined
}

function fadeBoard(sharedKey?: string) {
  if (!sharedKey || (key.value && origin?.key !== sharedKey)) return fadeOut()
  return fadeOut(true, () => {
    const panel = nodePanel(sharedKey)
    const box = panel?.getBoundingClientRect()
    const header = topbar.value?.getBoundingClientRect().bottom ?? 0
    if (box && box.bottom > header && box.top < window.innerHeight) return panel
  })
}

const { key, navigating, hidden, value: board, updated, error, refresh } = usePublicMonitorPoll(fadeBoard, cancelFade)
const node = computed(() => (board.value && 'node' in board.value ? board.value.node : undefined))
const overview = computed(() => (board.value && 'nodes' in board.value ? board.value : undefined))
const liveRates = computed(() => formatNetworkRates(overview.value?.totals))
watch(key, async (current, previous) => {
  if (!previous) {
    const box = nodePanel(current)?.getBoundingClientRect()
    origin = box && { key: current, top: box.top, scroll: window.scrollY }
  }
  await nextTick()
  if (current) return window.scrollTo(0, 0)
  // Anchor to the same node even if the list reorders or the grid reflows.
  const box = nodePanel(previous)?.getBoundingClientRect()
  if (origin && origin.key === previous && box) {
    const top = Math.min(origin.top, window.innerHeight - box.height)
    window.scrollTo(0, window.scrollY + box.top - top)
  } else {
    window.scrollTo(0, origin?.scroll ?? 0)
  }
  origin = undefined
})

const mobileMedia = window.matchMedia('(max-width: 900px)')
const mobile = ref(mobileMedia.matches)
function updateViewport() {
  mobile.value = mobileMedia.matches
}
const previousRestoration = window.history.scrollRestoration
onMounted(() => {
  // Back must not scroll the outgoing detail while the overview is still loading.
  window.history.scrollRestoration = 'manual'
  mobileMedia.addEventListener('change', updateViewport)
})
onBeforeUnmount(() => {
  window.history.scrollRestoration = previousRestoration
  mobileMedia.removeEventListener('change', updateViewport)
})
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
    <header ref="topbar" class="public-topbar">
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
    <main
      ref="body"
      v-reveal:page="{ key, ready: !!board || !!error }"
      class="public-width public-body"
      :aria-busy="navigating || (!board && !error)"
    >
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
      <div v-else-if="node" class="public-node-detail" :data-public-node="node.key">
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
      </div>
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
        :paused="hidden || !!error"
        @unavailable="refresh"
      />
    </main>
  </div>
</template>
