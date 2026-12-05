<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { hostApi } from '@/apis/hosts'
import { alertsApi } from '@/apis/alerts'
import type { Host } from '@/apis/types'
import { formatNetworkRates, isNetworkRate } from '@/networkRates'
import { diskUsagePercent, percent } from '@/apis/monitoring'
import AppIcon from '@/components/AppIcon.vue'
import HostIcon from '@/components/HostIcon.vue'
import CollectionState from '@/components/CollectionState.vue'

const hosts = ref<Host[]>([])
const search = ref('')
const offlineOnly = ref(false)
const activeAlerts = ref<string>()
const alertsFailed = ref(false)
const alertHosts = ref(new Set<string>())
const alertRequest = new AbortController()
let alertTimer: ReturnType<typeof setTimeout> | undefined
const loading = ref(true)
const failed = ref(false)
const updated = ref<Date>()
let timer: ReturnType<typeof setTimeout> | undefined
let stopped = false
const deployed = computed(() => hosts.value.filter(host => host.agent_id))
const online = computed(() => deployed.value.filter(host => host.online))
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
    .filter((host) =>
      `${host.name} ${host.address}`.toLowerCase().includes(search.value.toLowerCase()),
    )
    .filter(host => !offlineOnly.value || !host.online)
    .sort((a, b) => rank(a) - rank(b))
    .map(host => ({ host, rates: formatNetworkRates(host.latest_metric?.details?.network_uplinks) })),
)
function rank(host: Host) {
  const connectionRank = host.online ? 0 : 2
  return connectionRank + (alertHosts.value.has(host.host_id) ? 0 : 1)
}
async function refreshAlerts() {
  try {
    const page = await alertsApi.events({ state: 'active', limit: 50 }, alertRequest.signal)
    if (stopped) return
    alertsFailed.value = false
    alertHosts.value = new Set(page.items.map(item => item.host_id))
    activeAlerts.value = String(page.items.length) + (page.next_before_id ? '+' : '')
  } catch {
    if (stopped) return
    alertsFailed.value = true
    activeAlerts.value = undefined
    alertHosts.value.clear()
  } finally {
    if (!stopped) alertTimer = setTimeout(refreshAlerts, 30000)
  }
}

async function refresh() {
  try {
    hosts.value = await hostApi.list()
    failed.value = false
    updated.value = new Date()
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

async function poll() {
  await refresh()
  if (!stopped) timer = setTimeout(poll, 3000)
}
onMounted(() => {
  void poll()
  void refreshAlerts()
})
onUnmounted(() => {
  stopped = true
  clearTimeout(timer)
  clearTimeout(alertTimer)
  alertRequest.abort()
})
</script>

<template>
  <section class="oc-page">
    <el-alert
      v-if="failed && updated"
      :title="tr('monitoring.dashboardView.refreshFailedXianShiShangCiShuJu', { updated: updated.toLocaleTimeString(locale) })"
      type="error"
      :closable="false"
    />
    <div class="overview-stats">
      <RouterLink to="/alerts">
        <span>{{ tr('monitoring.dashboardView.jinXingZhongDeAlertShiJian') }}</span>
        <strong v-if="alertsFailed" class="stat-unavailable">{{ tr('monitoring.dashboardView.zanUnavailable') }}</strong>
        <strong v-else :class="{ danger: activeAlerts && activeAlerts !== '0' }">{{ activeAlerts ?? '—' }}</strong>
      </RouterLink>
      <button type="button" :aria-pressed="offlineOnly" :title="tr('monitoring.dashboardView.showOfflineOnly')" @click="offlineOnly = !offlineOnly">
        <span>{{ tr('monitoring.dashboardView.onlineDeployed') }}</span>
        <strong>{{ updated ? `${online.length}/${deployed.length}` : '—' }}</strong>
      </button>
      <div class="overview-traffic">
        <span>{{ tr('monitoring.dashboardView.trafficOverview') }}</span>
        <div class="overview-rates">
          <strong>
            <span class="oc-visually-hidden">{{ tr('monitoring.dashboardView.yiConfirmShangLianJieShouSuLu') }}</span>
            <span aria-hidden="true">↓</span> {{ traffic.receive }}
          </strong>
          <strong>
            <span class="oc-visually-hidden">{{ tr('monitoring.dashboardView.yiConfirmShangLianFaSongSuLu') }}</span>
            <span aria-hidden="true">↑</span> {{ traffic.send }}
          </strong>
        </div>
      </div>
    </div>
    <div class="dashboard-toolbar oc-list-toolbar">
      <el-input v-model="search" class="oc-search" clearable :placeholder="tr('monitoring.dashboardView.searchAssetNameHuoAddress')">
        <template #prefix><AppIcon name="search" :size="16" /></template>
      </el-input>
      <div class="dashboard-summary">
        <span v-if="updated" class="oc-count">{{ tr('monitoring.dashboardView.taiKeJianAsset', { count: filtered.length }) }}</span>
        <div class="dashboard-status">
          <span class="dashboard-sampling">
            <span class="status-light" :class="{ stale: failed }" aria-hidden="true" />
            {{ failed ? tr('monitoring.dashboardView.refreshFailed') : tr('monitoring.dashboardView.value3MiaoCaiYang') }}
          </span>
          <time v-if="updated" :datetime="updated.toISOString()"
            :title="updated.toLocaleString(locale, { dateStyle: 'full', timeStyle: 'long' })">
            {{ updated.toLocaleString(locale, { dateStyle: 'short', timeStyle: 'medium' }) }}
          </time>
        </div>
      </div>
      <el-button class="dashboard-refresh" :loading="loading" @click="refresh">
        <template #icon>
          <AppIcon name="refresh" :size="15" />
        </template>
        {{ tr('monitoring.dashboardView.refresh') }}
      </el-button>
    </div>
    <CollectionState :clear-label="tr('monitoring.dashboardView.qingChuShaiXuan')" :loading="loading" :error="failed && !updated ? tr('monitoring.dashboardView.monitoringLoadFailed') : ''" :count="filtered.length" :searching="!!search || offlineOnly" :empty-text="tr('monitoring.dashboardView.zanWuKeJianAsset')" @retry="refresh" @clear="search = ''; offlineOnly = false">
      <div v-loading="loading" class="monitor-grid">
        <RouterLink
          v-for="{ host, rates } in filtered"
          :key="host.host_id"
          :to="`/monitoring/${host.host_id}`"
          :aria-label="tr('monitoring.dashboardView.chaKanMonitoringXiangQing', { name: host.name, description: tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') })"
          :title="tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline')"
          :class="['monitor-card', { stale: !host.online, 'no-sample': !host.latest_metric }]"
        >
          <div class="monitor-card-heading">
            <HostIcon :icon-key="host.icon_key" framed />
            <div>
              <span class="monitor-name">{{ host.name }}</span>
              <span class="oc-cell-secondary">
                {{ host.address || host.latest_metric?.details?.system?.hostname || tr('monitoring.dashboardView.weiSettingsAddress') }}
              </span>
            </div>
            <span class="monitor-card-status">
              <span v-if="alertHosts.has(host.host_id)" class="monitor-alert">{{ tr('monitoring.dashboardView.alertZhong') }}</span>
              <span class="monitor-connection" :class="{ online: host.online }">
                {{ tr(host.online ? 'monitoring.dashboardView.online' : 'monitoring.dashboardView.offline') }}
              </span>
            </span>
          </div>
          <template v-if="host.latest_metric">
            <span v-if="!host.online && host.last_seen_at" class="oc-cell-secondary">{{ tr('monitoring.dashboardView.zuiHouZaiXian', { date: new Date(host.last_seen_at).toLocaleString(locale) }) }}</span>
            <div class="monitor-platform">
              {{
                host.latest_metric.details?.system?.platform ||
                host.latest_metric.details?.system?.os ||
                tr('monitoring.dashboardView.systemInformationDaiCaiJi')
              }}
              {{ host.latest_metric.details?.system?.platform_version }}
              <span>{{ host.latest_metric.details?.system?.architecture }}</span>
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
</template>

<style scoped>
.dashboard-summary,
.dashboard-status {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
  min-width: 0;
}

.dashboard-status {
  color: var(--oc-muted);
  font-size: 11px;
}

.dashboard-summary {
  flex: 1;
}

.dashboard-sampling {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.status-light {
  flex: none;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--oc-success);
}

.status-light.stale {
  background: var(--oc-muted);
}

.overview-stats {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr)) minmax(0, 1.4fr);
  background: var(--oc-surface);
  border: 1px solid var(--oc-border);
  border-radius: 8px;
  padding: 24px 0;
  margin-bottom: 24px;
}

