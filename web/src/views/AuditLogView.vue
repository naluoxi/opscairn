<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { useListTable } from '@/composables/useListTable'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { auditApi, type AuditFilters, type AuditLog, type AuditOptions } from '@/apis/audit'
import { auditAction, auditActor, auditBusinessDetails, auditOutcome, auditResourceName, auditResourceType, auditSummary } from '@/auditPresentation'
import { useAuth } from '@/stores/auth'
import ResourceSelect from '@/components/ResourceSelect.vue'
import CollectionState from '@/components/CollectionState.vue'

useListTable('listTable')

const { user } = useAuth()
const storageKey = `opscairn:audit-filters:${user.value?.id}`
const filterKeys = ['actor', 'source', 'action', 'resource_type', 'resource_name', 'start', 'end'] as const
const initial = restore()
const draft = reactive({
  actor: initial?.filters.actor ?? '',
  source: initial?.filters.source ?? '',
  action: initial?.filters.action ?? '',
  resource_type: initial?.filters.resource_type ?? '',
  resource_name: initial?.filters.resource_name ?? '',
})
const options = ref<AuditOptions>({ sources: [], actions: [], resource_types: [] })
const optionsFailed = ref(false)
const optionsLoading = ref(false)
const technical = ref<string[]>([])
const dates = ref<[Date, Date] | null>(initial?.filters.start && initial.filters.end
  ? [new Date(initial.filters.start), new Date(initial.filters.end)] : null)
const filters = ref<AuditFilters>(initial?.filters ?? {})
const items = ref<AuditLog[]>([])
const loading = ref(true)
const failed = ref(false)
const cursorStack = ref(initial?.cursors ?? [''])
const pageIndex = ref(initial?.pageIndex ?? 0)
const nextCursor = ref('')
const selected = ref<AuditLog>()
let request: AbortController | undefined
let searchTimer: ReturnType<typeof setTimeout> | undefined

const sources = computed(() => {
  const values = options.value.sources?.map(item => item.value) ?? []
  return ['mcp', 'ssh_gateway'].filter(value => values.includes(value) || draft.source === value)
})
const searching = computed(() => Object.values(filters.value).some(Boolean))
const details = computed(() => selected.value ? auditBusinessDetails(selected.value) : [])

function restore() {
  try {
    const saved = JSON.parse(sessionStorage.getItem(storageKey) ?? 'null')
    if (!saved) return
    const filters: AuditFilters = {}
    for (const key of filterKeys) {
      const value = saved.filters?.[key]
      if (typeof value === 'string' && value) filters[key] = value
    }
    if (!filters.start || !filters.end || !Number.isFinite(Date.parse(filters.start)) || !Number.isFinite(Date.parse(filters.end))) {
      delete filters.start
      delete filters.end
    }
    const { cursors, pageIndex } = saved
    if (Array.isArray(cursors) && cursors[0] === '' && cursors.slice(1).every(cursor => typeof cursor === 'string' && cursor)
        && Number.isInteger(pageIndex) && pageIndex >= 0 && pageIndex < cursors.length) {
      return { filters, cursors: cursors as string[], pageIndex: pageIndex as number }
    }
    return { filters, cursors: [''], pageIndex: 0 }
  } catch { /* Filtering works without browser storage. */ }
}

function persist() {
  try {
    sessionStorage.setItem(storageKey, JSON.stringify({
      filters: filters.value,
      cursors: cursorStack.value,
      pageIndex: pageIndex.value,
    }))
  } catch { /* Filtering works without browser storage. */ }
}

async function loadOptions() {
  optionsLoading.value = true
  optionsFailed.value = false
  try {
    options.value = await auditApi.options()
  } catch {
    optionsFailed.value = true
  } finally {
    optionsLoading.value = false
  }
}

function showDetail(item: AuditLog) {
  technical.value = []
  selected.value = item
}

function formatTime(value: string) {
  return new Date(value).toLocaleString(locale.value, { hour12: false })
}

async function load() {
  clearTimeout(searchTimer)
  request?.abort()
  const controller = new AbortController()
  request = controller
  loading.value = true
  failed.value = false
  try {
    const cursor = cursorStack.value[pageIndex.value] || undefined
    const result = await auditApi.list({ ...filters.value, cursor, limit: 50 }, controller.signal)
    if (controller.signal.aborted || request !== controller) return
    items.value = result.items
    nextCursor.value = result.next_cursor
  } catch {
    if (!controller.signal.aborted) failed.value = true
  } finally {
    if (request === controller) loading.value = false
  }
}

