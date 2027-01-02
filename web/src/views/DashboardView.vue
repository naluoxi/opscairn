<script setup lang="ts">
import { useMediaQuery } from '@/utils/viewport'
import { useReveal } from '@/directives/reveal'
import { locale, tr } from '@/i18n'
import { computed, nextTick, onMounted, onUnmounted, ref, shallowRef, useTemplateRef } from 'vue'
import { RouterLink } from 'vue-router'
import { hostApi } from '@/apis/hosts'
import type { AlertEvent } from '@/apis/alerts'
import { assetStatusLabels, dashboardAlerts, matchesMonitor, monitorPanel, monitorState, useMonitorCard, type AssetState } from '@/composables/useMonitorTransition'
import { dashboardApi, type DashboardStorage, type DashboardTraffic } from '@/apis/dashboard'
import type { Host } from '@/apis/types'
import { formatNetworkRates, isNetworkRate } from '@/networkRates'
import { diskUsagePercent, percent } from '@/apis/monitoring'
import { alertEventValue, alertKindLabel } from '@/alertPresentation'
import AppIcon from '@/components/AppIcon.vue'
import HostIcon from '@/components/HostIcon.vue'
import CollectionState from '@/components/CollectionState.vue'
import DashboardAssetStatus from '@/components/DashboardAssetStatus.vue'
import DashboardStorageCard from '@/components/DashboardStorage.vue'
import DashboardTrafficCards from '@/components/DashboardTraffic.vue'

const dashboard = useTemplateRef<HTMLElement>('dashboard')
const assets = useTemplateRef<HTMLElement>('assets')
const compact = useMediaQuery('(max-width: 900px)')
const monitor = useMonitorCard()
const initial = monitor?.take()
const restore = initial?.restore
let firstHosts = initial?.hosts
let firstAlerts = initial?.alerts
const hosts = ref<Host[]>([])
const search = ref(restore?.search ?? '')
const statusFilter = ref(restore?.status)
const selectedStatus = ref(restore?.status)
const alignResults = ref(!!restore?.status)
const { vReveal, fadeOut, cancelFade } = useReveal()
const alertItems = shallowRef<AlertEvent[]>()
const alertsFailed = ref(false)
const alertHosts = shallowRef<Set<string>>()
const activeHostsFailed = ref(false)
const requests = initial?.controller ?? new AbortController()
let alertTimer: ReturnType<typeof setTimeout> | undefined
const loading = ref(true)
const failed = ref(false)
const updated = ref<Date>()
const trafficHistory = shallowRef<DashboardTraffic>()
const trafficFailed = ref(false)
const storageUsage = shallowRef<DashboardStorage>()
const storageFailed = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined
let trafficTimer: ReturnType<typeof setInterval> | undefined
const deployed = computed(() => hosts.value.filter(host => host.agent_id))
const online = computed(() => deployed.value.filter(host => host.online))
const assetStates = computed(() => {
  const counts = { healthy: 0, alerting: 0, offline: 0 }
  const byHost = new Map<string, AssetState>()
  for (const host of deployed.value) {
    const status = monitorState(host, alertHosts.value)
    if (!status) continue
    byHost.set(host.host_id, status)
    counts[status]++
  }
  return { counts, byHost }
})
const assetStatus = computed(() => {
  if (updated.value && assetStates.value.byHost.size === deployed.value.length) return assetStates.value.counts
})
const highestCPU = computed(() => {
  let highest: { host: Host; value: number } | undefined
  for (const host of online.value) {
    const value = host.latest_metric?.cpu_usage
    if (value === undefined || !Number.isFinite(value) || value < 0 || value > 100) continue
    if (!highest || value > highest.value) highest = { host, value }
  }
  return highest
})
const traffic = computed(() => {
  let receive: number | undefined
  let send: number | undefined
  for (const host of online.value) {
    const uplinks = host.latest_metric?.details?.network_uplinks
    if (isNetworkRate(uplinks?.recv_rate)) receive = (receive ?? 0) + uplinks.recv_rate
    if (isNetworkRate(uplinks?.send_rate)) send = (send ?? 0) + uplinks.send_rate
  }
  return formatNetworkRates({ recv_rate: receive, send_rate: send })
})
const filtered = computed(() =>
  deployed.value
    .filter(host => matchesMonitor(host, search.value, statusFilter.value, assetStates.value.byHost.get(host.host_id)))
    // Stable sort keeps the user's asset order within each connectivity state.
    .sort((a, b) => Number(b.online) - Number(a.online))
    .map(host => {
      const system = host.latest_metric?.details?.system
      return {
        host,
        address: host.address || system?.hostname,
        platform: [system?.platform || system?.os, system?.platform_version].filter(Boolean).join(' '),
        architecture: system?.architecture,
        rates: formatNetworkRates(host.latest_metric?.details?.network_uplinks),
      }
    }),
)
function shareRefresh(load: () => Promise<void>) {
  let pending: Promise<void> | undefined
  return () => pending ??= load().finally(() => { pending = undefined })
}

