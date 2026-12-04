<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useAlertDialog } from '@/utils/dialogs'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import { formError } from '@/utils/forms'
import { databaseApi, type DatabaseConnection, type SQLHistoryEntry } from '@/apis/databases'
import AppIcon from './AppIcon.vue'

const alertDialog = useAlertDialog()
const props = defineProps<{ connection: DatabaseConnection; owner: string }>()
const emit = defineEmits<{ close: [reason?: string]; load: [sql: string] }>()
const { state: copyState, copy, reset: resetCopy } = useCopyFeedback()
const entries = ref<SQLHistoryEntry[]>([])
const more = ref(false)
const loading = ref(false)
const listError = ref<'' | 'older' | 'refresh'>('')
const selected = ref('')
const statement = ref<string>()
const detailError = ref(false)
let detailRequest = 0
let open = true
onBeforeUnmount(() => { open = false })
onMounted(() => { void fetchPage() })

function denied(error: unknown) {
  const status = (error as { response?: { status: number } }).response?.status
  if (status === 401 || status === 403 || status === 404) {
    emit('close', status === 401 ? undefined : tr('database.sqlExecutionHistory.executeLiShiYiBuKeFangWen'))
    return true
  }
  return false
}

async function fetchPage(older = false) {
  if (loading.value) return
  loading.value = true
  if (!older) {
    resetCopy()
    selected.value = ''
    statement.value = undefined
    detailRequest++
  }
  try {
    const before = older ? entries.value[entries.value.length - 1]?.id : undefined
    const page = await databaseApi.history(props.connection.id, props.owner, before)
    if (!open) return
    listError.value = ''
    entries.value = older ? [...entries.value, ...page.entries] : page.entries
    more.value = page.more
  } catch (error) {
    if (open && !denied(error)) {
      listError.value = older ? 'older' : 'refresh'
      void alertDialog(formError(error, tr('database.sqlExecutionHistory.executeLiShiReadFailed')), tr('database.sqlExecutionHistory.cannotReadExecuteLiShi'))
    }
  } finally { loading.value = false }
}

async function read(id: string) {
  const ticket = ++detailRequest
  selected.value = id
  statement.value = undefined
  detailError.value = false
  try {
    const result = await databaseApi.historySQL(props.connection.id, props.owner, id)
    if (open && ticket === detailRequest) statement.value = result.sql
  } catch (error) {
    if (open && ticket === detailRequest && !denied(error)) {
      detailError.value = true
      void alertDialog(formError(error, tr('database.sqlExecutionHistory.sqlQuanWenReadFailed')), tr('database.sqlExecutionHistory.cannotReadSql'))
    }
  }
}
function toggle(id: string) {
  resetCopy()
  if (selected.value !== id) { void read(id); return }
  selected.value = ''
  statement.value = undefined
  detailRequest++
}

async function copySQL(value: string) {
  await copy(value)
  if (copyState.value === 'failed') void alertDialog(tr('database.sqlExecutionHistory.guanBiTiShiHouKeShouDongCopy'), tr('database.sqlExecutionHistory.cannotXieRuJianTieBan'))
}

const day = computed(() => new Intl.DateTimeFormat(locale.value, { dateStyle: 'long' }))
const clock = computed(() => new Intl.DateTimeFormat(locale.value, { timeStyle: 'medium', hour12: false }))
const days = computed(() => {
  const groups: { label: string; entries: SQLHistoryEntry[] }[] = []
  for (const entry of entries.value) {
    const label = day.value.format(new Date(entry.started_at || entry.created_at))
    const previous = groups[groups.length - 1]
    if (previous?.label === label) previous.entries.push(entry)
    else groups.push({ label, entries: [entry] })
  }
  return groups
})
function duration(ms: number) {
  return ms < 1000 ? ms + ' ms' : (ms / 1000).toLocaleString(locale.value, { maximumFractionDigits: 2 }) + ' s'
}
function outcome(item: SQLHistoryEntry) {
  if (item.status === 'succeeded') return tr('database.sqlExecutionHistory.executeSuccess')
  if (item.status === 'running') return tr('database.sqlExecutionHistory.executing')
  if (item.status === 'failed') return tr('database.databaseSession.readChuCuo')
  if (item.status === 'partial') return tr('database.sqlExecutionHistory.buFenExecute')
  return item.database_error ? tr('database.sqlExecutionHistory.databaseBaoCuo') : tr('database.sqlExecutionHistory.resultDaiHeShi')
}
</script>

