<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { useListTable } from '@/composables/useListTable'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef } from 'vue'
import { auditApi, type AuditFilters, type AuditOperation, type AuditOptions } from '@/apis/audit'
import { auditAction, auditActor, auditBusinessDetails, auditDuration, auditOutcome, auditResourceName, auditResourceType, auditSummary } from '@/auditPresentation'
import { useAuth } from '@/stores/auth'
import { useMediaQuery } from '@/utils/viewport'
import ResourceSelect from '@/components/ResourceSelect.vue'
import CollectionState from '@/components/CollectionState.vue'
import AuditTimeline from '@/components/AuditTimeline.vue'
import AppIcon from '@/components/AppIcon.vue'

useListTable('listTable')

const { user } = useAuth()
const storageKey = `opscairn:audit-filters:${user.value?.id}`
const filterKeys = ['actor', 'source', 'action', 'resource_type', 'resource_name', 'start', 'end'] as const
const pageSizes = [20, 50, 100]
// On small desktops the fixed action column would cover the result.
// Mobile uses the standard stacked cards and keeps every field label.
const compact = useMediaQuery('(min-width: 1025px) and (max-width: 1385px)')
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
const dates = ref<[Date, Date] | null>(initial?.filters.start && initial.filters.end
  ? [new Date(initial.filters.start), new Date(initial.filters.end)] : null)
const filters = ref<AuditFilters>(initial?.filters ?? {})
const items = shallowRef<AuditOperation[]>([])
const loading = ref(true)
const failed = ref(false)
const page = ref(initial?.page ?? 1)
const pageSize = ref(initial?.pageSize ?? 50)
const total = ref(0)
const snapshot = ref(initial?.snapshot)
const selected = shallowRef<AuditOperation>()
const toolbar = ref<HTMLElement>()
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
    const { page, pageSize, snapshot } = saved
    if (!pageSizes.includes(pageSize)) return { filters }
    if (Number.isSafeInteger(page) && page > 1 && typeof snapshot === 'string' && snapshot) {
      return { filters, pageSize: pageSize as number, page: page as number, snapshot }
    }
    return { filters, pageSize: pageSize as number }
  } catch { /* Filtering works without browser storage. */ }
}

