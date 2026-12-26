<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { useReveal } from '@/directives/reveal'
import { tr } from '@/i18n'
import * as consoleRuntime from '@/consoleRuntime'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { alertsApi, readAlertEvent, type AlertEvent, type AlertState } from '@/apis/alerts'
import { hostApi } from '@/apis/hosts'
import type { Host } from '@/apis/types'
import { useAuth } from '@/stores/auth'
import { alertBinary, alertGrowth, alertKinds, alertIncidentState, alertRecovery, alertKindLabel, alertPhase, alertReason, alertTime, alertEventValue, alertValue } from '@/alertPresentation'
import { formError } from '@/utils/forms'
import AppIcon from '@/components/AppIcon.vue'
import { useMediaQuery } from '@/utils/viewport'
import CollectionState from '@/components/CollectionState.vue'
import ResourceSelect from '@/components/ResourceSelect.vue'
import HostAlertSettings from '@/components/HostAlertSettings.vue'

const compact = useMediaQuery('(max-width: 760px)')
function summary(...parts: string[]) {
  return parts.filter(part => part !== '—').join(' · ') || '—'
}

function eventSummary(event: AlertEvent) {
  if (event.reason === 'threshold_exceeded' && event.phase === 'firing') return alertPhase(event)
  if (event.reason === 'recovered' && event.phase === 'recovered' && !alertGrowth(event.kind)) return alertReason(event.reason, event.kind)
  return summary(alertPhase(event), alertReason(event.reason, event.kind))
}

function monitoringLink(event: AlertEvent) {
  return { path: `/monitoring/${event.host_id}`, query: event.device_id ? { device: event.device_id } : {} }
}
const { user } = useAuth()
const canManage = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
const route = useRoute()
const state = ref<AlertState>(typeof route.query.event === 'string' ? 'all' : 'active')
const displayedState = ref(state.value)
const changingState = computed(() => state.value !== displayedState.value)
const { vReveal, fadeOut, cancelFade } = useReveal()
const hostId = ref('')
const kind = ref('')
const settingsOpen = ref(false)
const selectedHost = computed(() => hosts.value.find((host) => host.host_id === hostId.value))
const hosts = ref<Host[]>([])
const items = ref<AlertEvent[]>([])
const loading = ref(true)
const error = ref('')
const cursors = ref<Array<string | undefined>>([undefined])
const pageIndex = ref(0)
const nextBefore = ref<string | null>(null)
const selected = ref<AlertEvent>()
let listing: AbortController | undefined
let disposed = false

async function load() {
  listing?.abort()
  cancelFade()
  const controller = new AbortController()
  listing = controller
  loading.value = true
  if (!changingState.value) {
    error.value = ''
    items.value = []
  }
  selected.value = undefined
  try {
    const [page, visibleHosts] = await Promise.all([
      alertsApi.events({ state: state.value, kind:kind.value || undefined, host_id: hostId.value || undefined, before_id: cursors.value[pageIndex.value], limit: 50 }, controller.signal),
      hostApi.list(controller.signal),
    ])
    if (disposed || listing !== controller) return
    if (changingState.value && !await fadeOut()) return
    error.value = ''
    items.value = page.items
    nextBefore.value = page.next_before_id
    hosts.value = visibleHosts
  } catch (cause) {
    if (controller.signal.aborted || listing !== controller) return
    items.value = []
    error.value = formError(cause, tr('alerts.alertsView.alertJiLuLoadFailed'))
    hosts.value = []
    nextBefore.value = null
  } finally {
    if (listing === controller) {
      displayedState.value = state.value
      loading.value = false
    }
  }
}

function apply() {
  cursors.value = [undefined]
  pageIndex.value = 0
  nextBefore.value = null
  void load()
}

function reset() {
  state.value = 'active'
  hostId.value = ''
  kind.value = ''
  apply()
}

function previous() {
  if (loading.value || pageIndex.value === 0) return
  pageIndex.value--
  void load()
}

function next() {
  if (loading.value || error.value || !nextBefore.value) return
  cursors.value = [...cursors.value.slice(0, pageIndex.value + 1), nextBefore.value]
  pageIndex.value++
  void load()
}