<template>
  <el-dialog
    :model-value="true" :title="tr('database.sqlExecutionHistory.executeLiShi')" width="680px" append-to-body :show-close="false"
    class="sql-history-dialog" @close="emit('close')"
  >
    <template #header="{ close, titleId }">
      <div class="history-heading">
        <div class="history-title">
          <h2 :id="titleId">{{ tr('database.sqlExecutionHistory.executeLiShi') }}</h2>
          <span :title="connection.name">{{ connection.name }}</span>
        </div>
        <button type="button" class="history-icon" :aria-label="tr('database.sqlExecutionHistory.refreshExecuteLiShi')" :title="tr('database.sqlExecutionHistory.refreshExecuteLiShi')"
          :disabled="loading" @click="fetchPage()"><AppIcon name="refresh" :size="17" /></button>
        <button type="button" class="history-icon" :aria-label="tr('database.sqlExecutionHistory.guanBiExecuteLiShi')" :title="tr('database.sqlExecutionHistory.guanBiExecuteLiShi')"
          @click="close"><AppIcon name="close" :size="18" /></button>
      </div>
    </template>
    <div class="history-list">
      <section v-for="group in days" :key="group.entries[0].id">
        <h3 class="history-day">{{ group.label }}</h3>
        <article v-for="item in group.entries" :key="item.id" class="history-row">
          <button class="history-summary" type="button" :aria-expanded="selected === item.id"
            :aria-controls="selected === item.id ? 'history-detail-' + item.id : undefined" @click="toggle(item.id)">
            <span class="history-meta">
              <span class="history-status" :class="item.status">{{ outcome(item) }}</span>
              <span v-if="item.elapsed_ms != null" class="history-duration">{{ duration(item.elapsed_ms) }}</span>
              <time :datetime="item.started_at || item.created_at" :title="item.started_at ? tr('database.sqlExecutionHistory.executeTime') : tr('database.sqlExecutionHistory.jiLuChuangJianTime')">{{
                item.started_at ? clock.format(new Date(item.started_at)) : tr('database.sqlExecutionHistory.recordedAt', { time: clock.format(new Date(item.created_at)) })
              }}</time>
              <AppIcon name="chevronDown" :size="16" />
            </span>
            <code v-if="selected !== item.id" class="history-preview">{{ item.preview }}</code>
          </button>
          <div v-if="selected === item.id" :id="'history-detail-' + item.id" class="history-detail">
            <template v-if="statement !== undefined">
              <pre tabindex="0" :aria-label="tr('database.sqlExecutionHistory.liShiSqlQuanWen')">{{ statement }}</pre>
              <p v-if="item.status === 'partial'" class="history-uncertain">{{ tr('database.sqlExecutionHistory.xianShiYuanBatchHouXuJuWeiExecute') }}</p>
              <p v-else-if="item.database_error && item.status === 'unknown'" class="history-uncertain">{{ tr('database.sqlExecutionHistory.againExecuteQianQingHeShiActionDeResult') }}</p>
              <div class="history-actions">
                <button type="button" class="history-copy" @click="copySQL(statement)">
                  <AppIcon :name="copyState === 'copied' ? 'check' : 'clipboard'" :size="15" />
                  <span aria-live="polite">{{ copyState === 'copied' ? tr('database.sqlExecutionHistory.copied') : tr('database.sqlExecutionHistory.copySql') }}</span>
                </button>
                <button type="button" class="history-open" @click="emit('load', statement)">{{ tr('database.sqlExecutionHistory.zaiXinBiaoQianOpen') }}</button>
              </div>
            </template>
            <button v-else-if="detailError" type="button" @click="read(item.id)">{{ tr('database.sqlExecutionHistory.againReadSql') }}</button>
            <span v-else role="status">{{ tr('database.sqlExecutionHistory.ongoingReadSql') }}</span>
          </div>
        </article>
      </section>
      <p v-if="!entries.length && !loading && !listError" class="history-empty">{{ tr('database.sqlExecutionHistory.zanWuExecuteJiLu') }}</p>
      <p v-if="!entries.length && loading" class="history-empty" role="status">{{ tr('database.sqlExecutionHistory.ongoingReadExecuteLiShi') }}</p>
      <div v-if="listError || more" class="history-footer">
        <button type="button" :disabled="loading" @click="fetchPage(listError ? listError === 'older' : more)">{{ loading ? tr('database.sqlExecutionHistory.ongoingRead') : listError ? tr('database.sqlExecutionHistory.againRead') : tr('database.sqlExecutionHistory.chaKanGengZaoJiLu') }}</button>
      </div>
    </div>
  </el-dialog>
</template>