const refreshAlerts = shareRefresh(async () => {
  const result = firstAlerts ?? dashboardAlerts(requests.signal)
  firstAlerts = undefined
  const [events, active] = await result
  if (requests.signal.aborted) return
  alertsFailed.value = events.status === 'rejected'
  alertItems.value = events.status === 'fulfilled' ? events.value.items : undefined
  activeHostsFailed.value = active.status === 'rejected'
  alertHosts.value = active.status === 'fulfilled' ? new Set(active.value) : undefined
})

const refreshHosts = shareRefresh(async () => {
  try {
    const request = firstHosts ?? hostApi.list(requests.signal)
    firstHosts = undefined
    const result = await request
    if (requests.signal.aborted) return
    hosts.value = result
    failed.value = false
    updated.value = new Date()
  } catch {
    if (!requests.signal.aborted) failed.value = true
  } finally {
    loading.value = false
  }
})

const refreshTraffic = shareRefresh(async () => {
  try {
    const result = await dashboardApi.traffic(requests.signal)
    if (requests.signal.aborted) return
    trafficHistory.value = result
    trafficFailed.value = false
  } catch {
    if (requests.signal.aborted) return
    trafficHistory.value = undefined
    trafficFailed.value = true
  }
})

const refreshStorage = shareRefresh(async () => {
  try {
    const result = await dashboardApi.storage(requests.signal)
    if (requests.signal.aborted) return
    storageUsage.value = result
    storageFailed.value = false
  } catch {
    if (requests.signal.aborted) return
    storageUsage.value = undefined
    storageFailed.value = true
  }
})

function retryDashboard() {
  return Promise.all([refreshHosts(), refreshAlerts(), refreshTraffic(), refreshStorage()])
}

async function filterStatus(status?: AssetState) {
  const next = selectedStatus.value === status ? undefined : status
  selectedStatus.value = next
  if (next === statusFilter.value) cancelFade()
  else if (!await fadeOut()) return
  if (status === undefined) search.value = ''
  statusFilter.value = next
  if (!compact.value || !next) return
  // Keep the scroll range when clearing a filter on a short list.
  alignResults.value = true
  await nextTick()
  const section = assets.value
  const main = section?.closest('.app-main')
  if (!main || !section || selectedStatus.value !== next) return
  section.focus({ preventScroll: true })
  const top = main.scrollTop + section.getBoundingClientRect().top - main.getBoundingClientRect().top
  main.scrollTo({
    top: top - 12,
    behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth',
  })
}

function clearStatus() {
  assets.value?.focus({ preventScroll: true })
  void filterStatus(statusFilter.value)
}

async function poll() {
  await refreshHosts()
  if (!requests.signal.aborted) timer = setTimeout(poll, 3000)
}