function updateFilters() {
  const current: AuditFilters = {
    actor: draft.actor?.trim() || undefined,
    source: draft.source || undefined,
    action: draft.action || undefined,
    resource_type: draft.resource_type || undefined,
    resource_name: draft.resource_name?.trim() || undefined,
    start: dates.value?.[0].toISOString(),
    end: dates.value?.[1].toISOString(),
  }
  if (filterKeys.every(key => current[key] === filters.value[key])) return false
  filters.value = current
  cursorStack.value = ['']
  pageIndex.value = 0
  nextCursor.value = ''
  persist()
  return true
}

function apply() {
  updateFilters()
  void load()
}

function scheduleSearch() {
  if (!updateFilters()) return
  request?.abort()
  request = undefined
  loading.value = true
  failed.value = false
  clearTimeout(searchTimer)
  searchTimer = setTimeout(load, 300)
}

function submitSearch(event: KeyboardEvent) {
  if (event.isComposing) return
  event.preventDefault()
  apply()
}

function reset() {
  Object.assign(draft, { actor: '', source: '', action: '', resource_type: '', resource_name: '' })
  dates.value = null
  apply()
}

function previous() {
  if (loading.value || pageIndex.value === 0) return
  pageIndex.value--
  persist()
  void load()
}

function next() {
  if (loading.value || failed.value || !nextCursor.value) return
  cursorStack.value = [...cursorStack.value.slice(0, pageIndex.value + 1), nextCursor.value]
  pageIndex.value++
  persist()
  void load()
}

onMounted(() => {
  void loadOptions()
  void load()
})
onBeforeUnmount(() => {
  clearTimeout(searchTimer)
  request?.abort()
})
</script>

