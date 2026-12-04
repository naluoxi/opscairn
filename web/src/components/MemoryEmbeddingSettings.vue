<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, onScopeDispose, ref, watch, type Ref } from 'vue'
import { memoryApi, type MemoryEmbeddingIndexStatus, type MemoryEmbeddingRebuildFailure } from '@/apis/memory'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog, useAlertDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { proxyDraft, proxyInput, type ProxyView } from '@/utils/outboundProxy'
import request from '@/utils/request'
import AppIcon from './AppIcon.vue'
import ConfirmDialog from './ConfirmDialog.vue'
import OutboundProxyFields from './OutboundProxyFields.vue'

interface Settings {
  enabled: boolean
  base_url: string
  model: string
  dimensions: number | null
  has_key: boolean
  pgvector: boolean
  version: string
  proxy?: ProxyView
}

interface ActionFeedback {
  kind: 'idle' | 'loading' | 'success' | 'failure'
  message: string
}

interface FailureDetails {
  batch: string
  message: string
  items: MemoryEmbeddingRebuildFailure[]
  next?: string
  loading: boolean
  error: string
}

const endpoint = '/api/settings/memory-embeddings'
const officialBaseURL = 'https://api.openai.com/v1'
const alertDialog = useAlertDialog()
const idle: ActionFeedback = { kind: 'idle', message: '' }
const icons = { loading: 'refresh', success: 'check', failure: 'close' } as const
const current = ref<Settings>()
const enabled = ref(false)
const baseURL = ref('')
const model = ref('')
const dimensions = ref<number>()
const apiKey = ref('')
const clearKey = ref(false)
const proxy = ref(proxyDraft())
const saveFeedback = ref<ActionFeedback>(idle)
const testFeedback = ref<ActionFeedback>(idle)
const rebuildFeedback = ref<ActionFeedback>(idle)
const queueing = ref(false)
const queueError = ref('')
const statusKnown = ref(false)
const statusReadError = ref('')
const loadError = ref('')
const failures = ref<FailureDetails>()
let failureRequest: AbortController | undefined
let statusRequest: AbortController | undefined
let statusTimer: ReturnType<typeof setTimeout> | undefined
const successTimers = new Set<ReturnType<typeof setTimeout>>()
let observedVersion = ''
let observedBatch = ''
let latestBatchReady = 0
// Existing ready rows alone cannot confirm that work observed on this page finished.
let readyBeforeWork: number | null = null
let disposed = false
const normalizedBaseURL = computed(() => baseURL.value.trim().replace(/\/+$/, ''))
const endpointChanged = computed(() => !!current.value && current.value.base_url !== normalizedBaseURL.value)
const existingKey = computed(() => !!current.value?.has_key && !endpointChanged.value)
const dimensionValue = computed(() => dimensions.value ?? null)
const dimensionChanged = computed(() => !!current.value && current.value.dimensions !== dimensionValue.value)
const needsKey = computed(() => enabled.value && !clearKey.value && normalizedBaseURL.value === officialBaseURL
  && !existingKey.value && !apiKey.value.trim())
const proxyChanged = computed(() => JSON.stringify(proxyInput(proxy.value, current.value?.proxy)) !==
  JSON.stringify(proxyInput(proxyDraft(current.value?.proxy))))
const dirty = computed(() => !!current.value && (enabled.value !== current.value.enabled || endpointChanged.value || dimensionChanged.value
  || model.value.trim() !== current.value.model || !!apiKey.value || clearKey.value || proxyChanged.value))
const busy = computed(() => saveFeedback.value.kind === 'loading' || testFeedback.value.kind === 'loading' || queueing.value)
const canRebuild = computed(() => !!current.value?.enabled && current.value.pgvector && !dirty.value && !busy.value
  && statusKnown.value && !statusReadError.value && rebuildFeedback.value.kind !== 'loading')
useSettingsDraft(() => dirty.value, () => saveFeedback.value.kind === 'loading')