async function pollAlerts() {
  await refreshAlerts()
  if (!requests.signal.aborted) alertTimer = setTimeout(pollAlerts, 30000)
}
onMounted(() => {
  const loaded = Promise.all([poll(), pollAlerts()])
  const main = dashboard.value?.closest('.app-main')
  if (restore && main) {
    // Anchor to the card even if the list reordered. Never override user input
    // while a slow refresh is still in flight.
    const scroll = main.scrollTop
    void loaded.then(async () => {
      await nextTick()
      if (requests.signal.aborted || main.scrollTop !== scroll ||
          search.value !== restore.search || selectedStatus.value !== restore.status) return
      const card = monitorPanel(main, restore.id)
      if (card) main.scrollTop += card.getBoundingClientRect().top - main.getBoundingClientRect().top - restore.offset
    })
  }
  void refreshTraffic()
  void refreshStorage()
  trafficTimer = setInterval(refreshTraffic, 60000)
})
onUnmounted(() => {
  requests.abort()
  clearTimeout(timer)
  clearTimeout(alertTimer)
  clearInterval(trafficTimer)
})
</script>

<template>
  <section ref="dashboard" class="oc-page dashboard">
    <el-alert
      v-if="failed && updated"
      :title="tr('monitoring.dashboardView.refreshFailedXianShiShangCiShuJu', { updated: updated.toLocaleTimeString(locale) })"
      type="error"
      :closable="false"
    />

    <div class="overview-stats oc-panel">
      <DashboardAssetStatus
        class="overview-metric"
        :counts="assetStatus"
        :failed="failed || (online.length > 0 && activeHostsFailed)"
        :selected="selectedStatus"
        @select="filterStatus"
      />
      <section class="overview-metric overview-cpu">
        <h2>{{ tr('monitoring.dashboardView.highestCPU') }}</h2>
        <RouterLink v-if="highestCPU" class="overview-cpu-link" :to="`/monitoring/${highestCPU.host.host_id}`">
          <strong class="overview-value">{{ percent(highestCPU.value) }}</strong>
          <AppIcon name="arrowRight" :size="17" />
          <span>{{ highestCPU.host.name }}</span>
        </RouterLink>
        <strong v-else class="overview-value">—</strong>
      </section>
      <section class="overview-metric overview-traffic">
        <h2>{{ tr('monitoring.dashboardView.liveRates') }}</h2>
        <div class="overview-rates">
          <div>
            <span><AppIcon name="arrowDown" :size="15" />{{ tr('monitoring.public.download') }}</span>
            <strong>{{ traffic.receive }}</strong>
          </div>
          <div>
            <span><AppIcon name="arrowUp" :size="15" />{{ tr('monitoring.public.upload') }}</span>
            <strong>{{ traffic.send }}</strong>
          </div>
        </div>
      </section>
    </div>

    <div class="dashboard-columns dashboard-traffic">
      <DashboardTrafficCards :history="trafficHistory" :hosts="hosts" :failed="trafficFailed" />
    </div>
    <div class="dashboard-columns">
      <section class="oc-panel dashboard-alerts" aria-labelledby="dashboard-alerts-title">
        <header>
          <h2 id="dashboard-alerts-title">{{ tr('navigation.app.alerts') }}</h2>
          <RouterLink class="oc-text-link" to="/alerts">
            {{ tr('monitoring.dashboardView.viewAllAlerts') }}
            <AppIcon name="arrowRight" :size="14" />
          </RouterLink>
        </header>
        <ul v-if="alertItems?.length" class="alert-preview">
          <li v-for="event in alertItems" :key="event.id">
            <RouterLink :to="{ path: '/alerts', query: { event: event.id } }">
              <AppIcon name="warning" :size="17" class="alert-preview-icon" />
              <div class="alert-preview-name">
                <strong>{{ event.host_name }}</strong>
                <span>{{ alertKindLabel(event.kind) }}</span>
              </div>
              <strong v-if="event.value !== null && event.value !== undefined" class="alert-preview-value">{{ alertEventValue(event) }}</strong>
              <time v-if="event.occurred_at" :datetime="event.occurred_at">
                {{ new Date(event.occurred_at).toLocaleString(locale, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) }}
              </time>
            </RouterLink>
          </li>
        </ul>
        <p v-else class="dashboard-alert-state" role="status">
          <AppIcon v-if="alertItems && !alertsFailed" name="shield" :size="20" class="dashboard-alert-empty-icon" />
          <span>{{
            tr(alertsFailed ? 'monitoring.dashboardView.zanUnavailable'
              : alertItems ? 'alerts.alertsView.zanWuJinXingZhongDeAlert' : 'common.collectionState.loading')
          }}</span>
        </p>
      </section>
      <DashboardStorageCard :usage="storageUsage" :failed="storageFailed" />
    </div>

    <section ref="assets" class="dashboard-assets" :class="{ 'align-results': alignResults || statusFilter }"
      :tabindex="compact ? -1 : undefined" aria-labelledby="dashboard-assets-title">
      <header class="dashboard-toolbar oc-list-toolbar">
        <div class="dashboard-asset-title">
          <h2 id="dashboard-assets-title">{{ tr('monitoring.dashboardView.assetCards') }}</h2>
          <span v-if="updated" class="oc-count" :aria-live="compact ? 'polite' : undefined"
            :aria-label="tr('monitoring.dashboardView.taiKeJianAsset', { count: filtered.length })">{{ filtered.length }}</span>
          <button v-if="compact && statusFilter" type="button" class="status-chip"
            :aria-label="tr('monitoring.dashboardView.qingChuShaiXuan') + ' ' + tr(assetStatusLabels[statusFilter])"
            @click="clearStatus">
            {{ tr(assetStatusLabels[statusFilter]) }}
            <AppIcon name="close" :size="14" />
          </button>
        </div>
        <el-input v-model="search" class="oc-search" clearable
          :aria-label="tr('monitoring.dashboardView.searchAssetNameHuoAddress')"
          :placeholder="tr('monitoring.dashboardView.searchAssetNameHuoAddress')">
          <template #prefix><AppIcon name="search" :size="16" /></template>
        </el-input>
      </header>
      <CollectionState
        v-reveal:content.change="{ key: statusFilter }"
        :clear-label="tr('monitoring.dashboardView.qingChuShaiXuan')"
        :loading="loading"
        :error="failed && !updated ? tr('monitoring.dashboardView.monitoringLoadFailed') : ''"
        :count="filtered.length"
        :searching="!!search || statusFilter !== undefined"
        :empty-text="tr('monitoring.dashboardView.zanWuKeJianAsset')"
        @retry="retryDashboard"
        @clear="filterStatus()"
      >
        <div v-loading="loading" class="monitor-grid">
          <RouterLink
            v-for="{ host, rates, address, platform, architecture } in filtered"
            :key="host.host_id"
            :to="`/monitoring/${host.host_id}`"
            :data-monitor-id="host.host_id"
            @click.capture="monitor?.select($event, host.host_id, search, statusFilter)"
            :aria-label="tr('monitoring.dashboardView.chaKanMonitoringXiangQing', { name: host.name, description: tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') })"
            :title="tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline')"
            :class="['monitor-card', { stale: !host.online, 'no-sample': !host.latest_metric }]"
          >
            <div class="monitor-card-heading">
              <HostIcon :icon-key="host.icon_key" framed />
              <div>
                <span class="monitor-name">{{ host.name }}</span>
                <span v-if="address" class="oc-cell-secondary">{{ address }}</span>
              </div>
              <span class="monitor-card-status">
                <span v-if="alertHosts?.has(host.host_id)" class="monitor-alert">{{ tr('monitoring.dashboardView.alertZhong') }}</span>
                <span class="monitor-connection" :class="{ online: host.online }">
                  {{ tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') }}
                </span>
              </span>
            </div>
            <template v-if="host.latest_metric">
              <span v-if="!host.online && host.last_seen_at" class="oc-cell-secondary">{{ tr('monitoring.dashboardView.zuiHouZaiXian', { date: new Date(host.last_seen_at).toLocaleString(locale) }) }}</span>
              <div v-if="platform || architecture" class="monitor-platform">
                {{ platform }}
                <span v-if="architecture">{{ architecture }}</span>
              </div>
              <div class="resource-list">
                <div
                  v-for="metric in [
                    { name: 'CPU', value: host.latest_metric.cpu_usage },
                    { name: tr('monitoring.dashboardView.neiCun'), value: host.latest_metric.memory_usage },
                    {
                      name: tr('monitoring.dashboardView.ciPan'),
                      value: diskUsagePercent(host.latest_metric.details?.disks) ?? host.latest_metric.disk_usage,
                    },
                  ]"
                  :key="metric.name"
                  class="resource-row"
                >
                  <span>{{ metric.name }}</span>
                  <el-progress
                    class="oc-chart-meter"
                    :percentage="Math.max(0, Math.min(100, metric.value))"
                    :show-text="false"
                    :stroke-width="5"
                    :color="metric.value > 90 ? '#c57654' : '#4b82c6'"
                  />
                  <strong>{{ percent(metric.value) }}</strong>
                </div>
              </div>
              <div class="monitor-extra">
                <span :title="tr('monitoring.dashboardView.yiConfirmShangLianJieShouSuLu')">↓ {{ rates.receive }}</span>
                <span :title="tr('monitoring.dashboardView.yiConfirmShangLianFaSongSuLu')">↑ {{ rates.send }}</span>
                <span>{{ tr('monitoring.dashboardView.jinCheng', { description: host.latest_metric.details?.process_count ?? '—' }) }}</span>
              </div>
            </template>
            <p v-else class="no-monitor">{{ tr('monitoring.dashboardView.zanWuMonitoringCaiYang') }}</p>
          </RouterLink>
        </div>
      </CollectionState>
    </section>
  </section>
</template>

<style scoped>
.dashboard {
  display: grid;
  gap: 20px;
}

.overview-stats {
  --overview-divider-inset: 24px;
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, .78fr) minmax(0, 1.42fr);
  background: color-mix(in srgb, var(--oc-bg) 62%, var(--oc-surface));
}