function persist() {
  try {
    sessionStorage.setItem(storageKey, JSON.stringify({
      filters: filters.value,
      pageSize: pageSize.value,
      page: page.value,
      snapshot: page.value > 1 ? snapshot.value : undefined,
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

function formatTime(value: string) {
  return new Date(value).toLocaleString(locale.value, { hour12: false })
}

async function load(scrollToTop = false) {
  clearTimeout(searchTimer)
  request?.abort()
  const controller = new AbortController()
  request = controller
  loading.value = true
  failed.value = false
  try {
    const result = await auditApi.list({
      ...filters.value, page: page.value, limit: pageSize.value, snapshot: snapshot.value,
    }, controller.signal)
    if (controller.signal.aborted || request !== controller) return
    items.value = result.items
    page.value = result.page
    total.value = result.total
    snapshot.value = result.snapshot
    persist()
    if (scrollToTop) {
      await nextTick()
      toolbar.value?.scrollIntoView({ block: 'start' })
    }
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
  page.value = 1
  snapshot.value = undefined
  return true
}

function refresh() {
  page.value = 1
  snapshot.value = undefined
  apply()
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
  searchTimer = setTimeout(() => void load(), 300)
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

function changePage(value: number) {
  if (loading.value || value === page.value || !Number.isSafeInteger(value) || value < 1) return
  page.value = value
  void load(true)
}

function changeSize(value: number) {
  if (loading.value || value === pageSize.value) return
  pageSize.value = value
  page.value = 1
  snapshot.value = undefined
  void load(true)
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
    <div ref="toolbar" class="oc-list-toolbar">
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
            <el-option v-if="draft.action && !options.actions.some(item => item.value === draft.action)" :value="draft.action" :label="auditAction(draft.action)" />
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
          <el-button :loading="loading" @click="refresh">
            <template #icon><AppIcon name="refresh" :size="15" /></template>
            {{ tr('audit.auditLogView.refresh') }}
          </el-button>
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
      @retry="refresh"
      @clear="reset"
    >
      <el-table ref="listTable" v-responsive-table class="audit-table oc-list-surface" :data="items" row-key="id" :aria-label="tr('audit.auditLogView.shenJiJiLu')">
        <el-table-column class-name="oc-mobile-full" :label="tr('audit.auditLogView.time')" :min-width="compact ? 158 : 180">
          <template #default="{ row }">
            <time :datetime="row.created_at" :title="row.created_at">{{ formatTime(row.created_at) }}</time>
          </template>
        </el-table-column>
        <el-table-column :label="tr('audit.auditLogView.actionZhe')" :min-width="compact ? 96 : 108" show-overflow-tooltip>
          <template #default="{ row }">{{ auditActor(row) }}</template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-primary" :label="tr('audit.auditLogView.actions')" :min-width="compact ? 146 : 186" show-overflow-tooltip>
          <template #default="{ row }">
            <span>{{ auditAction(row.action, row.detail) }}</span>
            <span v-if="compact" class="audit-secondary">{{ auditSummary(row.detail, row.action) }}</span>
          </template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-full" :label="tr('audit.auditLogView.ziYuan')" :min-width="compact ? 152 : 188" show-overflow-tooltip>
          <template #default="{ row }">
            <span v-if="row.detail.resource_type !== 'unknown' && auditResourceType(row.detail.resource_type)" class="audit-resource-type">{{ auditResourceType(row.detail.resource_type) }}</span>
            <span v-else-if="!row.detail.resource_name" class="audit-empty">—</span>
            <span v-if="row.detail.resource_name">{{ auditResourceName(row.detail) }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="tr('audit.auditLogView.result')" width="126">
          <template #default="{ row }">
            <span class="audit-outcome" :class="`outcome-${row.status || row.detail.outcome}`">{{ auditOutcome(row.action, row.detail, row.status) || '—' }}</span>
            <span v-if="compact && row.duration_ms != null" class="audit-secondary audit-duration">{{ auditDuration(row.duration_ms) }}</span>
          </template>
        </el-table-column>
        <el-table-column v-if="!compact" :label="tr('audit.auditLogView.duration')" width="96" show-overflow-tooltip>
          <template #default="{ row }">
            <span v-if="row.duration_ms != null" class="audit-duration">{{ auditDuration(row.duration_ms) }}</span>
            <span v-else class="audit-empty">—</span>
          </template>
        </el-table-column>
        <el-table-column v-if="!compact" class-name="oc-mobile-full" :label="tr('audit.auditLogView.description')" min-width="164" show-overflow-tooltip>
          <template #default="{ row }">
            <span v-if="auditSummary(row.detail, row.action)">{{ auditSummary(row.detail, row.action) }}</span>
            <span v-else class="audit-empty">—</span>
          </template>
        </el-table-column>
        <el-table-column label="" width="72" fixed="right" class-name="oc-action-cell oc-mobile-actions">
          <template #default="{ row }">
            <el-button link type="primary" :disabled="loading" @click="selected = row">{{ tr('audit.auditLogView.xiangQing') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
    </CollectionState>
    <footer v-if="!failed && total > 0" class="audit-pagination">
      <el-pagination
        :total="total"
        :page-sizes="pageSizes"
        :page-size="pageSize"
        :current-page="page"
        :pager-count="5"
        :disabled="loading"
        layout="total, sizes, prev, pager, next, jumper"
        @update:current-page="changePage"
        @update:page-size="changeSize"
      />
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
          <dt>{{ tr('audit.auditLogView.kaiShiTime') }}</dt>
          <dd>{{ formatTime(selected.started_at) }}</dd>
          <template v-if="selected.duration_ms != null">
            <dt>{{ tr('audit.auditLogView.duration') }}</dt>
            <dd>{{ auditDuration(selected.duration_ms) }}</dd>
          </template>
          <dt>{{ tr('audit.auditLogView.actionZhe') }}</dt>
          <dd>{{ auditActor(selected) }}</dd>
          <template v-for="detail in details" :key="detail.key ?? detail.label">
            <dt>{{ detail.label }}</dt>
            <dd>{{ detail.value }}</dd>
          </template>
        </dl>
        <AuditTimeline v-if="snapshot" :key="selected.id" :operation="selected" :snapshot="snapshot" />
      </template>
    </el-drawer>
  </section>
</template>

<style scoped>
.oc-list-toolbar {
  container-type: inline-size;
  scroll-margin-top: 24px;
}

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
  gap: 8px;
}

.audit-filter-actions .el-button {
  margin: 0;
}

.audit-duration {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.audit-secondary {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  font-size: 12px;
  color: var(--oc-muted);
}

.audit-outcome {
  color: var(--oc-muted);
  word-break: normal;
}

.outcome-succeeded,
.outcome-committed {
  color: var(--el-color-success);
}

.outcome-partial,
.outcome-expired,
.outcome-pending {
  color: var(--el-color-warning);
}

.outcome-failed,
.outcome-denied {
  color: var(--el-color-danger);
}

.audit-pagination {
  container-type: inline-size;
  padding-block: 14px;
  border-top: 1px solid var(--oc-border);
  background: var(--theme-oc-surface, var(--oc-surface));
}

.audit-pagination :deep(.el-pagination) {
  --el-pagination-bg-color: transparent;
  --el-pagination-button-disabled-bg-color: transparent;
  --el-pagination-button-color: var(--oc-secondary);
  --el-pagination-font-size: 13px;
  justify-content: flex-end;
  font-variant-numeric: tabular-nums;
}

.audit-pagination :deep(.el-pager li) {
  font-weight: 400;
  border-radius: var(--oc-radius-control);
}

.audit-pagination :deep(.el-pager li.is-active) {
  background: var(--oc-selected);
  font-weight: 600;
}

.audit-pagination :deep(.el-pagination__total) {
  margin-right: auto;
  color: var(--oc-secondary);
}

@media (min-width: 1025px) {
  .audit-pagination {
    position: sticky;
    bottom: -24px;
    z-index: 4;
    padding-inline: 12px;
  }
}

@container (max-width: 760px) {
  .audit-pagination :deep(.el-pagination) {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: 12px 0;
  }

  .audit-pagination :deep(.el-pagination__total) { grid-column: 1 / 3; grid-row: 1; }
  .audit-pagination :deep(.el-pagination__sizes) { grid-column: 2 / 4; grid-row: 1; justify-self: end; }
  .audit-pagination :deep(.el-pagination__jump) { grid-column: 1 / -1; justify-self: end; }
  .audit-pagination :deep(.el-pagination__jump),
  .audit-pagination :deep(.btn-prev),
  .audit-pagination :deep(.btn-next) { margin: 0; }
  .audit-pagination :deep(.el-pager) { justify-content: center; }
  .audit-pagination :deep(.el-pager li) { min-width: min(36px, 10cqi); }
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

@container (max-width: 1180px) {
  .audit-filters {
    grid-template-columns: repeat(3, minmax(0, 1fr)) minmax(max-content, 1fr);
  }

  .audit-time {
    grid-column: span 2;
  }
}

@container (max-width: 780px) {
  .audit-filters {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 1024px) {
  .audit-table :deep(td:has(.audit-empty)) {
    display: none;
  }
}

@container (max-width: 600px) {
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
}

@media (max-width: 640px) {
  .audit-detail-fields {
    grid-template-columns: minmax(0, 30%) minmax(0, 1fr);
    gap: 10px 12px;
    overflow-wrap: anywhere;
  }
}
</style>