watch(normalizedBaseURL, () => {
  apiKey.value = ''
  clearKey.value = false
})
watch([enabled, normalizedBaseURL, model, dimensionValue, apiKey, clearKey, proxy], () => {
  testFeedback.value = idle
}, { deep: true })
watch(dirty, (changed) => {
  if (changed) saveFeedback.value = idle
})
watch(current, () => {
  observedVersion = ''
  observedBatch = ''
  readyBeforeWork = null
  queueError.value = ''
  statusKnown.value = false
  statusReadError.value = ''
  rebuildFeedback.value = idle
  refreshStatus()
})

function showSuccess(target: Ref<ActionFeedback>, message: string) {
  target.value = { kind: 'success', message }
  const feedback = target.value
  const timer = setTimeout(() => {
    successTimers.delete(timer)
    if (target.value === feedback) target.value = idle
  }, 1500)
  successTimers.add(timer)
}

function applyIndexStatus(status: MemoryEmbeddingIndexStatus) {
  const batch = status.batch
  const batchActive = !!batch && (batch.pending !== '0' || batch.processing !== '0')
  const globalActive = status.pending !== '0' || status.processing !== '0'
  const activeBatch = batch && (batch.id === observedBatch || batchActive || (!globalActive && batch.failed !== '0'))
    ? batch : undefined
  const batchID = activeBatch?.id ?? ''
  const counts = activeBatch ?? status
  const active = counts.pending !== '0' || counts.processing !== '0'
  const ready = Number(counts.ready)
  if (failures.value && (failures.value.batch !== batchID || active)) closeFailures()
  if (observedVersion !== status.version || observedBatch !== batchID) {
    observedVersion = status.version
    observedBatch = batchID
    readyBeforeWork = null
    rebuildFeedback.value = idle
  }
  latestBatchReady = activeBatch ? ready : 0
  if (active) {
    queueError.value = ''
    readyBeforeWork = Math.min(readyBeforeWork ?? ready, ready)
    rebuildFeedback.value = {
      kind: 'loading',
      message: counts.processing !== '0' ? tr('memory.memoryEmbeddingSettings.ongoingGouJianIndex') : tr('memory.memoryEmbeddingSettings.indexDengPending'),
    }
    return
  }
  const observedWork = readyBeforeWork !== null
  const completed = readyBeforeWork !== null && ready > readyBeforeWork
  readyBeforeWork = null
  if (counts.failed !== '0' && (activeBatch || observedWork || rebuildFeedback.value.kind === 'failure')) {
    rebuildFeedback.value = { kind: 'failure', message: tr('memory.memoryEmbeddingSettings.tiaoMemoryIndexGouJianFailed', { failed: counts.failed }) }
  } else if (completed) {
    showSuccess(rebuildFeedback, tr('memory.memoryEmbeddingSettings.memoryIndexGouJianWanCheng'))
  } else if (queueError.value) {
    rebuildFeedback.value = { kind: 'failure', message: queueError.value }
  } else if (!ready || rebuildFeedback.value.kind !== 'success') {
    rebuildFeedback.value = idle
  }
}

async function pollStatus(signal: AbortSignal) {
  try {
    const status = await memoryApi.embeddingStatus(signal)
    if (signal.aborted || queueing.value) return
    statusKnown.value = status.version !== '0'
    statusReadError.value = ''
    applyIndexStatus(status)
  } catch (cause) {
    if (signal.aborted || queueing.value) return
    statusReadError.value = formError(cause, tr('memory.memoryEmbeddingSettings.zanShiCannotReadIndexStatusOngoingReconnect'))
  } finally {
    if (!signal.aborted) {
      const delay = rebuildFeedback.value.kind === 'loading' ? 1000 : 3000
      statusTimer = setTimeout(() => void pollStatus(signal), delay)
    }
  }
}

function stopStatus() {
  statusRequest?.abort()
  clearTimeout(statusTimer)
}

function refreshStatus() {
  stopStatus()
  if (disposed || !current.value?.enabled || !current.value.pgvector) return
  statusRequest = new AbortController()
  void pollStatus(statusRequest.signal)
}