.overview-metric {
  min-width: 0;
  padding: 13px 19px 14px;
}

.overview-metric + .overview-metric {
  position: relative;
}

.overview-metric + .overview-metric::before {
  content: '';
  position: absolute;
  inset-block: var(--overview-divider-inset);
  inset-inline-start: 0;
  border-inline-start: 1px solid var(--oc-border);
  pointer-events: none;
}

.overview-metric h2 {
  margin: 0 0 6px;
  color: var(--oc-secondary);
  font-size: 12px;
  font-weight: 550;
}

.overview-value {
  color: var(--oc-text);
  font-size: 29px;
  font-weight: 650;
  line-height: 1.15;
  letter-spacing: -0.035em;
  font-variant-numeric: tabular-nums;
}

.overview-cpu-link {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 1px 6px;
  color: var(--oc-secondary);
  text-decoration: none;
}

.overview-cpu-link span {
  grid-column: 1 / -1;
  overflow-wrap: anywhere;
  font-size: 12px;
}

.overview-cpu-link:hover,
.overview-cpu-link:focus-visible {
  color: var(--oc-action-ink);
}

.overview-cpu-link:hover span,
.overview-cpu-link:focus-visible span {
  text-decoration: underline;
}

.overview-rates {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px 14px;
}

.overview-rates span {
  display: flex;
  align-items: center;
  gap: 4px;
  color: var(--oc-secondary);
  font-size: 12px;
}