<style scoped>
:global(.sql-history-dialog.el-dialog) {
  display: flex;
  flex-direction: column;
  max-height: 78dvh;
  padding: 0;
  overflow: hidden;
}
:global(.sql-history-dialog > .el-dialog__header) {
  flex: none;
  padding: 12px 16px 12px 22px;
  margin: 0;
  border-bottom: 1px solid var(--oc-border);
}
:global(.sql-history-dialog > .el-dialog__body) {
  display: flex;
  flex-direction: column;
  min-height: 0;
  overflow: hidden;
}
.history-heading,
.history-title,
.history-meta,
.history-actions {
  display: flex;
  align-items: center;
}
.history-heading { gap: 2px; }
.history-title {
  flex: 1;
  gap: 12px;
  min-width: 0;
}
.history-title h2 {
  flex: none;
  margin: 0;
  color: var(--oc-text);
  font-size: 18px;
  line-height: 1.4;
}
.history-title > span {
  overflow: hidden;
  color: var(--oc-secondary);
  font-size: 14px;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.history-icon,
.history-summary,
.history-actions button,
.history-detail > button,
.history-footer button {
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-text);
  font: inherit;
  cursor: pointer;
}
.history-icon {
  display: grid;
  place-items: center;
  width: 34px;
  height: 34px;
  padding: 0;
  color: var(--oc-secondary);
}
.history-list {
  overflow: auto;
  overscroll-behavior: contain;
  padding: 0 22px 8px;
}
.history-day {
  margin: 0;
  padding: 14px 0 5px;
  color: var(--oc-secondary);
  font-size: 13px;
  font-weight: 500;
}
.history-row + .history-row { border-top: 1px solid var(--oc-border); }
.history-summary {
  display: block;
  width: 100%;
  padding: 10px 0;
  text-align: left;
}
@media (hover: hover) {
  .history-summary:hover,
  .history-icon:hover,
  .history-actions button:hover,
  .history-footer button:hover { background: var(--oc-hover); }
}
.history-meta {
  gap: 10px;
  color: var(--oc-secondary);
  font-size: 13px;
  line-height: 20px;
  font-variant-numeric: tabular-nums;
}
.history-meta time { margin-left: auto; }
.history-meta svg { flex: none; }
.history-summary[aria-expanded="true"] svg { transform: rotate(180deg); }
.history-status {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  color: var(--oc-text);
  font-size: 14px;
  font-weight: 600;
}
.history-status::before {
  content: '';
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--el-color-warning);
}
.history-status.succeeded::before { background: var(--el-color-success); }
.history-status.running::before { background: var(--el-color-primary); }

.history-preview,
.history-detail pre {
  font-family: var(--oc-mono);
  font-size: 13px;
}
.history-preview {
  display: block;
  margin-top: 5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.history-detail {
  margin-bottom: 10px;
  border-radius: var(--oc-radius-control);
  background: var(--el-fill-color-light);
}
.history-detail pre {
  max-height: 30dvh;
  overflow: auto;
  margin: 0;
  padding: 10px 12px;
  color: var(--oc-text);
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  tab-size: 4;
}
.history-uncertain {
  margin: 0;
  padding: 0 12px 8px;
  color: var(--oc-secondary);
  font-size: 13px;
}
.history-actions {
  gap: 4px;
  padding: 0 4px;
  border-top: 1px solid var(--oc-border);
}
.history-actions button,
.history-detail > button,
.history-footer button {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 32px;
  padding: 0 8px;
  font-size: 13px;
}
.history-actions .history-open {
  color: var(--oc-action-ink);
}
.history-copy { inline-size: 7.5em; justify-content: center; }
.history-footer button {
  min-inline-size: calc(6em + 16px);
  justify-content: center;
}
.history-empty,
.history-footer {
  margin: 0;
  padding: 20px 0;
  color: var(--oc-secondary);
  text-align: center;
}
.history-icon:disabled,
.history-footer button:disabled { opacity: 0.5; cursor: default; }

@media (max-width: 600px) {
  :global(.sql-history-dialog.el-dialog) {
    position: absolute;
    inset: auto 0 0;
    width: 100%;
    max-width: none;
    height: 88dvh;
    max-height: calc(100dvh - 8px - env(safe-area-inset-top));
    margin: 0;
    padding: 0 env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left);
    border-radius: var(--oc-radius-dialog) var(--oc-radius-dialog) 0 0;
  }
  :global(.sql-history-dialog > .el-dialog__header) { padding: 14px 8px 12px 16px; }
  .history-title {
    flex-direction: column;
    align-items: stretch;
    gap: 2px;
  }
  .history-list { padding-inline: 16px; }
  .history-summary { min-height: 44px; }
  .history-actions button,
  .history-footer button,
  .history-detail > button { min-height: 44px; font-size: 14px; }
  .history-icon { width: 44px; height: 44px; }
}
</style>