function apply(value: Settings) {
  current.value = value
  enabled.value = value.enabled
  baseURL.value = value.base_url
  model.value = value.model
  dimensions.value = value.dimensions ?? undefined
  apiKey.value = ''
  clearKey.value = false
  proxy.value = proxyDraft(value.proxy)
}

function draftInput(value: Settings) {
  return {
    version: value.version,
    base_url: normalizedBaseURL.value,
    model: model.value.trim(),
    dimensions: dimensionValue.value,
    enabled: enabled.value && !clearKey.value,
    api_key: clearKey.value ? '' : apiKey.value.trim() || undefined,
    proxy: proxyInput(proxy.value, value.proxy),
  }
}

async function load() {
  loadError.value = ''
  try {
    const value = await request<Settings>({ url: endpoint })
    if (!disposed) apply(value)
  } catch (cause) {
    loadError.value = formError(cause, tr('memory.memoryEmbeddingSettings.cannotJiaZaiMemoryXiangLiangModelSettings'))
  }
}

async function save() {
  if (!current.value || !dirty.value || busy.value || !normalizedBaseURL.value || !model.value.trim() || needsKey.value) return
  saveFeedback.value = { kind: 'loading', message: tr('memory.memoryEmbeddingSettings.ongoingSaveSettings') }
  try {
    const updated = await request<Settings>({
      url: endpoint,
      method: 'PUT',
      data: draftInput(current.value),
    })
    if (disposed) return
    apply(updated)
    showSuccess(saveFeedback, tr('memory.memoryEmbeddingSettings.memoryXiangLiangModelSettingsSaved'))
  } catch (cause) {
    const message = formError(cause, tr('memory.memoryEmbeddingSettings.qingJianChaConfigBingZhongShi'))
    saveFeedback.value = { kind: 'failure', message }
    void alertDialog(message, tr('memory.memoryEmbeddingSettings.memoryXiangLiangModelSettingsSaveFailed'))
  }
}

async function testConnection() {
  if (!current.value || busy.value || !normalizedBaseURL.value || !model.value.trim()) return
  testFeedback.value = { kind: 'loading', message: tr('memory.memoryEmbeddingSettings.ongoingCeShiConnection') }
  try {
    await request({ url: `${endpoint}/test`, method: 'POST', data: draftInput(current.value) })
    if (!disposed) showSuccess(testFeedback, tr('memory.memoryEmbeddingSettings.connectionCeShiSuccess'))
  } catch (cause) {
    const message = formError(cause, tr('memory.memoryEmbeddingSettings.qingJianChaConfigBingZhongShi'))
    testFeedback.value = { kind: 'failure', message }
    void alertDialog(message, tr('memory.memoryEmbeddingSettings.connectionTestFailed'))
  }
}

function closeFailures() {
  failureRequest?.abort()
  failures.value = undefined
}

async function loadFailures(after?: string) {
  const details = failures.value
  if (!details || details.loading) return
  const controller = new AbortController()
  failureRequest = controller
  details.loading = true
  details.error = ''
  try {
    const result = await memoryApi.embeddingRebuildFailures(details.batch, after, controller.signal)
    if (controller.signal.aborted) return
    details.items.push(...result.items)
    details.next = result.next
  } catch (cause) {
    if (!controller.signal.aborted) details.error = formError(cause, tr('memory.memoryEmbeddingSettings.cannotReadRebuildFailedXiangQing'))
  } finally {
    details.loading = false
  }
}

async function rebuild() {
  if (!canRebuild.value) return
  if (observedBatch && rebuildFeedback.value.kind === 'failure') {
    failures.value = { batch: observedBatch, message: rebuildFeedback.value.message, items: [], loading: false, error: '' }
    void loadFailures()
    return
  }
  const scope = tr('memory.memoryEmbeddingSettings.suoYouYouXiaoMemoryJiangShengChengIndex')
  const details = rebuildFeedback.value.kind === 'failure' ? `${rebuildFeedback.value.message}\n${scope}` : scope
  const confirmed = await confirmDialog(details, tr('memory.memoryEmbeddingSettings.rebuildQuanBuMemoryIndex'), {
    confirmButtonText: tr('memory.memoryEmbeddingSettings.rebuild'), cancelButtonText: tr('memory.memoryEmbeddingSettings.cancel'),
  }).then(() => true, () => false)
  if (confirmed) await submitRebuild()
}