.overview-rates > div:first-child svg {
  color: var(--oc-primary);
}

.overview-rates > div:last-child svg {
  color: var(--oc-success);
}

.overview-rates strong {
  display: block;
  margin-top: 3px;
  font-size: 19px;
  font-weight: 620;
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}

.dashboard-columns {
  display: grid;
  grid-template-columns: minmax(0, 2fr) minmax(270px, 1fr);
  /* Reserve the alert preview and storage rows even when stacked. */
  grid-auto-rows: minmax(160px, auto);
  gap: 16px;
}

.dashboard-traffic {
  /* Reserve the wide chart, including the mean/peak selector. */
  grid-auto-rows: minmax(336px, auto);
}

.dashboard-alerts {
  min-width: 0;
  padding: 16px 20px;
}

.dashboard-alerts header {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: baseline;
  gap: 4px 12px;
}

.dashboard-alerts h2,
.dashboard-asset-title h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 650;
}

.dashboard-alerts header a {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
}

.alert-preview {
  margin: 8px -7px -6px;
  padding: 0;
  list-style: none;
}

.alert-preview a {
  display: grid;
  grid-template-columns: 18px minmax(0, 1fr) auto auto;
  gap: 6px 12px;
  align-items: center;
  padding: 8px 7px;
  border-radius: var(--oc-radius-control);
  color: var(--oc-text);
  font-size: 12px;
  text-decoration: none;
}