<template>
  <section class="oc-page audit-page">
    <div class="oc-list-toolbar">
      <el-form class="audit-filters" :aria-label="tr('audit.auditLogView.shenJiShaiXuan')" @submit.prevent="apply">
        <el-form-item class="audit-time">
          <el-date-picker
            v-model="dates"
            type="datetimerange"
            :start-placeholder="tr('audit.auditLogView.kaiShiTime')"
            :end-placeholder="tr('audit.auditLogView.jieShuTime')"
            :range-separator="tr('audit.auditLogView.zhi')"
            format="YYYY-MM-DD HH:mm"
            :aria-label="tr('audit.auditLogView.shenJiTimeFanWei')"
            clearable
            @change="apply"
          />
        </el-form-item>
        <el-form-item>
          <el-input v-model="draft.actor" :placeholder="tr('audit.auditLogView.actionZhe')" :aria-label="tr('audit.auditLogView.actionZhe')" clearable @input="scheduleSearch" @keydown.enter="submitSearch" />
        </el-form-item>
        <el-form-item>
          <ResourceSelect
            v-model="draft.source" :placeholder="tr('audit.auditLogView.source')" :aria-label="tr('audit.auditLogView.source')"
            :loading="optionsLoading" :empty-values="[undefined, null]" @change="apply"
          >
            <el-option value="" :label="tr('audit.auditLogView.source')" />
            <el-option v-for="source in sources" :key="source" :value="source" :label="source === 'mcp' ? 'MCP' : tr('settings.sshGateway.server')" />
          </ResourceSelect>
        </el-form-item>
        <el-form-item>
          <ResourceSelect v-model="draft.action" :placeholder="tr('audit.auditLogView.actions')" :aria-label="tr('audit.auditLogView.actions')" filterable clearable :loading="optionsLoading" @change="apply">
            <el-option v-for="item in options.actions" :key="item.value" :value="item.value" :label="auditAction(item.value)" />
          </ResourceSelect>
        </el-form-item>
        <el-form-item>
          <ResourceSelect v-model="draft.resource_type" :placeholder="tr('audit.auditLogView.ziYuanType')" :aria-label="tr('audit.auditLogView.ziYuanType')" clearable :loading="optionsLoading" @change="apply">
            <el-option v-for="item in options.resource_types" :key="item.value" :value="item.value" :label="auditResourceType(item.value)" />
          </ResourceSelect>
        </el-form-item>
        <el-form-item>
          <el-input v-model="draft.resource_name" :placeholder="tr('audit.auditLogView.ziYuanName')" :aria-label="tr('audit.auditLogView.ziYuanName')" clearable @input="scheduleSearch" @keydown.enter="submitSearch" />
        </el-form-item>
        <div class="audit-filter-actions">
          <el-button :disabled="!searching" @click="reset">{{ tr('audit.auditLogView.reset') }}</el-button>
        </div>
      </el-form>
    </div>
    <div v-if="optionsFailed" class="audit-filter-error" role="alert">
      <span>{{ tr('audit.auditLogView.shaiXuanXuanXiangLoadFailed') }}</span>
      <el-button link type="primary" :loading="optionsLoading" @click="loadOptions">{{ tr('audit.auditLogView.retry') }}</el-button>
    </div>
    <CollectionState
      :loading="loading"
      :error="failed ? tr('audit.auditLogView.shenJiJiLuLoadFailed') : ''"
      :count="items.length"
      :searching="searching"
      :empty-text="tr('audit.auditLogView.zanWuShenJiJiLu')"
      @retry="load"
      @clear="reset"
    >
      <el-table ref="listTable" v-responsive-table class="audit-table oc-list-surface" :data="items" row-key="id" :aria-label="tr('audit.auditLogView.shenJiJiLu')">
        <el-table-column class-name="oc-mobile-full" :label="tr('audit.auditLogView.time')" min-width="180">
          <template #default="{ row }">
            <time :datetime="row.created_at" :title="row.created_at">{{ formatTime(row.created_at) }}</time>
          </template>
        </el-table-column>
        <el-table-column :label="tr('audit.auditLogView.actionZhe')" min-width="120" show-overflow-tooltip>
          <template #default="{ row }">{{ auditActor(row) }}</template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-primary" :label="tr('audit.auditLogView.actions')" min-width="220" show-overflow-tooltip>
          <template #default="{ row }">{{ auditAction(row.action, row.detail) }}</template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-full" :label="tr('audit.auditLogView.ziYuan')" min-width="210" show-overflow-tooltip>
          <template #default="{ row }">
            <span v-if="row.detail.resource_type !== 'unknown' && auditResourceType(row.detail.resource_type)" class="audit-resource-type">{{ auditResourceType(row.detail.resource_type) }}</span>
            <span v-else-if="!row.detail.resource_name" class="audit-empty">—</span>
            <span v-if="row.detail.resource_name">{{ auditResourceName(row.detail) }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="tr('audit.auditLogView.result')" width="132">
          <template #default="{ row }">
            <span class="audit-outcome" :class="`outcome-${row.detail.outcome}`">{{ auditOutcome(row.action, row.detail) || '—' }}</span>
          </template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-full" :label="tr('audit.auditLogView.description')" min-width="180" show-overflow-tooltip>
          <template #default="{ row }">
            <span v-if="auditSummary(row.detail)">{{ auditSummary(row.detail) }}</span>
            <span v-else class="audit-empty">—</span>
          </template>
        </el-table-column>
        <el-table-column label="" width="72" fixed="right" class-name="oc-action-cell oc-mobile-actions">
          <template #default="{ row }">
            <el-button link type="primary" @click="showDetail(row)">{{ tr('audit.auditLogView.xiangQing') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
    </CollectionState>
    <footer v-if="items.length || pageIndex" class="audit-pagination">
      <el-button :disabled="loading || pageIndex === 0" @click="previous">{{ tr('audit.auditLogView.shangYiYe') }}</el-button>
      <span>{{ tr('audit.auditLogView.diYe', { pageIndex: pageIndex + 1 }) }}</span>
      <el-button :disabled="loading || failed || !nextCursor" @click="next">{{ tr('audit.auditLogView.xiaYiYe') }}</el-button>
    </footer>
    <el-drawer
      :model-value="Boolean(selected)"
      :title="tr('audit.auditLogView.shenJiXiangQing')"
      size="min(620px, 100vw)"
      class="audit-detail"
      @update:model-value="(value: boolean) => { if (!value) selected = undefined }"
    >
      <template v-if="selected">
        <dl class="audit-detail-fields">
          <dt>{{ tr('audit.auditLogView.time') }}</dt>
          <dd>{{ formatTime(selected.created_at) }}</dd>
          <dt>{{ tr('audit.auditLogView.actionZhe') }}</dt>
          <dd>{{ auditActor(selected) }}</dd>
          <template v-for="detail in details" :key="detail.key ?? detail.label">
            <dt>{{ detail.label }}</dt>
            <dd>{{ detail.value }}</dd>
          </template>
        </dl>
        <el-collapse v-model="technical" class="audit-technical">
          <el-collapse-item :title="tr('audit.auditLogView.jiShuXiangQing')" name="technical">
            <dl class="audit-detail-fields">
              <dt>{{ tr('audit.auditLogView.jiLuId') }}</dt>
              <dd class="audit-code">{{ selected.id }}</dd>
              <dt>{{ tr('audit.auditLogView.actionZheBiaoShi') }}</dt>
              <dd class="audit-code">{{ selected.actor }}</dd>
              <dt>{{ tr('audit.auditLogView.shiJianDaiMa') }}</dt>
              <dd class="audit-code">{{ selected.action }}</dd>
              <dt>{{ tr('audit.auditLogView.ziYuanBiaoShi') }}</dt>
              <dd class="audit-code">{{ selected.target || '—' }}</dd>
            </dl>
            <pre class="audit-json audit-code">{{ JSON.stringify(selected.detail, null, 2) }}</pre>
          </el-collapse-item>
        </el-collapse>
      </template>
    </el-drawer>
  </section>
</template>

<style scoped>
.audit-filters {
  display: grid;
  grid-template-columns: minmax(310px, 1.8fr) repeat(5, minmax(110px, 1fr)) auto;
  align-items: start;
  gap: 12px;
}

.audit-filters .el-form-item {
  margin: 0;
  min-width: 0;
}

.audit-time :deep(.el-date-editor) {
  width: 100%;
}

.audit-filter-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
}

.audit-code {
  font-family: var(--oc-font-mono, "SFMono-Regular", Consolas, monospace);
  font-size: 12px;
}

.audit-outcome {
  color: var(--oc-muted);
  word-break: normal;
}

.outcome-succeeded {
  color: var(--el-color-success);
}

.outcome-failed,
.outcome-denied {
  color: var(--el-color-danger);
}

.audit-pagination {
  display: flex;
  justify-content: flex-end;
  align-items: center;
  gap: 12px;
  margin-top: 20px;
  color: var(--oc-secondary);
  font-size: 13px;
}

.audit-detail-fields {
  display: grid;
  grid-template-columns: 110px minmax(0, 1fr);
  gap: 16px 20px;
  margin: 0;
  font-size: 13px;
}

.audit-detail-fields dt {
  color: var(--oc-muted);
}

.audit-detail-fields dd {
  margin: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  line-height: 1.6;
}

.audit-resource-type {
  display: block;
  color: var(--oc-secondary);
  margin-bottom: 2px;
}

.audit-filter-error {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 16px;
  color: var(--el-color-danger);
  font-size: 13px;
}

.audit-technical {
  margin-top: 28px;
}

.audit-json {
  margin: 20px 0 0;
  max-height: 360px;
  overflow: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  line-height: 1.7;
}

@media (max-width: 1400px) {
  .audit-filters {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }

  .audit-time {
    grid-column: span 2;
  }
}

@media (max-width: 1024px) {
  .audit-table :deep(td:has(.audit-empty)) {
    display: none;
  }
}

@media (max-width: 640px) {
  .audit-filters {
    grid-template-columns: minmax(0, 1fr);
  }

  .audit-time {
    grid-column: auto;
  }

  .audit-time :deep(.el-range-editor) {
    display: grid;
    grid-template-columns: 24px minmax(0, 1fr) 24px;
    gap: 0 8px;
    height: auto;
    padding: 0 12px;
  }

  .audit-time :deep(.el-range-input) {
    grid-column: 2;
    width: 100%;
    min-width: 0;
    height: var(--oc-list-control-height);
    text-align: left;
    font-size: 16px;
  }

  .audit-time :deep(.el-range-input:first-of-type),
  .audit-time :deep(.el-range__icon) {
    grid-row: 1;
  }

  .audit-time :deep(.el-range-input:last-of-type),
  .audit-time :deep(.el-range-separator) {
    grid-row: 2;
  }

  .audit-time :deep(.el-range__icon),
  .audit-time :deep(.el-range-separator) {
    grid-column: 1;
    width: auto;
    margin: 0;
    padding: 0;
  }

  .audit-time :deep(.el-range__close-icon) {
    grid-column: 3;
    grid-row: 1 / 3;
  }

  .audit-filter-actions .el-button {
    flex: 1;
    margin-left: 0;
  }

  .audit-pagination {
    justify-content: space-between;
  }

  .audit-pagination .el-button {
    margin-left: 0;
  }

  .audit-detail-fields {
    grid-template-columns: minmax(0, 1fr);
    gap: 6px;
    font-size: 14px;
  }

  .audit-detail-fields dd {
    margin-bottom: 12px;
  }
}
</style>