async function submitRebuild(target?: MemoryEmbeddingRebuildFailure) {
  if (disposed || !canRebuild.value || !current.value) return
  const batch = failures.value?.batch
  if (target && (!batch || !target.can_write)) return
  const priorReady = target ? latestBatchReady : 0
  const version = current.value.version
  closeFailures()
  queueing.value = true
  queueError.value = ''
  stopStatus()
  rebuildFeedback.value = { kind: 'loading', message: tr('memory.memoryEmbeddingSettings.ongoingAnPaiIndexRebuild') }
  try {
    const { queued, batch_id } = target && batch
      ? await memoryApi.retryEmbeddingRebuildTarget(batch, target.id) : await memoryApi.rebuildEmbeddings()
    if (queued === '0') {
      rebuildFeedback.value = idle
      void alertDialog(tr('memory.memoryEmbeddingSettings.currentMeiYouKeRebuildIndexDeMemory'), tr('memory.memoryEmbeddingSettings.rebuildQuanBuIndex'))
    } else {
      observedVersion = version
      observedBatch = batch_id ?? ''
      readyBeforeWork = priorReady
    }
  } catch (cause) {
    const message = formError(cause, tr('memory.memoryEmbeddingSettings.qingHeShiCurrentIndexStatusHouZhongShi'))
    queueError.value = message
    rebuildFeedback.value = { kind: 'failure', message }
    void alertDialog(message, tr('memory.memoryEmbeddingSettings.weiNengConfirmRebuildRequest'))
  } finally {
    queueing.value = false
    refreshStatus()
  }
}

onMounted(load)
onScopeDispose(() => {
  disposed = true
  stopStatus()
  closeFailures()
  for (const timer of successTimers) clearTimeout(timer)
})
</script>