.alert-preview a:hover {
  background: var(--oc-hover);
}

.alert-preview a:focus-visible {
  outline-offset: -2px;
}

.alert-preview-icon,
.alert-preview-value {
  color: var(--oc-danger);
}

.alert-preview-name {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 9px;
  font-size: 12px;
  overflow-wrap: anywhere;
}

.alert-preview-name span,
.alert-preview time,
.dashboard-alert-state {
  color: var(--oc-muted);
  font-size: 12px;
}

.dashboard-alerts:has(.dashboard-alert-empty-icon) {
  display: flex;
  flex-direction: column;
}

.dashboard-alert-state:has(> .dashboard-alert-empty-icon) {
  display: flex;
  flex: 1;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 4px;
  /* The icon and gap use the previous paragraph's 24px of margins. */
  margin: 0;
  text-align: center;
}

.alert-preview time {
  grid-column: 4;
  text-align: end;
  font-variant-numeric: tabular-nums;
}

.dashboard-toolbar {
  display: flex;
  flex-wrap: wrap;
  gap: 10px 14px;
  align-items: center;
  margin-bottom: 12px;
}

.dashboard-asset-title {
  display: flex;
  flex: 1;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 4px 10px;
}

.dashboard-asset-title h2 {
  font-size: 17px;
  scroll-margin-top: 10px;
}

.dashboard-asset-title .oc-count {
  color: var(--oc-muted);
  font-size: 12px;
}

.monitor-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 320px), 1fr));
  gap: 18px;
}

.monitor-card {
  container: monitor-card / inline-size;
  display: block;
  border: 1px solid var(--oc-border);
  border-radius: 8px;
  background: var(--oc-surface);
  padding: 20px;
  min-width: 0;
  color: var(--oc-text);
  text-decoration: none;
}

.monitor-card:hover {
  border-color: var(--oc-primary);
}

.monitor-card:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 3px;
}

.monitor-card.stale {
  border-color: var(--oc-danger);
  box-shadow: 0 2px 10px #b5484329;
}

.monitor-card.stale:hover {
  box-shadow: 0 3px 14px #b5484340;
}

.monitor-card-heading {
  display: flex;
  align-items: center;
  gap: 10px;
}

.monitor-card-heading > div {
  flex: 1;
  min-width: 0;
}

.monitor-card-status {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  align-self: flex-start;
  flex-shrink: 0;
  gap: 2px 8px;
  max-width: 50%;
  font-size: 12px;
  line-height: 17px;
  text-align: right;
}

.monitor-alert {
  color: var(--el-color-danger);
}

.monitor-connection {
  color: var(--oc-muted);
}

.monitor-connection.online {
  color: var(--oc-success);
}