const linkedEventError = ref('')
onMounted(async () => {
  const id = route.query.event
  await load()
  const controller = listing
  if (typeof id !== 'string' || !controller || controller.signal.aborted || disposed) return
  try {
    const event = items.value.find(item => item.id === id) ?? await readAlertEvent(id, controller.signal)
    if (controller.signal.aborted || disposed) return
    selected.value = event
    if (!event) linkedEventError.value = tr('alerts.alertsView.ciAlertUnavailableHuoYiWuQuanChaKan')
  } catch {
    if (!controller.signal.aborted) linkedEventError.value = tr('alerts.alertsView.yuanAlertReadFailed')
  }
})
onBeforeUnmount(() => {
  disposed = true
  listing?.abort()
})
</script>

<template>
  <section class="oc-page alerts-page">
    <p v-if="linkedEventError" role="status">{{ linkedEventError }}</p>
    <div class="oc-toolbar oc-list-toolbar alert-filters">
      <SegmentedControl
        v-model="state"
        :aria-label="tr('alerts.alertsView.alertStatus')"
        :disabled="loading"
        @change="apply"
        :options="[
          { value: 'active', label: tr('alerts.alertsView.alertZhong') },
          { value: 'closed', label: tr('alerts.alertsView.yiJieShu') },
          { value: 'all', label: tr('alerts.alertsView.quanBu') },
        ]"
      />
      <ResourceSelect
        v-model="hostId"
        clearable
        filterable
        :placeholder="tr('alerts.alertsView.quanBuAsset')"
        :aria-label="tr('alerts.alertsView.alertAsset')"
        :disabled="loading"
        @change="apply"
      >
        <el-option v-for="host in hosts" :key="host.host_id" :label="host.name" :value="host.host_id" />
      </ResourceSelect>
      <ResourceSelect v-model="kind" clearable filterable :placeholder="tr('alerts.alertsView.quanBuRule')" :aria-label="tr('alerts.alertsView.alertRule')" :disabled="loading" @change="apply">
        <el-option v-for="item in alertKinds" :key="item.value" :label="item.label" :value="item.value" />
      </ResourceSelect>
      <div class="oc-list-actions">
        <el-button v-if="selectedHost && consoleRuntime.showAlertManagement" :disabled="loading" @click="settingsOpen = true">{{ tr('alerts.alertsView.alertYuWeiHu') }}</el-button>
        <el-button :loading="loading" @click="apply">
          <template #icon>
            <AppIcon name="refresh" :size="15" />
          </template>
          {{ tr('alerts.alertsView.refresh') }}
        </el-button>
        <RouterLink v-if="canManage" to="/settings/alerts" class="oc-text-link">{{ tr('alerts.alertsView.alertSettings') }}</RouterLink>
      </div>
    </div>
    <CollectionState
      v-reveal:content.change="{ key: displayedState }"
      :clear-label="tr('alerts.alertsView.qingChuShaiXuan')"
      :loading="loading && !changingState"
      :inert="changingState"
      :error="error"
      :count="items.length"
      :searching="Boolean(hostId || kind)"
      :empty-text="displayedState === 'active' ? tr('alerts.alertsView.zanWuJinXingZhongDeAlert') : tr('alerts.alertsView.zanWuAlertJiLu')"
      @retry="load"
      @clear="reset"
    >
      <ul v-if="compact" class="incident-list oc-list-surface" :aria-label="tr('alerts.alertsView.alertJiLu')">
        <li v-for="event in items" :key="event.id">
          <div class="incident-heading">
            <RouterLink :to="monitoringLink(event)" class="oc-text-link">{{ event.host_name }}</RouterLink>
            <span :class="['alert-state', event.incident_state]">
              {{ event.incident_state === 'closed' ? summary(alertIncidentState(event.incident_state), alertReason(event.reason, event.kind)) : alertIncidentState(event.incident_state) }}
            </span>
          </div>
          <strong>{{ summary(alertKindLabel(event.kind), alertEventValue(event)) }}</strong>
          <span class="oc-muted">{{ tr('alerts.alertsView.chuFaYuZhi', { alertValue: alertValue(event.kind, event.threshold) }) }}</span>
          <div class="oc-muted">{{ alertTime(event.occurred_at) }}{{ event.notification_suppressed ? tr('alerts.alertsView.notificationYiJingMo') : '' }}</div>
          <div class="alert-actions">
            <el-button link type="primary" @click="selected = event">{{ tr('alerts.alertsView.xiangQing') }}</el-button>
            <RouterLink v-if="consoleRuntime.showAlertDiagnosis" :to="{ path: '/ai/new', query: { alert_event: event.id } }" class="oc-text-link">{{ tr('alerts.alertsView.aiPaiZhang') }}</RouterLink>
          </div>
        </li>
      </ul>
      <el-table v-else v-responsive-table class="oc-list-surface" :data="items" row-key="id" :aria-label="tr('alerts.alertsView.alertJiLu')">
        <el-table-column class-name="oc-mobile-primary" :label="tr('alerts.alertsView.asset')" min-width="180" show-overflow-tooltip>
          <template #default="{ row }">
            <RouterLink :to="monitoringLink(row)" class="oc-text-link">{{ row.host_name }}</RouterLink>
          </template>
        </el-table-column>
        <el-table-column :label="tr('alerts.alertsView.alertType')" min-width="150">
          <template #default="{ row }">{{ alertKindLabel(row.kind) }}<span v-if="row.device_id" class="oc-muted"> · {{ row.device_id.slice(0, 8) }}</span></template>
        </el-table-column>
        <el-table-column :label="tr('alerts.alertsView.currentStatus')" width="100">
          <template #default="{ row }">
            <span :class="['alert-state', row.incident_state]">{{ alertIncidentState(row.incident_state) }}</span>
            <div v-if="row.notification_suppressed" class="oc-muted">{{ tr('alerts.alertsView.notificationYiJingMo2') }}</div>
          </template>
        </el-table-column>
        <el-table-column :label="tr('alerts.alertsView.shiJian')" width="76">
          <template #default="{ row }">{{ alertPhase(row) }}</template>
        </el-table-column>
        <el-table-column :label="tr('alerts.alertsView.guanCeZhi')" width="100">
          <template #default="{ row }">{{ alertEventValue(row) }}</template>
        </el-table-column>
        <el-table-column :label="tr('alerts.alertsView.faShengTime')" min-width="180">
          <template #default="{ row }">{{ alertTime(row.occurred_at) }}</template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-full" :label="tr('alerts.alertsView.reason')" min-width="150">
          <template #default="{ row }">{{ alertReason(row.reason, row.kind) }}</template>
        </el-table-column>
        <el-table-column label="" width="150" fixed="right" class-name="oc-action-cell oc-mobile-actions">
          <template #default="{ row }">
            <div class="alert-actions">
              <el-button link type="primary" @click="selected = row">{{ tr('alerts.alertsView.xiangQing') }}</el-button>
              <RouterLink v-if="consoleRuntime.showAlertDiagnosis" :to="{ path: '/ai/new', query: { alert_event: row.id } }" class="oc-text-link">{{ tr('alerts.alertsView.aiPaiZhang') }}</RouterLink>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </CollectionState>
    <footer v-if="items.length || pageIndex" class="alert-pagination">
      <el-button :disabled="loading || pageIndex === 0" @click="previous">{{ tr('alerts.alertsView.shangYiYe') }}</el-button>
      <span>{{ tr('alerts.alertsView.diYe', { pageIndex: pageIndex + 1 }) }}</span>
      <el-button :disabled="loading || Boolean(error) || !nextBefore" @click="next">{{ tr('alerts.alertsView.xiaYiYe') }}</el-button>
    </footer>
    <el-drawer
      :model-value="Boolean(selected)"
      :title="tr('alerts.alertsView.alertXiangQing')"
      size="min(520px, 100vw)"
      @update:model-value="(value: boolean) => { if (!value) selected = undefined }"
    >
      <dl v-if="selected" class="alert-details">
        <dt>{{ tr('alerts.alertsView.asset') }}</dt>
        <dd><RouterLink :to="monitoringLink(selected)" class="oc-text-link">{{ selected.host_name }}</RouterLink></dd>
        <dt>{{ tr('alerts.alertsView.alertType') }}</dt>
        <dd>{{ alertKindLabel(selected.kind) }}</dd>
        <dt>{{ tr('alerts.alertsView.currentStatus') }}</dt>
        <dd>{{ alertIncidentState(selected.incident_state) }}</dd>
        <template v-if="selected.notification_suppressed">
          <dt>{{ tr('alerts.alertsView.notificationStatus') }}</dt><dd>{{ tr('alerts.alertsView.notificationYiJingMo2') }}</dd>
        </template>
        <dt>{{ tr('alerts.alertsView.shiJian') }}</dt>
        <dd>{{ eventSummary(selected) }}</dd>
        <dt>{{ tr('alerts.alertsView.faShengTime') }}</dt>
        <dd>{{ alertTime(selected.occurred_at) }}</dd>
        <template v-if="selected.sampled_at">
          <dt>{{ tr('alerts.alertsView.caiYangTime') }}</dt>
          <dd>{{ alertTime(selected.sampled_at) }}</dd>
        </template>
        <template v-if="selected.exact_value != null || selected.value != null">
          <dt>{{ tr('alerts.alertsView.guanCeZhi') }}</dt>
          <dd>{{ alertEventValue(selected) }}</dd>
        </template>
        <dt>{{ alertBinary(selected.kind) ? tr('alerts.alertRulesSettings.chuFaTiaoJian') : tr('alerts.alertsView.chuFaYuZhi2') }}</dt>
        <dd>{{ alertValue(selected.kind, selected.threshold) }}</dd>
        <dt>{{ alertBinary(selected.kind) || alertGrowth(selected.kind) ? tr('alerts.alertRulesSettings.restoreTiaoJian') : tr('alerts.alertsView.restoreYuZhi') }}</dt>
        <dd>{{ alertRecovery(selected) }}</dd>
        <dt>{{ tr('alerts.alertsView.chiXuTime') }}</dt>
        <dd>{{ tr('alerts.alertsView.miao', { holdSeconds: selected.hold_seconds }) }}</dd>
      </dl>
    </el-drawer>
  <HostAlertSettings v-if="settingsOpen && selectedHost" v-model="settingsOpen" :host-id="selectedHost.host_id" :host-name="selectedHost.name" @updated="load" />
  </section>