<template>
  <section class="memory-embedding-settings" :aria-label="tr('memory.memoryEmbeddingSettings.memoryXiangLiangModelSettings')">
    <p class="oc-muted">{{ tr('memory.memoryEmbeddingSettings.enableHouSystemHuiJiangMemoryEmbeddingFuWu') }}</p>
    <p v-if="loadError" class="oc-state-error" role="alert">{{ loadError }}</p>
    <el-button v-if="loadError && !current" @click="load">{{ tr('memory.memoryEmbeddingSettings.retry') }}</el-button>
    <el-form v-if="current" label-position="top" :disabled="busy" @submit.prevent="save">
      <el-form-item :label="tr('memory.memoryEmbeddingSettings.yuYiJianSuo')">
        <el-switch v-model="enabled" :aria-label="tr('memory.memoryEmbeddingSettings.enableYuYiJianSuo')" :disabled="clearKey" />
        <span class="oc-muted status-label">{{ current.pgvector ? tr('memory.memoryEmbeddingSettings.pgvectorAvailable') : tr('memory.memoryEmbeddingSettings.weiAnZhuangPgvectorShiYongCiJianSuo') }}</span>
      </el-form-item>
      <el-form-item label="API Base URL">
        <el-input v-model="baseURL" :placeholder="officialBaseURL" maxlength="2048" />
        <span class="oc-muted">{{ tr('memory.memoryEmbeddingSettings.zhiChiOpenaiJianRongJieUrlJiaEmbeddings') }}</span>
      </el-form-item>
      <el-form-item :label="tr('memory.memoryEmbeddingSettings.embeddingModelId')">
        <el-input v-model="model" maxlength="200" placeholder="text-embedding-3-small" />
      </el-form-item>
      <el-form-item :label="tr('memory.memoryEmbeddingSettings.xiangLiangWeiShu')">
        <el-input-number
          v-model="dimensions" :aria-label="tr('memory.memoryEmbeddingSettings.xiangLiangWeiShu')" :placeholder="tr('memory.memoryEmbeddingSettings.fuWuDefault')"
          :min="1" :max="16000" :precision="0" :controls="false"
        />
        <p v-if="dimensionChanged" class="oc-muted dimension-notice">{{ tr('memory.memoryEmbeddingSettings.gengGaiWeiShuXuYaoRebuildIndex') }}</p>
      </el-form-item>
      <el-form-item label="API Key">
        <el-input
          v-model="apiKey" type="password" autocomplete="new-password" maxlength="512"
          :disabled="clearKey" :placeholder="existingKey ? tr('memory.memoryEmbeddingSettings.yiConfigLiuKongBaoLiuYouMiYao') : tr('memory.memoryEmbeddingSettings.anFuWuYaoQiuTianXie')"
        />
        <span v-if="endpointChanged && current.has_key" class="oc-muted">{{ tr('memory.memoryEmbeddingSettings.saveXinAddressHuiQingChuDeMiYao') }}</span>
        <el-checkbox v-if="existingKey" v-model="clearKey">{{ tr('memory.memoryEmbeddingSettings.qingChuMiYaoBingTingYong') }}</el-checkbox>
      </el-form-item>
      <OutboundProxyFields v-model="proxy" :saved="current.proxy" />
      <el-button
        type="primary" native-type="submit" :aria-label="tr('memory.memoryEmbeddingSettings.save')" aria-describedby="memory-embedding-save-status"
        :aria-busy="saveFeedback.kind === 'loading'" :title="saveFeedback.message || undefined"
        :disabled="!dirty || !normalizedBaseURL || !model.trim() || needsKey"
      >
        <span class="button-feedback" :data-feedback="saveFeedback.kind" aria-hidden="true">
          <span>{{ tr('memory.memoryEmbeddingSettings.save') }}</span>
          <AppIcon v-if="saveFeedback.kind !== 'idle'" :name="icons[saveFeedback.kind]" :size="16" />
        </span>
      </el-button>
      <el-button
        class="embedding-feedback-button" :type="testFeedback.kind === 'failure' ? 'danger' : undefined"
        :aria-label="tr('memory.memoryEmbeddingSettings.testConnection')" aria-describedby="memory-embedding-test-status" :aria-busy="testFeedback.kind === 'loading'"
        :title="testFeedback.message || undefined" :disabled="!normalizedBaseURL || !model.trim()" @click="testConnection"
      >
        <span class="button-feedback" :data-feedback="testFeedback.kind" aria-hidden="true">
          <span>{{ tr('memory.memoryEmbeddingSettings.testConnection') }}</span>
          <AppIcon v-if="testFeedback.kind !== 'idle'" :name="icons[testFeedback.kind]" :size="16" />
        </span>
      </el-button>
      <el-button
        class="embedding-feedback-button" :type="rebuildFeedback.kind === 'failure' ? 'danger' : undefined"
        :aria-label="tr('memory.memoryEmbeddingSettings.rebuildQuanBuIndex')" aria-describedby="memory-embedding-rebuild-status"
        :aria-busy="rebuildFeedback.kind === 'loading'" :title="statusReadError || rebuildFeedback.message || undefined"
        :disabled="!canRebuild" @click="rebuild"
      >
        <span class="button-feedback rebuild-feedback" :data-feedback="rebuildFeedback.kind" aria-hidden="true">
          <span>{{ tr('memory.memoryEmbeddingSettings.rebuildQuanBuIndex') }}</span>
          <AppIcon
            v-if="rebuildFeedback.kind !== 'idle'"
            :name="rebuildFeedback.kind === 'loading' ? 'processing' : icons[rebuildFeedback.kind]" :size="16"
          />
        </span>
      </el-button>
      <span id="memory-embedding-save-status" class="oc-visually-hidden" role="status">{{ saveFeedback.message }}</span>
      <span id="memory-embedding-test-status" class="oc-visually-hidden" role="status">{{ testFeedback.message }}</span>
      <span id="memory-embedding-rebuild-status" class="oc-visually-hidden" role="status">{{ statusReadError || rebuildFeedback.message }}</span>
    </el-form>
    <ConfirmDialog
      v-if="failures" :model-value="true" :title="tr('memory.memoryEmbeddingSettings.memoryIndexRebuildFailed')" :message="failures.message"
      :confirm-text="tr('memory.memoryEmbeddingSettings.quanBuRebuild')" :cancel-text="tr('memory.memoryEmbeddingSettings.close')" width="520px" @confirm="submitRebuild()" @cancel="closeFailures"
    >
      <ul v-if="failures.items.length" class="rebuild-failures">
        <li v-for="item in failures.items" :key="item.id">
          <div>
            <strong>{{ item.summary }}</strong>
            <span>{{ item.reason === 'dimension_mismatch' ? tr('memory.memoryEmbeddingSettings.returnDeXiangLiangWeiShuBuFu') : tr('memory.memoryEmbeddingSettings.embeddingFuWuRequestFailed') }}</span>
          </div>
          <button v-if="item.can_write" type="button" :aria-label="tr('memory.memoryEmbeddingSettings.rebuildSummary', { summary: item.summary })" @click="submitRebuild(item)">{{ tr('memory.memoryEmbeddingSettings.rebuild') }}</button>
        </li>
      </ul>
      <p v-if="failures.loading" role="status">{{ tr('memory.memoryEmbeddingSettings.ongoingReadFailedTiaoMu') }}</p>
      <p v-else-if="!failures.items.length && !failures.error">{{ tr('memory.memoryEmbeddingSettings.currentZhangHaoMeiYouKeFailedTiaoMu') }}</p>
      <p v-if="failures.error" role="alert">{{ failures.error }}</p>
      <button v-if="!failures.loading && (failures.next || failures.error)" type="button" class="rebuild-next" @click="loadFailures(failures.next)">
        {{ failures.error ? tr('memory.memoryEmbeddingSettings.zhongShiRead') : tr('memory.memoryEmbeddingSettings.jiaZaiGengDuo') }}
      </button>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.memory-embedding-settings { max-width: 560px; }
