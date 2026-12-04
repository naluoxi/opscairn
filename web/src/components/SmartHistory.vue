<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import request from '@/utils/request'
import { formError } from '@/utils/forms'
import type { HistoryPoint } from '@/apis/monitoring'
import MetricChart from './MetricChart.vue'
import CollectionState from './CollectionState.vue'
import ResourceSelect from './ResourceSelect.vue'
import AppIcon from './AppIcon.vue'
import { formatSmartValue } from '@/utils/smartValue'

interface Metric {
  value: string | null
  status: string
  unit?: string
}
interface Point {
  id: string
  agent_id: string
  device_id: string
  policy_revision: string
  continuity: string
  sampling_version: string
  at: string
  received_at: string
  expires_at: string
  stream_generation?: string
  sample_sequence?: string
  identity_quality: string
  health: string
  metrics: Record<string, Metric>
  self_test: { outcome?: string }
}
interface Device {
  id: string
  protocol: string
  identity_quality: string
}
interface TemperaturePoint {
  at: string
  value: number
  break_before: boolean
}
interface HistoryQuery {
  devicePath: string
  start: string
  end: string
  signal: AbortSignal
}
const props = defineProps<{ hostId: string; deviceId?: string; toolbarTarget: HTMLElement }>()
const devices = ref<Device[]>([])
const selected = ref(props.deviceId ?? '')
const hours = ref(24)
const points = shallowRef<Point[]>([])
const next = ref('')
const loading = ref(false)
const error = ref('')
const historyEnd = ref<HTMLElement>()
const pageSize = 30
const findingDevices = ref(false)
const deviceError = ref('')
const temperatureLoading = ref(false)
const refreshing = computed(() => findingDevices.value || loading.value || temperatureLoading.value)
const temperatureError = ref('')
const temperature = ref<TemperaturePoint[]>([])
const start = ref(0)
const end = ref(0)
let controller: AbortController | undefined
let query: HistoryQuery | undefined
const metricMinWidths: Partial<Record<string, number>> = {
  media_errors: 200,
  bytes_written: 200,
  bytes_read: 200,
  remaining_life: 216,
}
const metrics = computed(() => [
  ['media_errors', tr('monitoring.smartHistory.meiTiError')], ['reallocated_sectors', tr('monitoring.smartHistory.zhongYingShe')], ['pending_sectors', tr('monitoring.smartHistory.daiYingShe')],
  ['uncorrectable_sectors', tr('monitoring.smartHistory.buKeXiaoZheng')], ['udma_crc_errors', 'CRC'], ['remaining_life', tr('monitoring.smartHistory.canKaoShouMing')],
  ['available_spare', tr('monitoring.smartHistory.beiYongSpace')], ['bytes_written', tr('monitoring.smartHistory.leiJiXieRu')], ['bytes_read', tr('monitoring.smartHistory.leiJiRead')],
])
const temperatureSeries = [{ key: 'temperature', get name() { return tr('monitoring.smartHistory.wenDu') }, color: 'var(--oc-primary)' }]
const chart = computed<HistoryPoint[]>(() => temperature.value.map(point => ({
  at: point.at,
  resolution: 5,
  break_before: point.break_before,
  values: { temperature: point.value },
  minimum: {},
  maximum: {},
  samples: { temperature: 1 },
})))
function sameSource(a: Point, b: Point) {
  return a.agent_id === b.agent_id && a.device_id === b.device_id && a.policy_revision === b.policy_revision && a.sampling_version === b.sampling_version && a.continuity === b.continuity && a.stream_generation === b.stream_generation && a.identity_quality !== 'path' && b.identity_quality !== 'path'
}
function delta(point: Point, index: number, key: string): string {
  if (['remaining_life', 'available_spare'].includes(key)) return ''
  const previous = points.value[index + 1]
  if (!previous || !sameSource(previous, point)) return ''
  if (point.sample_sequence && previous.sample_sequence) {
    if (BigInt(point.sample_sequence) <= BigInt(previous.sample_sequence)) return ''
  } else if (Date.parse(point.received_at) <= Date.parse(previous.received_at)) {
    return ''
  }
  const previousValidity = Date.parse(previous.expires_at) - Date.parse(previous.at)
  if (Date.parse(point.received_at) > Date.parse(previous.received_at) + previousValidity + 30000) return ''
  const a = previous.metrics[key]?.value
  const b = point.metrics[key]?.value
  if (a == null || b == null || !/^\d+$/.test(a) || !/^\d+$/.test(b)) return ''
  const change = BigInt(b) - BigInt(a)
  if (change < 0n) return tr('monitoring.smartHistory.reset')
  const value = change.toString()
  return `+${key.startsWith('bytes_') ? formatSmartValue({ value, unit: 'bytes' }) : value}`
}
function collectionTime(at?: string | null): string {
  if (!at) return '—'
  const collected = new Date(at)
  return Number.isFinite(collected.getTime()) ? collected.toLocaleString(locale.value, { hour12: false }) : '—'
}
function health(value: string) { return ({ healthy: tr('monitoring.smartHistory.zhengChang'), warning: tr('monitoring.smartHistory.jingGao'), critical: tr('monitoring.smartHistory.yiChang') } as Record<string, string>)[value] ?? tr('monitoring.smartHistory.unknown') }
async function load() {
  controller?.abort()
  const active = new AbortController()
  controller = active
  query = undefined
  findingDevices.value = true
  deviceError.value = ''
  loading.value = false
  error.value = ''
  temperatureLoading.value = false
  temperatureError.value = ''
  points.value = []
  temperature.value = []
  next.value = ''
  end.value = Date.now()
  start.value = end.value - hours.value * 3600000
  try {
    const { items } = await request<{ items: Device[] }>({ url: `/api/hosts/${props.hostId}/smart/devices`, signal: active.signal })
    if (active.signal.aborted) return
    devices.value = items
    if (!items.some(item => item.id === selected.value)) selected.value = items[0]?.id ?? ''
    if (!selected.value) return
    query = {
      devicePath: `/api/hosts/${props.hostId}/smart/${selected.value}`,
      start: new Date(start.value).toISOString(),
      end: new Date(end.value).toISOString(),
      signal: active.signal,
    }
    void loadTemperature()
    void loadPage()
  } catch (cause) {
    if (!active.signal.aborted) deviceError.value = formError(cause, tr('monitoring.smartHistory.ciPanLiShiLoadFailedQingZhongShi'))
  } finally {
    if (!active.signal.aborted) findingDevices.value = false
  }
}

