<script setup lang="ts">
import { useReveal } from '@/directives/reveal'
import SegmentedControl from '@/components/SegmentedControl.vue'
import { locale, punctuation, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import request from '@/utils/request'
import { formError } from '@/utils/forms'
import AppIcon from './AppIcon.vue'
import FormDialog from './FormDialog.vue'
import CollectionState from './CollectionState.vue'
import SmartHistory from './SmartHistory.vue'
import { formatSmartValue as value, smartHealth, smartIdentity, smartSelfTest } from '@/utils/smartValue'

interface Value {
  value: string | null
  unit?: string
  status: string
  source?: string
}
interface Disk {
  id: string
  sampled_at?: string
  temperature_at?: string
  expires_at?: string
  temperature_expires_at?: string
  full_received_at?: string
  temperature_received_at?: string
  stale: boolean
  media?: string
  path: string
  protocol: string
  model: string
  serial: string
  health: string
  status: string
  code?: string
  capacity: Value
  metrics: Record<string, Value>
  sensors?: Value[]
  self_test: { status: string; result?: string; outcome?: string; hours?: string }
}
interface Current {
  enabled: boolean
  policy_state: string
  agent_id?: string
  received_at: string | null
  snapshot: { status: string; code?: string; version?: string; disks: Disk[]; truncated: boolean }
}
const props = defineProps<{ hostId: string; online: boolean; deviceId?: string }>()
const current = ref<Current>()
const clock = ref(Date.now())
const selected = ref('')
const detailsOpen = ref(false)
const tab = ref('current')
const selectedTab = ref(tab.value)
const { vReveal, fadeOut, cancelFade } = useReveal()
watch(selectedTab, async next => {
  if (next === tab.value) return cancelFade()
  if (await fadeOut()) tab.value = next
})
const historyToolbar = ref<HTMLElement>()
const loading = ref(false)
const error = ref('')
const rawOpen = ref(false)
const rawLoading = ref(false)
const rawText = ref('')
const rawError = ref('')
const rawTruncated = ref(false)
const clipboard = ref('')
const copiedFull = ref(false)
let copyAttempt = 0
let copyTimer: ReturnType<typeof setTimeout> | undefined
const abort = new AbortController()
let timer: ReturnType<typeof setInterval> | undefined
const disk = computed(() => current.value?.snapshot.disks.find(d => d.id === selected.value))
let openedFromAlert = ''
watch([() => props.deviceId, () => current.value?.snapshot.disks], ([id, disks]) => {
  if (id && id !== openedFromAlert && disks?.some(item => item.id === id)) {
    openedFromAlert = id
    selected.value = id
    detailsOpen.value = true
  }
})
const statusLabels: Record<string, string> = {
  get protocol_unsupported() { return tr('monitoring.diskHealth.ciDeviceXieYiZanUnsupportedQuanCaiJi') },
  get stopped() { return tr('monitoring.diskHealth.caiJiYiTingZhi') }, get pending() { return tr('monitoring.diskHealth.syncingSettings') }, get unconfirmed() { return current.value?.received_at && !props.online ? '' : tr('monitoring.diskHealth.agentOffline') },
  get collecting() { return tr('monitoring.diskHealth.caiJiYiEnable') }, get policy_unsupported() { return tr('monitoring.diskHealth.agentUnsupportedTingCaiConfirmQingShengJi') },
  get power_guard_unsupported() { return tr('monitoring.diskHealth.smartctlXuShengJiZhi7HuoUpdateVersion') }, get raw_unsupported() { return tr('monitoring.diskHealth.houDuanWeiTiGongYuanShiText') },
  get ok() { return tr('monitoring.diskHealth.yiCaiJi') },
  get sleeping() { return tr('monitoring.diskHealth.xiuMianWeiCaiJi') }, get partial() { return tr('monitoring.diskHealth.buFenShuJuUnavailable') }, get unsupported() { return tr('monitoring.diskHealth.unsupported') }, get error() { return tr('monitoring.diskHealth.caiJiFailed') },
  get not_collected() { return tr('monitoring.diskHealth.notYetCaiJi') }, get unavailable() { return tr('monitoring.diskHealth.caiJiUnavailable') }, get backend_missing() { return tr('monitoring.diskHealth.weiAnZhuangSmartctl') },
  get json_unsupported() { return tr('monitoring.diskHealth.smartctlUnsupportedJson') }, get discovery_failed() { return tr('monitoring.diskHealth.deviceFaXianFailed') }, get standby() { return tr('monitoring.diskHealth.deviceXiuMianWeiRead') },
  get platform_unsupported() { return tr('monitoring.diskHealth.platformUnsupported') },
  get cancelled() { return tr('monitoring.diskHealth.cancelled') },
  get timeout() { return tr('monitoring.diskHealth.timeout') },
  get invalid_output() { return tr('monitoring.diskHealth.invalidOutput') },
  get invalid_device() { return tr('monitoring.diskHealth.deviceYiBianHuaHuoUnavailable') },
  get device_unavailable() { return tr('monitoring.diskHealth.deviceYiBianHuaHuoUnavailable') }, get collection_failed() { return tr('monitoring.diskHealth.readFailed') }, get power_state_unavailable() { return tr('monitoring.diskHealth.powerStateUnavailable') }, get not_run() { return tr('monitoring.diskHealth.shangWuZiJianJiLu') },
}
const groups = [
  { id: 'sectors', get name() { return tr('monitoring.diskHealth.yiChangShanQu') }, get keys() { return [['reallocated_sectors', tr('monitoring.diskHealth.zhongYingShe')], ['pending_sectors', tr('monitoring.diskHealth.daiYingShe')], ['uncorrectable_sectors', tr('monitoring.diskHealth.buKeXiaoZheng')]] } },
  { id: 'temperature', get name() { return tr('monitoring.diskHealth.zongHeWenDu') }, keys: [['temperature']] },
  { id: 'powerHours', get name() { return tr('monitoring.diskHealth.tongDianTime') }, keys: [['power_on_hours']] },
  { id: 'powerCycles', get name() { return tr('monitoring.diskHealth.tongDianCiShu') }, keys: [['power_cycles']] },
  { id: 'sensors', get name() { return tr('monitoring.diskHealth.controllerAndSensors') }, get keys() { return [['controller_temperature', tr('monitoring.diskHealth.zhuKongWenDu')]] } },
  { id: 'bytesWritten', get name() { return tr('monitoring.diskHealth.leiJiXieRu') }, keys: [['bytes_written']] },
  { id: 'bytesRead', get name() { return tr('monitoring.diskHealth.leiJiRead') }, keys: [['bytes_read']] },
  { id: 'selfTest', get name() { return tr('monitoring.diskHealth.latestSelfTest') }, keys: [] },
  { id: 'mediaErrors', get name() { return tr('monitoring.diskHealth.meiTiYuError') }, get keys() { return [['media_errors', tr('monitoring.diskHealth.jieZhiError')], ['error_log_entries', tr('monitoring.diskHealth.errorRiZhiTiaoMu')], ['udma_crc_errors', 'UDMA CRC']] } },
  { id: 'endurance', get name() { return tr('monitoring.diskHealth.canKaoShengYuShouMing') }, keys: [['remaining_life']] },
]
const errorNames: Record<string, string> = {
  get media_errors() { return tr('monitoring.diskHealth.jieZhiError') }, get error_log_entries() { return tr('monitoring.diskHealth.errorRiZhiTiaoMu') }, get critical_warning() { return tr('monitoring.diskHealth.nvmeYanZhongJingGao') },
  get reallocated_sectors() { return tr('monitoring.diskHealth.zhongYingSheShanQu') }, get pending_sectors() { return tr('monitoring.diskHealth.daiYingSheShanQu') }, get uncorrectable_sectors() { return tr('monitoring.diskHealth.buKeXiaoZhengShanQu') },
}
const supplementary = computed(() => [
  ['available_spare', tr('monitoring.diskHealth.availableBeiYongSpace')], ['available_spare_threshold', tr('monitoring.diskHealth.beiYongSpaceYuZhi')],
  ['unsafe_shutdowns', tr('monitoring.diskHealth.feiZhengChangGuanJi')], ['warning_temp_minutes', tr('monitoring.diskHealth.jingGaoWenDuLeiJi')],
  ['critical_temp_minutes', tr('monitoring.diskHealth.linJieWenDuLeiJi')], ['critical_warning', 'NVMe Critical Warning'],
])
function label(value?: string) {
  return value && Object.prototype.hasOwnProperty.call(statusLabels, value) ? statusLabels[value] : ''
}
function collectionLabel(row: Disk) {
  if (row.status === 'partial' || row.status === 'sleeping') return label(row.status)
  return label(row.code) || label(row.status) || '—'
}
function selfTestLabel(test: Disk['self_test']) {
  const result = test.result?.trim()
  if (result && result.toLowerCase() !== 'unknown') return result
  return smartSelfTest(test.outcome) || (['ok', 'unsupported'].includes(test.status) ? '' : label(test.status))
}
const visibleGroups = computed(() => {
  const row = disk.value
  if (!row) return []
  return groups.map(group => ({
    ...group,
    keys: group.keys.filter(([key]) => row.metrics[key]?.value != null),
  })).filter(group => group.keys.length
    || (group.id === 'sensors' && row.sensors?.some(sensor => sensor.value != null))
    || (group.id === 'selfTest' && (selfTestLabel(row.self_test) || row.self_test.hours)))
})
const extraMetrics = computed(() => supplementary.value.filter(([key]) => disk.value?.metrics[key]?.value != null))

function diskIdentity(row: Disk, details = false) {
  const path = smartIdentity(row.model) && row.model !== row.path ? row.path : ''
  return smartIdentity(path, row.protocol, details ? row.serial : '')
}
const snapshotIssue = computed(() => {
  const snapshot = current.value?.snapshot
  return snapshot?.code ? label(snapshot.code) || label(snapshot.status) || tr('monitoring.diskHealth.caiJiUnavailable') : ''
})
function age(at?: string): string {
  if (!at) return tr('monitoring.diskHealth.notYetCaiJi')
  const seconds = Math.max(0, Math.floor((clock.value - Date.parse(at)) / 1000))
  return seconds < 60 ? tr('monitoring.diskHealth.miaoQian', { seconds }) : seconds < 3600 ? tr('monitoring.diskHealth.fenZhongQian', { minutes: Math.floor(seconds / 60) }) : tr('monitoring.diskHealth.xiaoShiQian', { minutes: Math.floor(seconds / 3600) })
}
function expired(expires?: string, observed?: string, received?: string): boolean {
  if (!current.value?.enabled || !props.online || !expires) return true
  const shift = observed && received ? Date.parse(received) - Date.parse(observed) : 0
  return Date.parse(expires) + shift <= clock.value
}
function temperatureExpired(disk: Disk): boolean {
  return expired(disk.temperature_expires_at, disk.temperature_at, disk.temperature_received_at)
}
async function load() {
  clock.value = Date.now()
  if (loading.value) return
  loading.value = true
  error.value = ''
  try {
    current.value = await request<Current>({ url: `/api/hosts/${props.hostId}/smart`, signal: abort.signal })
    if (selected.value && !current.value.snapshot.disks.some(d => d.id === selected.value)) {
      detailsOpen.value = false
      selected.value = ''
    }
  } catch (cause) { if (!abort.signal.aborted) error.value = formError(cause) }
  finally { loading.value = false }
}
function openDetails(row: Disk) {
  selected.value = row.id
  detailsOpen.value = true
}
function resetCopyFeedback() {
  copyAttempt++
  clearTimeout(copyTimer)
  copiedFull.value = false
  clipboard.value = ''
}
watch(rawOpen, open => {
  if (!open) resetCopyFeedback()
})
async function readRaw() {
  if (!current.value?.enabled || !disk.value || rawLoading.value) return
  rawOpen.value = true
  rawLoading.value = true
  rawText.value = ''
  rawError.value = ''
  resetCopyFeedback()
  try {
    const data = await request<{ text: string; code?: string; truncated: boolean }>({ url: `/api/hosts/${props.hostId}/smart/${disk.value.id}/raw`, signal: abort.signal })
    rawText.value = data.text
    rawTruncated.value = data.truncated
    if (data.code) rawError.value = label(data.code) || tr('monitoring.diskHealth.readFailed')
  } catch (cause) { rawError.value = formError(cause) }
  finally { rawLoading.value = false }
}
async function copyRaw() {
  resetCopyFeedback()
  const attempt = copyAttempt
  const full = !rawTruncated.value
  try {
    await navigator.clipboard.writeText(rawText.value)
    if (attempt !== copyAttempt) return
    if (!full) {
      clipboard.value = tr('monitoring.diskHealth.copied')
      return
    }
    copiedFull.value = true
    copyTimer = setTimeout(() => { copiedFull.value = false }, 1600)
  } catch {
    if (attempt === copyAttempt) clipboard.value = tr('monitoring.diskHealth.copyFailedChooseTextCopy')
  }
}
function downloadRaw() {
  const url = URL.createObjectURL(new Blob([rawText.value], { type: 'text/plain;charset=utf-8' }))
  const a = document.createElement('a')
  a.href = url
  a.download = rawTruncated.value ? 'smart-partial.txt' : 'smart.txt'
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
onMounted(() => {
  void load()
  timer = setInterval(() => void load(), 5000)
})
onBeforeUnmount(() => {
  abort.abort()
  clearInterval(timer)
  resetCopyFeedback()
})
</script>

<template>
  <section class="smart-health" :aria-label="tr('monitoring.diskHealth.ciPanJianKang')">
    <h2 class="smart-title">{{ tr('monitoring.diskHealth.ciPanJianKangSMART') }}</h2>
    <div class="smart-toolbar oc-list-toolbar">
      <SegmentedControl
        v-model="selectedTab"
        class="smart-tabs"
        :aria-label="tr('monitoring.diskHealth.ciPanShuJuShiTu')"
        :options="[
          { value: 'current', label: tr('monitoring.diskHealth.currentStatus') },
          { value: 'history', label: tr('monitoring.diskHealth.liShiBianHua') },
        ]"
      />
      <div v-show="tab === 'history'" ref="historyToolbar" class="smart-history-controls" />
      <div v-if="tab === 'current'" class="oc-list-actions">
        <el-button :loading="loading" @click="load">
          <template #icon><AppIcon name="refresh" :size="14" /></template>
          {{ tr('monitoring.diskHealth.refresh') }}
        </el-button>
      </div>
    </div>
    <div v-reveal:content.change="{ key: tab }">
      <SmartHistory
        v-if="tab === 'history' && historyToolbar"
        :host-id="hostId"
        :device-id="selected"
        :toolbar-target="historyToolbar"
      />
      <template v-else>
        <p v-if="current && (!current.enabled || (current.policy_state !== 'collecting' && label(current.policy_state)))" class="oc-muted" role="status">
          {{ current.enabled ? label(current.policy_state) : tr('monitoring.diskHealth.ciPanCaiJiYiGuanBi') }}
          <span v-if="!current.enabled && current.policy_state !== 'stopped' && label(current.policy_state)"> · {{ label(current.policy_state) }}</span>
        </p>
        <p v-if="current?.received_at && !online" class="oc-muted">
          {{ tr('monitoring.diskHealth.agentLiXianXianShiZuiHouShuJu', { date: new Date(current.received_at).toLocaleString(locale) }) }}
        </p>
        <p v-if="snapshotIssue && current?.snapshot.disks.length" role="status">{{ snapshotIssue }}</p>
        <p v-if="current?.snapshot.truncated" role="status">{{ tr('monitoring.diskHealth.deviceShuLiangChaoChuCaiJiShangXian') }}</p>
        <CollectionState v-if="error || !current || current.enabled || current.snapshot.disks.length" class="smart-current" :loading="loading && !current" :count="current?.snapshot.disks.length ?? 0" :error="error" :empty-text="snapshotIssue || tr('monitoring.diskHealth.zanWuAvailableCiPanJianKangShuJu')" @retry="load">
          <el-table v-responsive-table class="oc-list-surface" :data="current?.snapshot.disks ?? []" @row-click="openDetails">
            <el-table-column class-name="oc-mobile-primary" :label="tr('monitoring.diskHealth.ciPan')" min-width="180">
              <template #default="{ row }">
                <el-button link type="primary" @click.stop="openDetails(row)">{{ smartIdentity(row.model) || row.path }}</el-button>
                <div v-if="diskIdentity(row)" class="oc-muted">{{ diskIdentity(row) }}</div>
              </template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.diskHealth.rongLiang')" width="120">
              <template #default="{ row }">{{ value(row.capacity) }}</template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.diskHealth.jianKang')" width="100">
              <template #default="{ row }">{{ smartHealth(row.health) || '—' }}</template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.diskHealth.caiJi')" min-width="192">
              <template #default="{ row }">{{ collectionLabel(row) }}</template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.diskHealth.wenDu')" width="112">
              <template #default="{ row }">
                <span v-if="row.metrics.temperature?.value != null && temperatureExpired(row)" class="oc-muted">
                  {{ tr('monitoring.diskHealth.shangCiYiExpired', { value: value(row.metrics.temperature) }) }}
                </span>
                <span v-else>{{ value(row.metrics.temperature) }}</span>
              </template>
            </el-table-column>
            <el-table-column :label="tr('monitoring.diskHealth.canKaoShouMing')" width="184">
              <template #default="{ row }">{{ value(row.metrics.remaining_life) }}</template>
            </el-table-column>
          </el-table>
        </CollectionState>
      </template>
    </div>
    <FormDialog
      v-model="detailsOpen"
      :title="smartIdentity(disk?.model) || disk?.path || tr('monitoring.diskHealth.ciPanXiangQing')"
      width="80dvw"
      class="smart-detail-dialog"
      align-center
    >
      <template v-if="disk">
        <div v-if="diskIdentity(disk, true)" class="smart-heading smart-detail-heading">
          <p class="oc-muted smart-identity">{{ diskIdentity(disk, true) }}</p>
        </div>
        <p v-if="disk.code && !disk.full_received_at && !disk.sampled_at && !disk.temperature_at" class="oc-muted">{{ collectionLabel(disk) }}</p>
        <p v-else class="oc-muted">
          {{ tr('monitoring.diskHealth.wanZhengInformation', { description: age(disk.full_received_at ?? disk.sampled_at) }) }}
          <span v-if="(disk.full_received_at || disk.sampled_at) && expired(disk.expires_at, disk.sampled_at, disk.full_received_at)"> {{ tr('monitoring.diskHealth.yiExpired') }}</span>
          <span v-if="disk.temperature_at && (disk.temperature_at !== disk.sampled_at || temperatureExpired(disk) !== expired(disk.expires_at, disk.sampled_at, disk.full_received_at))"> {{ tr('monitoring.diskHealth.wenDuDescriptionDescription2', { description: age(disk.temperature_received_at ?? disk.temperature_at), description2: temperatureExpired(disk) ? tr('monitoring.diskHealth.yiExpired2') : '' }) }}</span>
        </p>
        <dl class="smart-metrics smart-summary">
          <div v-if="disk.metrics.temperature?.value != null"><dt>{{ tr('monitoring.diskHealth.wenDu') }}</dt><dd>{{ temperatureExpired(disk) ? tr('monitoring.diskHealth.shangCi') : '' }}{{ value(disk.metrics.temperature) }}</dd></div>
          <div v-if="smartHealth(disk.health)"><dt>{{ tr('monitoring.diskHealth.jianKang') }}</dt><dd>{{ smartHealth(disk.health) }}</dd></div>
          <div v-if="disk.metrics.remaining_life?.value != null"><dt>{{ tr('monitoring.diskHealth.canKaoShouMing') }}</dt><dd>{{ value(disk.metrics.remaining_life) }}</dd></div>
          <template v-for="key in ['media_errors', 'error_log_entries', 'critical_warning', 'reallocated_sectors', 'pending_sectors', 'uncorrectable_sectors']" :key="key">
            <div v-if="disk.metrics[key]?.value && disk.metrics[key]?.value !== '0'">
              <dt>{{ errorNames[key] }}</dt><dd>{{ value(disk.metrics[key], key) }}</dd>
            </div>
          </template>
        </dl>
        <div class="smart-heading">
          <el-button @click="detailsOpen = false; tab = 'history'">{{ tr('monitoring.diskHealth.chaKanCiPanLiShi') }}</el-button>
          <el-button :disabled="!online || !current?.enabled || rawLoading" @click="readRaw">{{ tr('monitoring.diskHealth.chaKanYuanShiSmartOutput') }}</el-button>
        </div>
        <details v-if="visibleGroups.length || extraMetrics.length" class="all-metrics" :key="disk.id">
          <summary>{{ tr('monitoring.diskHealth.quanBuZhiBiao') }}</summary>
        <dl class="smart-metrics">
          <div v-for="group in visibleGroups" :key="group.id">
            <dt>{{ group.name }}</dt>
            <dd v-for="[key, name] in group.keys" :key="key" :title="disk.metrics[key]?.value ?? ''"><template v-if="name">{{ name }}{{ punctuation.colon }}</template>{{ value(disk.metrics[key], key) }}</dd>
            <template v-if="group.id === 'sensors'">
              <template v-for="(sensor, i) in disk.sensors" :key="i">
                <dd v-if="sensor.value != null">{{ tr('monitoring.diskHealth.chuanGanQi', { i: i + 1, value: value(sensor) }) }}</dd>
              </template>
            </template>
            <dd v-if="group.id === 'selfTest'">
              {{ [selfTestLabel(disk.self_test), disk.self_test.hours && tr('monitoring.diskHealth.tongDianXiaoShi', { hours: disk.self_test.hours })].filter(Boolean).join(' · ') }}
            </dd>
          </div>
        </dl>
        <dl class="smart-metrics smart-extra">
          <div v-for="[key, name] in extraMetrics" :key="key">
            <dt>{{ name }}</dt>
            <dd>{{ value(disk.metrics[key]) }}</dd>
          </div>
        </dl>
        </details>
      </template>
      <template #footer="{ close }">
        <el-button @click="close">{{ tr('monitoring.diskHealth.close') }}</el-button>
      </template>
    </FormDialog>
    <FormDialog v-model="rawOpen" :title="tr('monitoring.diskHealth.yuanShiSmartOutput')" width="80dvw" class="smart-raw-dialog" :busy="rawLoading">
      <p v-if="rawLoading" role="status">{{ tr('monitoring.diskHealth.ongoingRead') }}</p>
      <p v-if="rawError" role="alert">{{ rawError }}</p>
      <p v-if="rawTruncated" role="status">{{ tr('monitoring.diskHealth.outputYiJieDuanCopyHeXiaFangContent') }}</p>
      <pre class="smart-raw" tabindex="0">{{ rawText }}</pre>
      <template #footer="{ close }">
        <span class="smart-copy-announcement" role="status">{{ copiedFull ? tr('monitoring.diskHealth.copied') : '' }}</span>
        <span v-if="clipboard" role="status">{{ clipboard }}</span>
        <el-button :disabled="!current?.enabled || rawLoading" @click="readRaw">{{ tr('monitoring.diskHealth.refresh') }}</el-button>
        <el-button v-if="rawTruncated" :disabled="!rawText" @click="copyRaw">{{ tr('monitoring.diskHealth.copyCurrentOutput') }}</el-button>
        <el-button v-else class="smart-copy-full" :aria-label="tr('monitoring.diskHealth.copyQuanWen')" :disabled="!rawText" @click="copyRaw">
          <span :class="{ 'smart-copy-label-hidden': copiedFull }">{{ tr('monitoring.diskHealth.copyQuanWen') }}</span>
          <AppIcon v-if="copiedFull" name="check" :size="16" class="smart-copy-check" aria-hidden="true" />
        </el-button>
        <el-button :disabled="!rawText" @click="downloadRaw">{{ tr('monitoring.diskHealth.xiaZaiTxt') }}</el-button>
        <el-button @click="close">{{ tr('monitoring.diskHealth.close') }}</el-button>
      </template>
    </FormDialog>
  </section>
</template>

<style scoped>
.smart-health {
  margin-top: 24px;
}
@media (max-width: 1024px) {
  .smart-current :deep([data-mobile-label]::before) {
    overflow-wrap: anywhere;
  }
}
.smart-title {
  margin: 0 0 16px;
  font-size: 18px;
}
.smart-toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.smart-tabs {
  --segment-height: calc(var(--oc-list-control-height) - 6px);
  background: var(--oc-list-control-surface);
}
.smart-history-controls {
  flex: 1 1 330px;
  min-width: 0;
}
.smart-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin: 18px 0;
}
.smart-heading h2, .smart-heading h3 {
  margin: 0;
}
.smart-metrics:empty {
  display: none;
}
.smart-metrics {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 20px;
  margin: 24px 0;
}
.smart-metrics > div {
  min-width: 0;
  border-top: 1px solid var(--oc-border);
  padding-top: 12px;
}
.smart-metrics dt {
  font-weight: 600;
  margin-bottom: 8px;
}
.smart-metrics dd {
  margin: 4px 0;
  overflow-wrap: anywhere;
}
.smart-extra {
  color: var(--oc-muted);
}
.smart-identity {
  margin: 0;
  overflow-wrap: anywhere;
}
.smart-detail-heading {
  margin: 0 0 12px;
}
.smart-raw {
  min-height: 40dvh;
  max-height: 58dvh;
  overflow: auto;
  white-space: pre;
  font-family: var(--oc-mono);
}
.smart-copy-full {
  position: relative;
}
.smart-copy-label-hidden {
  visibility: hidden;
}
.smart-copy-check {
  position: absolute;
  inset: 0;
  margin: auto;
  pointer-events: none;
}
.smart-copy-announcement {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip-path: inset(50%);
}
@media (max-width: 600px) {
  .smart-heading {
    flex-wrap: wrap;
  }
  .smart-metrics {
    grid-template-columns: minmax(0, 1fr);
  }
}
.all-metrics {
  margin-top: 16px;
}
.all-metrics > summary {
  padding: 12px 0;
  cursor: pointer;
}
.smart-summary dd {
  color: var(--oc-text);
  font-size: 16px;
  font-weight: 600;
}
@media (max-width: 600px) {
  .smart-metrics.smart-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>

<style>
.smart-detail-dialog.oc-form-dialog.el-dialog {
  max-height: 80dvh;
  max-width: 1200px;
  margin: auto;
}
.smart-detail-dialog .el-dialog__body {
  flex: 1;
}
.smart-detail-dialog .el-dialog__title {
  overflow-wrap: anywhere;
}
@media (max-width: 600px) {
  .smart-detail-dialog.oc-form-dialog.el-dialog {
    width: calc(100dvw - 24px);
    max-height: calc(100dvh - 24px);
  }
}
</style>