.overview-stats > * {
  padding: 0 26px;
  border-right: 1px solid var(--oc-border);
}

.overview-stats > div:last-child {
  border: 0;
}

.overview-stats > * > span {
  display: block;
  margin-bottom: 10px;
  color: var(--oc-muted);
  font-size: 12px;
}

.overview-stats strong {
  font-size: 26px;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}

.overview-rates {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 18px;
}

.overview-rates strong {
  font-size: 18px;
  white-space: nowrap;
}

.overview-rates [aria-hidden="true"] {
  color: var(--oc-muted);
}

.overview-stats .stat-unavailable {
  font-size: 14px;
  color: var(--oc-muted);
}

.overview-stats small {
  font-size: 12px;
  color: var(--oc-muted);
}

.success {
  color: var(--oc-success);
}

.dashboard-toolbar {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
  align-items: center;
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

@media (max-width: 760px) {
  .overview-stats {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 20px 0;
    padding: 20px 0;
    margin-bottom: 20px;
  }

  .overview-stats > * {
    padding: 0 16px;
  }

  .overview-stats > :nth-child(2) {
    border-right: 0;
  }

  .overview-traffic {
    grid-column: 1 / -1;
  }

  .overview-stats > * > span {
    line-height: 1.5;
  }

  .dashboard-toolbar {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 12px;
  }

  .dashboard-toolbar .oc-search {
    grid-column: 1 / -1;
    width: 100%;
  }

  .dashboard-refresh {
    justify-self: end;
    min-height: 44px;
    padding-inline: 12px;
    margin-left: 0;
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

  .dashboard-status {
    line-height: 1.5;
  }
}

@media (max-width: 760px) and (hover: none) {
  .dashboard-refresh:hover:not(:active, :focus-visible, :disabled, .is-loading) {
    background-color: var(--el-button-bg-color);
    border-color: var(--el-button-border-color);
    color: var(--el-button-text-color);
  }
}

.overview-stats > a,
.overview-stats > button {
  text-align: left;
  color: inherit;
  text-decoration: none;
  font: inherit;
  background: transparent;
  border: 0;
  border-right: 1px solid var(--oc-border);
  cursor: pointer;
}
.overview-stats > button[aria-pressed="true"] {
  background: var(--oc-selected);
}
.overview-stats .danger {
  color: var(--oc-danger);
}
</style>