.status-label { margin-left: 12px; }
.dimension-notice { width: 100%; margin: 0; }
.button-feedback {
  display: inline-grid;
  place-items: center;
}
.button-feedback > * { grid-area: 1 / 1; }
.button-feedback:not([data-feedback='idle']) > span { visibility: hidden; }
.button-feedback[data-feedback='success'] > svg { color: var(--oc-success); }
.embedding-feedback-button.el-button--danger:not(.is-dashed),
.embedding-feedback-button.el-button--danger:not(.is-dashed):is(:hover, :focus, :active) {
  --oc-button-disabled-bg: var(--oc-danger-bg);
  border-color: transparent;
}
.button-feedback[data-feedback='failure'] > svg,
.rebuild-feedback[data-feedback='loading'] > svg {
  width: 20px;
  height: 20px;
  stroke-width: 2.4;
}
.button-feedback[data-feedback='failure'] > svg {
  color: var(--oc-danger-ink);
  stroke: var(--oc-danger-ink);
}
.rebuild-feedback[data-feedback='loading'] > svg {
  color: var(--oc-action-ink);
  stroke: var(--oc-action-ink);
  transform-origin: center;
}
.rebuild-failures {
  list-style: none;
  margin: 0;
  padding: 0;
}
.rebuild-failures li {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 0;
  border-bottom: 1px solid var(--confirm-divider);
}
.rebuild-failures strong {
  display: block;
  overflow-wrap: anywhere;
}
.rebuild-failures span { color: var(--confirm-muted); }
.rebuild-failures button,
.rebuild-next {
  flex-shrink: 0;
  border: 0;
  padding: 6px;
  background: transparent;
  color: var(--confirm-primary);
  cursor: pointer;
}
.button-feedback[data-feedback='loading'] > svg { animation: embedding-feedback-spin 1s linear infinite; }
@keyframes embedding-feedback-spin {
  to { transform: rotate(360deg); }
}
@media (prefers-reduced-motion: reduce) {
  .button-feedback[data-feedback='loading'] > svg { animation: none; }
}
</style>