.monitor-name {
  display: block;
  width: fit-content;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 14px;
  font-weight: 600;
  line-height: 1.5;
  text-decoration: none;
  color: var(--oc-text);
}

.monitor-platform {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  overflow-wrap: anywhere;
  justify-content: space-between;
  color: var(--oc-muted);
  margin: 20px 0;
  font-size: 11px;
}

.resource-list {
  display: grid;
  grid-template-columns: fit-content(34%) minmax(0, 1fr) max-content;
  gap: 14px 12px;
  font-size: 12px;
  margin: 14px 0;
}

.resource-row {
  display: grid;
  grid-column: 1 / -1;
  grid-template-columns: subgrid;
  align-items: center;
}

.resource-row > span {
  min-width: 0;
  overflow-wrap: anywhere;
  color: var(--oc-secondary);
}

.resource-row .el-progress {
  min-width: 0;
}

.resource-row strong {
  text-align: right;
  white-space: nowrap;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}

@container monitor-card (max-width: 260px) {
  .resource-list {
    grid-template-columns: minmax(0, 1fr) max-content;
  }

  .resource-row {
    row-gap: 6px;
  }

  .resource-row .el-progress {
    grid-column: 1 / -1;
    grid-row: 2;
  }
}

.monitor-extra {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  gap: 8px;
  font-size: 11px;
  color: var(--oc-secondary);
  margin-top: 22px;
}

.monitor-card.no-sample {
  align-self: start;
}
.no-monitor {
  margin: 12px 0 0;
  color: var(--oc-muted);
  font-size: 12px;
}

.stale .resource-row {
  opacity: 0.55;
}

@media (min-width: 761px) and (pointer: fine) {
  .overview-metric {
    display: grid;
    grid-template-rows: auto 1fr;
    row-gap: 6px;
  }

  .overview-metric h2 {
    margin-bottom: 0;
  }

  .overview-metric > :not(h2) {
    align-self: center;
  }
}

@media (max-width: 900px) {
  /* Leave room to align even one match below the 56px header, with 12px above and 20px below. */
  .dashboard-assets.align-results {
    min-height: calc(100dvh - 88px - env(safe-area-inset-top) - env(safe-area-inset-bottom));
  }

  .dashboard-asset-title {
    align-items: center;
    min-height: 44px;
  }

  .status-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 44px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--oc-radius-control);
    color: var(--oc-primary);
    background: var(--oc-selected);
    font-size: 13px;
    cursor: pointer;
  }

  .dashboard-columns {
    grid-template-columns: minmax(0, 1fr);
    gap: 14px;
  }
}

@media (max-width: 760px) {
  .dashboard {
    gap: 16px;
  }

  .overview-stats {
    --overview-divider-inset: 20px;
  }

  .overview-metric {
    padding-inline: 12px;
  }

  .monitor-card {
    padding: 16px;
  }

  .monitor-name,
  .monitor-card-heading .oc-cell-secondary {
    overflow: visible;
    overflow-wrap: anywhere;
    white-space: normal;
  }

  .monitor-card-heading {
    align-items: flex-start;
  }
}

@media (max-width: 600px) {
  .dashboard-traffic {
    /* The chart legend wraps below the touch controls on narrow screens. */
    grid-template-rows: minmax(356px, auto) minmax(360px, auto);
  }

  .overview-stats {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .overview-value {
    font-size: 25px;
  }

  .overview-stats .overview-traffic {
    grid-column: 1 / -1;
    border-top: 1px solid var(--oc-border);
  }

  .overview-stats .overview-traffic::before {
    display: none;
  }

  .overview-rates strong {
    font-size: 16px;
  }

  .dashboard-alerts {
    padding-inline: 14px;
  }

  .dashboard-alerts .alert-preview-name {
    display: grid;
  }

  .alert-preview a {
    gap: 4px 8px;
  }

  .alert-preview time {
    font-size: 11px;
  }

  .dashboard-toolbar .oc-search {
    flex-basis: 100%;
    max-width: none;
  }
}
</style>