</template>

<style scoped>
.alert-actions {
  display: flex;
  align-items: center;
  gap: 12px;
}
.oc-page-header {
  flex-wrap: wrap;
}

.alert-filters :deep(.el-select) {
  width: 220px;
}

.alert-filters :deep(.el-select__selection) {
  /* Element Plus takes the search input out of flow while disabled. */
  min-height: 1lh;
}

.alert-filters {
  flex-wrap: wrap;
}

.alert-filters > .segmented-control {
  --segment-height: calc(var(--oc-list-control-height) - 6px);
  background: var(--oc-list-control-surface);
}

.alert-state.active {
  color: var(--oc-danger);
}

.alert-state.recovered {
  color: var(--oc-success);
}

.alert-state.closed {
  color: var(--oc-secondary);
}

.alert-pagination {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 16px;
  margin-top: 20px;
  color: var(--oc-secondary);
}

.alert-details {
  display: grid;
  grid-template-columns: 90px minmax(0, 1fr);
  gap: 18px 20px;
  margin: 0;
}

.alert-details dt {
  color: var(--oc-secondary);
  overflow-wrap: anywhere;
}

.alert-details dd {
  margin: 0;
  overflow-wrap: anywhere;
}

@media (max-width: 600px) {
  .alert-filters {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 12px;
  }

  .alert-filters > .segmented-control {
    display: grid;
    --segment-inline-padding: 6px;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    grid-column: 1 / -1;
  }

  .alert-filters :deep(.el-select) {
    width: 100%;
    min-width: 0;
  }

  .alert-filters > .oc-list-actions {
    grid-column: 1 / -1;
  }

  .alert-pagination {
    justify-content: space-between;
    gap: 8px;
  }

  .alert-pagination .el-button {
    margin-left: 0;
  }

  .alert-details {
    grid-template-columns: 78px minmax(0, 1fr);
    gap: 18px 12px;
    line-height: 1.6;
  }
}
.incident-list {
  margin: 0;
  padding: 0;
  list-style: none;
}
.incident-list li {
  padding: 14px 12px 4px;
  border-bottom: 1px solid var(--oc-border);
}
.incident-heading {
  display: flex;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 8px;
  overflow-wrap: anywhere;
}
.incident-list strong {
  margin-right: 10px;
}
.incident-list .alert-actions > * {
  display: inline-flex;
  align-items: center;
  justify-content: flex-start;
  padding-inline: 0;
  min-height: 44px;
  min-width: 44px;
}
</style>