async function loadTemperature() {
  if (!query || temperatureLoading.value) return
  const { devicePath, start, end, signal } = query
  temperatureLoading.value = true
  temperatureError.value = ''
  try {
    const data = await request<{ points: TemperaturePoint[] }>({ url: `${devicePath}/temperature`, signal, params: { start, end } })
    if (!signal.aborted) temperature.value = data.points
  } catch (cause) {
    if (!signal.aborted) temperatureError.value = formError(cause, tr('monitoring.smartHistory.wenDuQuXianLoadFailedQingZhongShi'))
  } finally {
    if (!signal.aborted) temperatureLoading.value = false
  }
}

async function loadPage() {
  if (!query || loading.value) return
  const { devicePath, start, end, signal } = query
  const cursor = next.value
  loading.value = true
  error.value = ''
  try {
    const data = await request<{ items: Point[]; next: string }>({
      url: `${devicePath}/history`, signal,
      params: { start, end, cursor, limit: pageSize, family: 'full' },
    })
    if (signal.aborted) return
    points.value = [...points.value, ...data.items]
    next.value = data.next === cursor ? '' : data.next
  } catch (cause) {
    if (!signal.aborted) error.value = formError(cause, tr('monitoring.smartHistory.ciPanLiShiLoadFailedQingZhongShi'))
  } finally {
    if (!signal.aborted) loading.value = false
  }
}
watch([historyEnd, next], ([end, cursor], _, onCleanup) => {
  const root = end?.closest('.el-scrollbar__wrap')
  if (!end || !root || !cursor) return
  // Observe again after advancing the cursor so a short page can keep filling
  // the viewport even when the end of the table stays in view.
  const observer = new IntersectionObserver(entries => {
    if (entries.some(entry => entry.isIntersecting) && !error.value && next.value === cursor) void loadPage()
  }, { root, rootMargin: '0px 0px 96px' })
  observer.observe(end)
  onCleanup(() => observer.disconnect())
}, { flush: 'post' })
watch(() => props.hostId, () => {
  devices.value = []
  selected.value = ''
  void load()
})
onMounted(() => void load())
onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <section class="smart-history" :aria-label="tr('monitoring.smartHistory.ciPanJianKangLiShi')">
    <Teleport :to="toolbarTarget">
      <div class="history-toolbar">
        <ResourceSelect v-model="selected" :aria-label="tr('monitoring.smartHistory.liShiCiPan')" @change="load()">
          <el-option v-for="device in devices" :key="device.id" :value="device.id" :label="`${device.protocol} · ${device.id.slice(0, 8)}`" />
        </ResourceSelect>
        <ResourceSelect v-model="hours" :aria-label="tr('monitoring.smartHistory.liShiTimeFanWei')" @change="load()">
          <el-option v-for="[value, label] in [[1, tr('monitoring.smartHistory.zuiJinYiXiaoShi')], [24, tr('monitoring.smartHistory.zuiJinYiTian')], [168, tr('monitoring.smartHistory.zuiJinQiTian')], [720, tr('monitoring.smartHistory.zuiJinSanShiTian')]]" :key="value" :value="value" :label="label" />
        </ResourceSelect>
        <div class="oc-list-actions">
          <el-button :loading="refreshing" @click="load()">
            <template #icon><AppIcon name="refresh" :size="14" /></template>
            {{ tr('monitoring.diskHealth.refresh') }}
          </el-button>
        </div>
      </div>
    </Teleport>
    <p v-if="devices.find(device => device.id === selected)?.identity_quality === 'path'" class="oc-muted">{{ tr('monitoring.smartHistory.jinAnLuJingShiBieXuBianHua') }}</p>
    <p v-if="points.some(point => !point.sampling_version)" class="oc-muted">{{ tr('monitoring.smartHistory.jiuBanAgentDeQingCaiShengJiAgent') }}</p>
    <CollectionState :loading="findingDevices" :error="deviceError" :count="!findingDevices && selected ? 1 : 0" :empty-text="tr('monitoring.smartHistory.zanWuCiPanLiShi')" @retry="load()">
      <CollectionState :loading="temperatureLoading" :error="temperatureError" :count="chart.length" :empty-text="tr('monitoring.smartHistory.ciTimeDuanZanWuWenDuCaiYang')" @retry="loadTemperature">
        <div class="oc-panel smart-temperature">
          <MetricChart :points="chart" :series="temperatureSeries" :start="start" :end="end" unit="°C" signed />
        </div>
      </CollectionState>
      <CollectionState :loading="loading && !next" :error="next ? '' : error" :count="points.length || Number(Boolean(next))" :empty-text="tr('monitoring.smartHistory.zanWuCiPanLiShi')" @retry="loadPage">
        <div class="history-scroll" role="region" :aria-label="tr('monitoring.smartHistory.smartLiShiMingXi')">
          <el-table class="oc-list-surface" :data="points" row-key="id" :scrollbar-tabindex="0">
            <el-table-column :label="tr('monitoring.smartHistory.jieShouTime')" min-width="175">
              <template #default="{ row }">
                <span :title="tr('monitoring.smartHistory.agentCaiJiTime', { time: collectionTime(row.at) })">{{ collectionTime(row.received_at) }}</span>
              </template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.smartHistory.jianKang')" width="85">
              <template #default="{ row }">{{ health(row.health) }}</template>
            </el-table-column>
            <el-table-column v-for="[key, name] in metrics" :key="key" :label="name" :min-width="metricMinWidths[key] ?? 135">
              <template #default="{ row, $index }">
                <details v-if="key.startsWith('bytes_') && row.metrics[key]?.value != null">
                  <summary>{{ formatSmartValue({ value: row.metrics[key].value, unit: 'bytes' }) }}</summary>
                  {{ row.metrics[key].value }} B
                </details>
                <span v-else class="exact-value">{{ row.metrics[key]?.value ?? '—' }}</span>
                <div v-if="delta(row, $index, key)" class="oc-muted">{{ delta(row, $index, key) }}</div>
              </template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.smartHistory.ziJian')" width="90">
              <template #default="{ row }">{{ row.self_test.outcome === 'passed' ? tr('monitoring.smartHistory.tongGuo') : row.self_test.outcome === 'failed' ? tr('monitoring.smartHistory.failed') : tr('monitoring.smartHistory.unknown') }}</template>
            </el-table-column>
            <template #append>
              <div v-if="next" ref="historyEnd" class="history-end" aria-hidden="true" />
            </template>
          </el-table>
        </div>
        <p v-if="next && loading" class="oc-muted" role="status">{{ tr('monitoring.smartHistory.loadingGengZaoJiLu') }}</p>
        <div v-if="next && error" class="history-error" role="alert">
          <span class="oc-state-error">{{ error }}</span>
          <el-button link type="primary" @click="loadPage">{{ tr('monitoring.smartHistory.retry') }}</el-button>
        </div>
      </CollectionState>
    </CollectionState>
  </section>
</template>

<style scoped>
.history-toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.history-toolbar .oc-resource-select {
  width: 168px;
}
.smart-temperature {
  padding: 12px;
}
.history-scroll {
  margin-top: 16px;
}
.history-scroll :deep(.el-scrollbar__wrap) {
  max-height: min(56dvh, 36rem);
  overflow: auto;
}
.history-end {
  height: 1px;
}
.exact-value {
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}
.history-error {
  display: flex;
  align-items: baseline;
  gap: 8px;
  margin-top: 8px;
}
@media (max-width: 600px) {
  .history-toolbar .oc-resource-select {
    flex: 1 1 110px;
    min-width: 0;
    width: auto;
  }
}
</style>
