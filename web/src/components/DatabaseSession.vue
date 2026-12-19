<script setup lang="ts">
import SegmentedControl from './SegmentedControl.vue'
import { locale, punctuation, tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { TabsInstance } from 'element-plus'
import { useAlertDialog, confirmDialog } from '@/utils/dialogs'
import { formError, isAgentUpdating } from '@/utils/forms'
import { serializeInsertSQL } from '@/utils/insertSQL'
import { hasCSVFormula, serializeCSV } from '@/utils/csv'
import SQLEditor from './SQLEditor.vue'
import DatabaseResultGrid from './DatabaseResultGrid.vue'
import AppIcon from './AppIcon.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import ConfirmDialog from './ConfirmDialog.vue'
import type { useDatabaseTransaction } from '@/databaseTransaction'
import { useDatabaseSQLScript } from '@/databaseSQLScript'
import {
  databaseApi,
  databaseEngineLabel,
  type DatabaseConnection,
  type DatabaseExecution,
  type SQLResult,
} from '@/apis/databases'
import { useAuth } from '@/stores/auth'
import { containTabFocus, useMediaQuery } from '@/utils/viewport'
import { useCopyFeedback } from '@/utils/useCopyFeedback'


const emit = defineEmits<{ selectionChange: []; copilotSelection: []; edit: [value: string] }>()
const props = defineProps<{
  connection: DatabaseConnection
  active: boolean
  draftID: string
  text: string
  transaction: ReturnType<typeof useDatabaseTransaction>
  beforeExecute: () => Promise<void>
}>()
const alertDialog = useAlertDialog()
const compact = useMediaQuery('(max-width: 900px)')
const schemaOpen = ref(false)
const schemaPanel = ref<HTMLElement>()
const schemaToggle = ref<HTMLButtonElement>()
const schemaClose = ref<HTMLButtonElement>()

function closeSchema() {
  schemaOpen.value = false
  void nextTick(() => schemaToggle.value?.focus({ preventScroll: true }))
}

function schemaKeydown(event: KeyboardEvent) {
  if (!compact.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    closeSchema()
  } else containTabFocus(event, schemaPanel.value)
}

watch(schemaOpen, async (open) => {
  if (!open) return
  await nextTick()
  schemaClose.value?.focus({ preventScroll: true })
})
watch([compact, () => props.active], () => { schemaOpen.value = false })
const { user } = useAuth()
const id = props.connection.id
const manualOnly = props.connection.sql_capability === 'manual'
const metadataAvailable = !props.connection.jdbc_driver_id || manualOnly || props.connection.sql_capability === 'full'
const txn = props.transaction
const readOnlyAccess = computed(() => props.connection.access === 'read_only')
const hasAccess = computed(() => props.connection.access === 'read_only' || props.connection.access === 'read_write')
const transactionCountVisible = computed(() =>
  txn.connected.value && !txn.superseded.value && txn.transaction.value?.state === 'active',
)
const transactionStatus = computed(() =>
  transactionCountVisible.value ? txn.transaction.value?.sql_sequence ?? '' : txn.label.value,
)
const connection = computed(() => props.connection)
const metadataLabels: Record<string, string> = {
  get name() { return tr('database.databaseSession.name') }, get column_name() { return tr('database.databaseSession.ziDuanMing') }, get type() { return tr('database.databaseSession.type') }, get data_type() { return tr('database.databaseSession.type') }, get nullable() { return tr('database.databaseSession.keKong') },
  get default() { return tr('database.databaseSession.defaultZhi') }, get column_default() { return tr('database.databaseSession.defaultZhi') }, get definition() { return tr('database.databaseSession.dingYi') }, get index_name() { return tr('database.databaseSession.indexMing') },
  get is_nullable() { return tr('database.databaseSession.keKong') }, get comment() { return tr('database.databaseSession.beiZhu') }, get unique() { return tr('database.databaseSession.weiYi') }, get columns() { return tr('database.databaseSession.ziDuan') }, get primary() { return tr('database.databaseSession.zhuJian') },
}
const transactionStateLabels: Record<string, string> = {
  get rolled_back() { return tr('database.databaseSession.yiHuiGun') },
  get commit_acknowledged() { return tr('database.databaseSession.yiXiangYingSubmit') },
  get rollback_acknowledged() { return tr('database.databaseSession.yiXiangYingHuiGun') },
  get unknown() { return tr('common.status.unknown') },
  get active() { return tr('database.databaseSession.weiSubmit') },
  get idle() { return tr('database.databaseSession.wuHuoDongShiWu') },
  get failed() { return tr('database.databaseSession.shiWuYiZhongZhi') },
  get expired() { return tr('database.databaseSession.shiWuYiShiXiao') },
  get committing() { return tr('database.databaseSession.ongoingSubmit') },
  get rolling_back() { return tr('database.databaseSession.ongoingHuiGun') },
}
const tables = ref<{ schema: string; name: string; type: string }[]>([])
const schemaNames = ref<string[]>([])
const oracleMetadata = props.connection.engine === 'oracle'
const expandedSchemas = ref<string[]>([])
const loadingSchemas = ref<string[]>([])
const failedSchemas = ref(new Map<string, string>())
const treeLimit = ref('')
const partialSchemas = ref(new Set<string>())
const loadedSchemas = new Set<string>()
let metadataVersion = 0
const search = ref('')
const schemas = computed(() => [
  ...new Set([
    ...schemaNames.value,
    ...tables.value.map((item) => item.schema),
  ]),
])
const visibleTables = (schema: string) =>
  tables.value.filter(
    (item) =>
      item.schema === schema &&
      item.name.toLowerCase().includes(search.value.toLowerCase()),
  )
const selected = ref<{ schema: string; name: string }>()
const activeTab = ref(props.draftID && hasAccess.value ? 'query' : 'structure')
const resultFocused = ref(false)
const tabStrip = ref<HTMLElement>()
let previousResult = false
const structureView = ref<'structure' | 'ddl'>('structure')
const ddl = ref('')
const ddlError = ref<'' | 'unavailable' | 'limit' | 'agent_updating'>('')
const ddlLoading = ref(false)
let ddlRequest: AbortController | undefined
const { state: ddlCopyState, copy: copyDDL, reset: resetDDLCopy } = useCopyFeedback({ selectionFirst: true })
watch(() => [props.connection.access, props.connection.version], () => {
  clearStructure()
  if (!hasAccess.value) activeTab.value = 'structure'
})
const columns = ref<SQLResult>()
const indexes = ref<SQLResult>()
const structureFailed = ref(false)
const sql = computed({ get: () => props.text, set: (value: string) => emit('edit', value) })
const sqlEditor = ref<InstanceType<typeof SQLEditor>>()
const result = ref<SQLResult>()
watch(() => !!result.value, available => {
  if (compact.value) resultFocused.value = available
})
const cursorPages = new Map<string, SQLResult>()
const fetchingCursor = ref('')
const fetchingExecution = ref('')
const resultTab = ref('0')
const resultView = ref<'table' | 'text'>('table')
const resultTabs = ref<TabsInstance>()
const resultTabsObserver = new ResizeObserver(() => {
  // Let the tab component update its own overflow state before positioning.
  // Calling it while the list already fits can retain an invalid old offset.
  requestAnimationFrame(() => requestAnimationFrame(() => {
    const nav = resultTabs.value?.tabNavRef
    const list = nav?.tabListRef
    if (list && list.offsetWidth > (list.parentElement?.clientWidth ?? 0)) {
      void nav?.scrollToActiveTab()
    }
  }))
})
watch(resultTabs, (tabs) => {
  resultTabsObserver.disconnect()
  if (tabs?.$el) resultTabsObserver.observe(tabs.$el)
})
const closedResults = ref<string[]>([])
const resultSets = computed(() =>
  result.value?.result_sets ?? (result.value ? [result.value] : []),
)
const visibleResults = computed(() =>
  resultSets.value
    .map((item, index) => ({ item, key: String(index) }))
    .filter(({ key }) => !closedResults.value.includes(key)),
)
const displayedResult = computed(() =>
  visibleResults.value.find(({ key }) => key === resultTab.value)?.item,
)
const gridView = ref<InstanceType<typeof DatabaseResultGrid>>()
const gridToolbar = ref<HTMLElement>()
const gridPending = ref(false)
const manualWidths = ref<Record<string, Record<number, number>>>({})
const widthKey = computed(() => JSON.stringify([resultTab.value, displayedResult.value?.columns]))
function resizeColumn(index: number, pixels: number) {
  const widths = manualWidths.value[widthKey.value] ??= {}
  widths[index] = pixels
}
const gridBlocked = computed(() => {
  const source = displayedResult.value?.grid
  if (!source || readOnlyAccess.value || !hasAccess.value || busy.value || working.value || txn.changing.value) return true
  if (!source.transaction) return txn.manual.value
  return !txn.manual.value || !txn.connected.value || txn.superseded.value ||
    txn.transaction.value?.id !== source.transaction || txn.transaction.value.state !== 'active'
})
async function leaveGrid() {
  return !gridPending.value || await gridView.value?.leave() === true
}
function applyGridRows(updates: Record<number, (string | null)[]>) {
  const item = displayedResult.value
  if (!item) return
  for (const [index, values] of Object.entries(updates)) item.rows[Number(index)] = values
}
const formatTime = (value?: string) => value ? new Date(value).toLocaleString(locale.value) : '—'
const statementStats = computed(() => {
  const item = displayedResult.value
  if (!item) return []
  const command = item.command_tag?.split(' ')[0]
  const rows = item.update_count_reported || /^(INSERT|UPDATE|DELETE|MERGE)$/.test(command ?? '')
    ? [{ name: 'Updated Rows', value: String(item.affected) }]
    : item.command_tag ? [{ name: 'Command', value: item.command_tag }] : []
  if (item.started_at && item.finished_at) {
    rows.push(
      { name: 'Total time', value: `${item.elapsed_ms} ms` },
      { name: 'Start time', value: formatTime(item.started_at) },
      { name: 'Finish time', value: formatTime(item.finished_at) },
    )
  }
  if (item.statement_sql) rows.push({ name: 'Query', value: item.statement_sql.trim() })
  return rows
})
const executionStats = computed(() => {
  const item = result.value
  if (!item) return []
  const updated = resultSets.value.reduce((total, part) =>
    part.update_count_reported || /^(INSERT|UPDATE|DELETE|MERGE)\b/.test(part.command_tag ?? '')
      ? total + BigInt(part.affected)
      : total, 0n,
  )
  return [
    { name: 'Queries', value: String(item.statement_count ?? resultSets.value.length) },
    { name: 'Updated Rows', value: item.updated_rows ?? String(updated) },
    { name: 'Total time', value: `${item.elapsed_ms} ms` },
    { name: 'Start time', value: formatTime(item.started_at) },
    { name: 'Finish time', value: formatTime(item.finished_at) },
  ]
})
function resultLabel(item: SQLResult, index: string) {
  const number = item.statement_index ?? Number(index) + 1
  if (!item.statement_label) return tr('database.databaseSession.result', { number })
  const occurrence = resultSets.value.slice(0, Number(index) + 1)
    .filter((part) => part.statement_label === item.statement_label).length
  return occurrence > 1 ? `${item.statement_label} (${occurrence})` : item.statement_label
}
async function closeResult(value: string | number) {
  if (String(value) === resultTab.value && !await leaveGrid()) return
  const key = String(value)
  const item = resultSets.value[Number(key)]
  if (item?.cursor_id && item.cursor_execution_id) {
    cursorPages.delete(item.cursor_id)
    void databaseApi.closeCursor(item.cursor_execution_id, item.cursor_id).catch(() => {})
    item.can_fetch_more = false
  }
  const position = visibleResults.value.findIndex((entry) => entry.key === key)
  closedResults.value = [...closedResults.value, key]
  if (resultTab.value === key) {
    const next = Math.min(position, visibleResults.value.length - 1)
    resultTab.value = visibleResults.value[next]?.key ?? 'statistics'
  }
}
const databaseErrorText = computed(() => {
  const error = displayedResult.value
  if (!error?.error_message) return ''
  return [
    error.error_code ? `${connection.value.engine === 'postgres' ? 'SQLSTATE' : tr('database.databaseSession.errorMa')}: ${error.error_code}` : '',
    `${error.error_severity ? error.error_severity + ": " : ""}${error.error_message}`,
    error.error_detail ? `DETAIL: ${error.error_detail}` : '',
    error.error_hint ? `HINT: ${error.error_hint}` : '',
    error.error_position ? `POSITION: ${error.error_position}` : '',
  ].filter(Boolean).join('\n')
})
let initializedResultID = ''
watch(result, () => {
  for (const part of resultSets.value) {
    const page = part.cursor_id ? cursorPages.get(part.cursor_id) : undefined
    if (page) Object.assign(part, page, { statement_index: part.statement_index })
    if (part.paged && (part.transaction_id || result.value?.transaction_id) && !txn.live.value) part.can_fetch_more = false
  }
  if (!result.value || initializedResultID === execution.value?.id) return
  initializedResultID = execution.value?.id ?? ''
  closedResults.value = []
  resultTab.value = String(Math.max(0, resultSets.value.findIndex((item) => item.error_message)))
})
const execution = ref<DatabaseExecution>()
const prepared = ref<DatabaseExecution>()
// Only specialize the label for a plain, single DML statement. Confirmation always uses the server's sealed request.
const snapshot = ref('')
const plainWrite = computed(() => /^\s*(?:UPDATE|INSERT|DELETE)\b[^;]*;?\s*$/i.test(snapshot.value))
const confirmVisible = ref(false)
const busy = ref(false)
const cancelState = ref<'idle' | 'requesting' | 'requested'>('idle')
const loading = ref(false)
const metadataError = ref('')
const running = computed(() => execution.value?.status === 'running')
const working = computed(() => running.value || !!fetchingCursor.value)
const exportingCSV = ref(false)
const canExportCSV = computed(() => !working.value && !exportingCSV.value
  && !!displayedResult.value?.columns?.length && !displayedResult.value.error_message)
const exportScope = computed(() => {
  const item = displayedResult.value
  if (item?.truncated) return item.paged ? tr('database.databaseSession.currentYeYiJieDuan') : tr('database.databaseSession.yiReturnBuFenYiJieDuan')
  return item?.paged ? tr('database.databaseSession.currentYe') : tr('database.databaseSession.currentResult')
})

const insertSQL = computed(() => displayedResult.value && serializeInsertSQL(connection.value.engine, displayedResult.value))

function downloadResult(contents: BlobPart[], mime: string, filename: string) {
  const url = URL.createObjectURL(new Blob(contents, { type: mime }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  anchor.click()
  setTimeout(() => URL.revokeObjectURL(url), 60000)
}

async function exportResult(format: 'csv' | 'sql') {
  const item = displayedResult.value
  if (!canExportCSV.value || !item) return
  const filename = `database-${id}-result-${item.statement_index ?? Number(resultTab.value) + 1}.${format}`
  if (format === 'sql') {
    if (insertSQL.value) downloadResult([insertSQL.value], 'application/sql;charset=utf-8', filename)
    return
  }
  const csv = serializeCSV(item.columns, item.rows)
  exportingCSV.value = true
  try {
    if (hasCSVFormula(item.columns, item.rows)) {
      try {
        await confirmDialog(
          tr('database.databaseSession.csvHanKeNengBeiBiaoTextDaoRu'),
          tr('database.databaseSession.daoChuCsv'),
          { confirmButtonText: tr('database.databaseSession.daoChuYuanZhi'), cancelButtonText: tr('database.databaseSession.cancel'), type: 'warning' },
        )
      } catch {
        return
      }
    }
    if (disposed) return
    downloadResult(['\uFEFF', csv], 'text/csv;charset=utf-8', filename)
  } finally {
    exportingCSV.value = false
  }
}
const storageKey = `opscairn:database-execution:${user.value?.id}:${id}` + (props.draftID === 'first' ? '' : `:${props.draftID}`)
let scriptConfirmation: ((confirmed: boolean) => void) | undefined
const script = useDatabaseSQLScript(`${storageKey}:script`, id, txn, (item) => {
  const newError = item.result?.error_message && !result.value?.error_message
  execution.value = item
  result.value = item.result
  if (newError) resultTab.value = String(item.result?.result_sets?.findIndex((part) => part.error_message) ?? 0)
}, (item, statement) => new Promise((resolve) => {
  prepared.value = item
  snapshot.value = statement
  scriptConfirmation = resolve
  confirmVisible.value = true
}))

let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false
let selectionVersion = 0

const executionNotice = computed(() => {
  if (execution.value?.status !== 'unknown' || result.value?.error_message) return ''
  if (readOnlyAccess.value) return tr('database.databaseSession.refreshQueryStatus')
  // For scripts, transaction_state describes the most recent transaction, not the entire batch.
  if (!script.state.value && result.value?.transaction_state === 'rolled_back') return ''
  return tr('database.databaseSession.checkChangesBeforeRerun')
})

const statusText = computed(() => {
  if (cancelState.value === 'requested' && working.value) return tr('database.databaseSession.yiChanShengDeBianGengDongCheXiao')
  if (fetchingCursor.value) return tr('database.databaseSession.ongoingReadResult')
  if (displayedResult.value?.error_message && execution.value?.status === 'succeeded') return tr('database.databaseSession.readChuCuo')
  if (script.state.value?.stopped && !script.busy.value && execution.value?.status !== 'running') return ''
  switch (execution.value?.status) {
    case 'prepared':
      return tr('database.databaseSession.notYetPaiFa')
    case 'failed':
      return tr('database.databaseSession.readChuCuo')
    case 'expired':
      return tr('database.databaseSession.weiPaiFaHuoYiExpired')
    default:
      return ''
  }
})

// A status lookup reads the existing execution record. It never submits SQL.
const checkingStatus = ref(false)
const canCheckStatus = computed(() => !!execution.value && !working.value && (
  execution.value?.status === 'prepared' || execution.value?.status === 'unknown'
  || result.value?.transaction_state === 'unknown'
))
async function checkStatus() {
  if (checkingStatus.value || !canCheckStatus.value) return
  checkingStatus.value = true
  try {
    await poll()
  } finally {
    checkingStatus.value = false
  }
}

async function refresh() {
  if (!metadataAvailable) return
  const version = ++metadataVersion
  loading.value = true
  metadataError.value = ''
  try {
    if (oracleMetadata) {
      const discovered = await databaseApi.metadata(id, 'schemas')
      if (version !== metadataVersion || disposed) return
      schemaNames.value = discovered.rows.map((row) => row[0] ?? '').filter(Boolean)
      if (!expandedSchemas.value.length) {
        const own = schemaNames.value.find((name) => name === connection.value.username)
          ?? schemaNames.value.find((name) => name.toUpperCase() === connection.value.username.toUpperCase())
          ?? schemaNames.value[0]
        expandedSchemas.value = own ? [own] : []
      }
      tables.value = []
      treeLimit.value = discovered.truncated ? tr('database.databaseSession.jinXianShiBuFenSchema') : ''
      partialSchemas.value.clear()
      loadedSchemas.clear()
      loadingSchemas.value = []
      failedSchemas.value.clear()
      for (const schema of expandedSchemas.value) {
        if (schemaNames.value.includes(schema)) await loadOracleSchema(schema, version)
      }
      return
    }
    const [metadata, discovered] = await Promise.all([
      databaseApi.metadata(id),
      databaseApi.metadata(id, 'schemas'),
    ])
    if (version !== metadataVersion || disposed) return
    schemaNames.value = discovered.rows
      .map((row) => row[0] ?? '')
      .filter(Boolean)
    tables.value = metadata.rows.map((row) => ({
      schema: row[0] ?? '',
      name: row[1] ?? '',
      type: row[2] ?? '',
    }))
    const partial = [discovered.truncated && tr('database.databaseSession.buFenSchema'), metadata.truncated && tr('database.databaseSession.buFenBiao')].filter(Boolean)
    treeLimit.value = partial.length ? tr('database.databaseSession.showOnly', { items: partial.join(punctuation.value.list) }) : ''
  } catch (error) {
    if (version === metadataVersion && !disposed) {
      metadataError.value = formError(error, tr('database.databaseSession.jieGouReadFailedQingRefresh'))
      if (props.active) void alertDialog(metadataError.value, tr('database.databaseSession.cannotReadDatabaseJieGou'))
    }
  } finally {
    if (version === metadataVersion) loading.value = false
  }
}

async function loadOracleSchema(schema: string, version = metadataVersion, retry = false) {
  if (loadedSchemas.has(schema) || loadingSchemas.value.includes(schema)) return
  loadingSchemas.value.push(schema)
  try {
    const metadata = await databaseApi.metadata(id, 'tables', schema)
    if (version !== metadataVersion || disposed) return
    tables.value = [
      ...tables.value.filter((item) => item.schema !== schema),
      ...metadata.rows.map((row) => ({
        schema: row[0] ?? '',
        name: row[1] ?? '',
        type: row[2] ?? '',
      })),
    ]
    loadedSchemas.add(schema)
    failedSchemas.value.delete(schema)
    if (metadata.truncated) partialSchemas.value.add(schema)
    else partialSchemas.value.delete(schema)
  } catch (error) {
    if (version === metadataVersion && !disposed) {
      const reason = formError(error, tr('database.databaseSession.ciSchemaDeJieGouReadFailed'))
      failedSchemas.value.set(schema, reason)
      if (retry && props.active) void alertDialog(reason, tr('database.databaseSession.cannotReadBiaoList'))
    }
  } finally {
    if (version === metadataVersion) loadingSchemas.value = loadingSchemas.value.filter((name) => name !== schema)
  }
}

function toggleSchema(schema: string, event: Event) {
  if (!oracleMetadata) return
  if ((event.currentTarget as HTMLDetailsElement).open) {
    if (!expandedSchemas.value.includes(schema)) expandedSchemas.value.push(schema)
    void loadOracleSchema(schema)
  } else {
    expandedSchemas.value = expandedSchemas.value.filter((name) => name !== schema)
  }
}

function showStructure() {
  if (activeTab.value === 'query') previousResult = resultFocused.value
  activeTab.value = 'structure'
}

function clearDDL() {
  ddlRequest?.abort()
  ddlRequest = undefined
  ddl.value = ''
  ddlError.value = ''
  ddlLoading.value = false
  resetDDLCopy()
}

function clearStructure() {
  selectionVersion++
  selected.value = undefined
  columns.value = undefined
  indexes.value = undefined
  structureFailed.value = false
  structureView.value = 'structure'
  clearDDL()
  const hasResult = !!(result.value || execution.value || working.value)
  if (activeTab.value === 'structure' && hasAccess.value && (props.draftID || hasResult)) {
    activeTab.value = 'query'
    resultFocused.value = hasResult && (previousResult || !props.draftID)
  }
}

async function closeStructure(event: MouseEvent) {
  clearStructure()
  if (event.detail !== 0) return
  await nextTick()
  const target = tabStrip.value?.querySelector<HTMLElement>('[aria-pressed="true"]') ?? schemaToggle.value
  target?.focus()
}

function setStructureView(value: string) {
  structureView.value = value === 'ddl' ? 'ddl' : 'structure'
  if (structureView.value === 'ddl' && !ddl.value && !ddlError.value) void loadDDL()
}

async function loadDDL() {
  if (!selected.value || !hasAccess.value || ddlRequest) return
  const controller = new AbortController()
  const version = selectionVersion
  const { schema, name } = selected.value
  ddlRequest = controller
  ddlLoading.value = true
  ddlError.value = ''
  try {
    const response = await databaseApi.metadata(id, 'ddl', schema, name, controller.signal)
    if (version !== selectionVersion || disposed) return
    const definition = response.rows[0]?.[0]
    if (response.truncated) ddlError.value = 'limit'
    else if (!definition) ddlError.value = 'unavailable'
    else ddl.value = definition
  } catch (error) {
    if (version !== selectionVersion || disposed || controller.signal.aborted) return
    const code = (error as { response?: { data?: { code?: string } } }).response?.data?.code
    ddlError.value = code === 'agent_updating' ? code : code === 'database_ddl_too_large' ? 'limit' : 'unavailable'
  } finally {
    if (ddlRequest === controller) {
      ddlRequest = undefined
      ddlLoading.value = false
    }
  }
}

async function selectTable(table: { schema: string; name: string }) {
  if (!await leaveGrid()) return
  clearDDL()
  structureView.value = 'structure'
  selected.value = table
  showStructure()
  if (compact.value) closeSchema()
  columns.value = undefined
  indexes.value = undefined
  structureFailed.value = false
  const version = ++selectionVersion
  try {
    const [fields, keys] = await Promise.all([
      databaseApi.metadata(id, 'columns', table.schema, table.name),
      databaseApi.metadata(id, 'indexes', table.schema, table.name),
    ])
    if (version !== selectionVersion || disposed) return
    columns.value = fields
    indexes.value = keys
  } catch (error) {
    if (version === selectionVersion && !disposed) {
      structureFailed.value = true
      if (props.active) void alertDialog(formError(error, tr('database.databaseSession.ziDuanYuIndexReadFailed')), tr('database.databaseSession.cannotReadBiaoJieGou'))
    }
  }
}

function preview() {
  if (!selected.value || !hasAccess.value || running.value) return
  const quote = ['mysql', 'mariadb'].includes(connection.value.engine) ? '`' : '"'
  const escape = (value: string) =>
    quote + value.split(quote).join(quote + quote) + quote
  const table = `${escape(selected.value.schema)}.${escape(selected.value.name)}`
  sql.value = connection.value.engine === 'oracle'
    ? `SELECT * FROM ${table} WHERE ROWNUM <= 100;`
    : `SELECT * FROM ${table} LIMIT 100;`
  activeTab.value = 'query'
  resultFocused.value = false
}

function prepareError(error: unknown) {
  if ((error as { response?: { data?: { code?: string } } }).response?.data?.code === 'sql_read_only_required') {
    return tr('database.databaseSession.readOnlyBatchRejected')
  }
  return formError(error, tr('database.databaseSession.cannotZhunBeiSqlNotYetExecute'))
}

async function prepare() {
  if (!await leaveGrid()) return
  if (
    busy.value ||
    loading.value ||
    working.value ||
    confirmVisible.value ||
    !hasAccess.value ||
    txn.changing.value
  ) return
  const executionSQL = sqlEditor.value?.getExecutionSQL() ?? sql.value
  if (!executionSQL.trim()) return
  busy.value = true
  let plan
  try {
    await props.beforeExecute()
    plan = await databaseApi.plan(id, executionSQL)
  } catch (error) {
    void alertDialog(prepareError(error), tr('database.databaseSession.cannotZhunBeiSql'))
    return
  } finally {
    busy.value = false
  }
  cancelState.value = 'idle'
  if (plan.has_controls && !readOnlyAccess.value) {
    sessionStorage.removeItem(storageKey)
    await script.run(plan)
    return
  }
  script.clear()
  busy.value = true
  try {
    const transactionId = readOnlyAccess.value ? undefined : await txn.executionTransaction()
    if (transactionId === null) return
    snapshot.value = executionSQL
    prepared.value = await databaseApi.prepare(
      id,
      snapshot.value,
      transactionId,
    )
    confirmVisible.value = prepared.value.requires_confirmation !== false
  } catch (error) {
    void alertDialog(prepareError(error), tr('database.databaseSession.cannotZhunBeiSql'))
    return
  } finally {
    busy.value = false
  }
  if (prepared.value?.requires_confirmation === false) await confirm()
}

async function poll() {
  if (script.state.value) {
    await script.refresh()
    return
  }
  const executionID = execution.value?.id
  if (!executionID || disposed) return
  try {
    const updated = await databaseApi.status(executionID)
    if (disposed || execution.value?.id !== executionID) return
    execution.value = updated
    result.value = execution.value.result
    if (!running.value && txn.transaction.value) await txn.refresh()
    if (running.value && !disposed && execution.value?.id === executionID)
      timer = setTimeout(() => {
        void poll()
      }, 1000)
  } catch {
    if (!disposed && execution.value?.id === executionID)
      execution.value = { ...execution.value, status: 'unknown' }
  }
}

watch(() => txn.transaction.value?.state, (state) => {
  if (!gridPending.value && state && ['committed', 'rolled_back', 'expired', 'unknown'].includes(state)
      && result.value?.transaction_id === txn.transaction.value?.id) {
    void poll()
  }
})

async function confirm() {
  if (!prepared.value || busy.value) return
  if (scriptConfirmation) {
    const resolve = scriptConfirmation
    scriptConfirmation = undefined
    prepared.value = undefined
    confirmVisible.value = false
    resolve(true)
    return
  }
  busy.value = true
  if (prepared.value.reexecution) script.clear()
  // Remember the execution ID before dispatch: if the response is lost, query
  // this ID instead of preparing or sending the SQL again.
  cancelState.value = 'idle'
  execution.value = { ...prepared.value, status: 'running' }
  sessionStorage.setItem(storageKey, execution.value.id)
  result.value = undefined
  try {
    try {
      await databaseApi.confirm(prepared.value)
    } catch (cause) {
      if (isAgentUpdating(cause)) {
        execution.value = prepared.value
        void alertDialog(tr('common.forms.agentUpdating'), tr('database.databaseSession.notYetPaiFa'))
        return
      }
      // A lost response still requires a status lookup for this execution.
    } finally {
      confirmVisible.value = false
      prepared.value = undefined
    }
    await poll()
  } finally {
    busy.value = false
  }
}

async function abandon() {
  if (busy.value || !prepared.value) return
  const item = prepared.value
  const resolve = scriptConfirmation
  scriptConfirmation = undefined
  prepared.value = undefined
  try {
    await databaseApi.cancel(item.id)
  } catch (error) {
    void alertDialog(formError(error, tr('database.databaseSession.cannotConfirmYiCancelZhunBeiHaoDeSql')), tr('database.databaseSession.cancelWeiHuoConfirm'))
  } finally {
    resolve?.(false)
  }
}

async function cancel() {
  if (!execution.value || cancelState.value !== 'idle') return
  const executionID = execution.value.id
  const cursor = fetchingCursor.value
  cancelState.value = 'requesting'
  try {
    if (fetchingExecution.value) await databaseApi.cancel(fetchingExecution.value)
    else if (script.state.value) await script.cancel()
    else await databaseApi.cancel(executionID)
    if (execution.value?.id === executionID && fetchingCursor.value === cursor) {
      cancelState.value = 'requested'
    }
  } catch (error) {
    if (execution.value?.id !== executionID || fetchingCursor.value !== cursor) return
    cancelState.value = 'idle'
    void alertDialog(formError(error, tr('database.databaseSession.cancelRequestWeiHuoConfirmQingShiExecuteStatus')), tr('database.databaseSession.cancelWeiHuoConfirm'))
  }
}

onMounted(async () => {
  await refresh()
  if (!props.draftID || (!readOnlyAccess.value && await script.restore())) return
  const previous = sessionStorage.getItem(storageKey)
  if (previous && hasAccess.value) {
    execution.value = {
      id: previous,
      connection_id: id,
      status: 'running',
      requires_confirmation: false,
      digest: '',
      expires_at: '',
    }
    await poll()
  }
})

async function requestClose() {
  if (!await leaveGrid()) return false
  if (readOnlyAccess.value || !txn.live.value) return true
  if (!txn.connected.value) {
    try {
      await confirmDialog(tr('database.databaseSession.shiWuConnectionYiDuanKaiYaoGuanBi'), tr('database.databaseSession.guanBiShiWuYeMian'), { confirmButtonText: tr('database.databaseSession.guanBiYeMian'), cancelButtonText: tr('database.databaseSession.cancel'), type: 'warning' })
      return true
    } catch {
      return false
    }
  }
  if (running.value) {
    void alertDialog(tr('database.databaseSession.qingXianCancelCurrentExecuteZaiBiShiWu'), tr('database.databaseSession.shiWuRengZaiExecute'))
    return false
  }
  return txn.end(false)
}
async function closeCursors() {
  for (const part of resultSets.value) {
    if (part.can_fetch_more && part.cursor_execution_id && part.cursor_id) {
      await databaseApi.closeCursor(part.cursor_execution_id, part.cursor_id)
      part.can_fetch_more = false
    }
  }
  cursorPages.clear()
}
function canSwitch() {
  return !busy.value && !working.value && !script.busy.value && !confirmVisible.value && !checkingStatus.value && !txn.changing.value
}
function forgetResult() {
  sessionStorage.removeItem(storageKey)
  script.clear()
}
function getSelection() {
  return sqlEditor.value?.getSelection()
}
function showQuery() { activeTab.value = 'query'; resultFocused.value = false }
defineExpose({ showQuery, requestClose, getSelection, leaveGrid, canSwitch, closeCursors, forgetResult })

onBeforeUnmount(() => {
  if (fetchingExecution.value) void databaseApi.cancel(fetchingExecution.value).catch(() => {})
  for (const part of resultSets.value) {
    if (part.cursor_id && part.cursor_execution_id)
      void databaseApi.closeCursor(part.cursor_execution_id, part.cursor_id).catch(() => {})
  }
  script.dispose()
  scriptConfirmation?.(false)
  scriptConfirmation = undefined
  disposed = true
  ddlRequest?.abort()
  resultTabsObserver.disconnect()
  if (timer) clearTimeout(timer)
  if (running.value && execution.value && !txn.manual.value && !script.state.value)
    void databaseApi.cancel(execution.value.id).catch(() => {})
})

async function fetchNextPage() {
  if (!await leaveGrid()) return
  const item = displayedResult.value
  if (item?.reread_available) {
    await prepareResultRead('next')
    return
  }
  if (working.value || !item?.can_fetch_more || !item.cursor_id || !item.cursor_execution_id) return
  const key = item.cursor_id
  fetchingCursor.value = key
  fetchingExecution.value = item.cursor_execution_id
  cancelState.value = 'idle'
  try {
    const page = await databaseApi.fetchCursor(item.cursor_execution_id, key, item.cursor_page ?? '0')
    const updated = !page.error_message && !page.can_fetch_more && !page.rows.length && item.rows.length
      ? { ...item, grid: undefined, can_fetch_more: false }
      : {
          ...page,
          insert_target: page.insert_target,
          grid: page.grid,
          statement_index: item.statement_index,
          can_fetch_more: !!page.can_fetch_more,
          truncated: !!page.truncated,
        }
    cursorPages.set(key, updated)
    Object.assign(item, updated)
    await txn.refresh()
  } catch (error) {
    item.can_fetch_more = false
    void alertDialog(formError(error), tr('database.databaseSession.cannotReadXiaYiYe'))
    await txn.refresh().catch(() => {})
  } finally {
    fetchingCursor.value = ''
    fetchingExecution.value = ''
  }
}

async function prepareResultRead(action: 'next' | 'all') {
  if (!await leaveGrid()) return
  const item = displayedResult.value
  if (busy.value || working.value || confirmVisible.value || txn.changing.value
    || !item?.reread_available || !item.read_execution_id || !item.read_statement_index) return
  busy.value = true
  try {
    if ((item.transaction_id || result.value?.transaction_id) && ['mysql', 'mariadb'].includes(connection.value?.engine ?? '')) {
      await Promise.allSettled(resultSets.value.filter((part) => part.can_fetch_more && part.cursor_id && part.cursor_execution_id)
        .map((part) => databaseApi.closeCursor(part.cursor_execution_id!, part.cursor_id!)))
      for (const part of resultSets.value) if (part.cursor_id) part.can_fetch_more = false
      cursorPages.clear()
    }
    const next = await databaseApi.prepareResultRead(item.read_execution_id, item.read_statement_index, action)
    if (!next.reexecution) return
    snapshot.value = next.reexecution.sql
    prepared.value = next
    confirmVisible.value = next.requires_confirmation
  } catch (error) {
    void alertDialog(formError(error), tr('database.databaseSession.cannotReadResult'))
    return
  } finally {
    busy.value = false
  }
  if (prepared.value?.requires_confirmation === false) await confirm()
}

const resultReadDisabled = computed(() => busy.value || working.value || confirmVisible.value || txn.changing.value
  || (!!(displayedResult.value?.transaction_id || result.value?.transaction_id) && (!txn.live.value || txn.transaction.value?.state !== 'active'
    || txn.transaction.value.id !== (displayedResult.value?.transaction_id || result.value?.transaction_id))))
</script>

<template>
  <Teleport v-if="metadataAvailable" to="#workspace-schema-panels">
    <button v-if="active && compact && schemaOpen" class="schema-backdrop" :aria-label="tr('database.databaseSession.guanBiDatabaseJieGou')" tabindex="-1" @click="closeSchema" @touchmove.prevent />
    <aside
      v-show="active && (!compact || schemaOpen)"
      ref="schemaPanel"
      class="schema-sidebar"
      v-loading="loading"
      :role="compact ? 'dialog' : undefined"
      :aria-modal="compact && schemaOpen ? true : undefined"
      :aria-label="tr('database.databaseSession.databaseJieGou')"
      @keydown="schemaKeydown"
    >
      <div class="connection-details">
        <button v-if="compact" ref="schemaClose" class="schema-close" :aria-label="tr('database.databaseSession.guanBiDatabaseJieGou')" @click="closeSchema">
          <AppIcon name="close" :size="20" />
        </button>
        <strong>{{ connection.name }}</strong>
        <span class="schema-info">
          <span class="schema-name" :title="connection.username">{{ databaseEngineLabel(connection.engine) }} · {{ connection.username }}</span>
          <span v-if="treeLimit" class="schema-status" role="status">{{ treeLimit }}</span>
        </span>
      </div>
      <div class="tree-tools">
        <el-input
          v-model="search"
          :placeholder="tr('database.databaseSession.searchBiao')"
          size="small"
          clearable
        />
        <el-button size="small" :title="metadataError || undefined" @click="refresh">{{ metadataError ? tr('database.databaseSession.retry') : tr('database.databaseSession.refresh') }}</el-button>
      </div>
      <div class="schema-tree">
        <details
          v-for="schema in schemas"
          :key="schema"
          :open="!oracleMetadata || expandedSchemas.includes(schema)"
          @toggle="toggleSchema(schema, $event)"
        >
          <summary :title="schema">
            <span class="schema-marker">▤</span>{{ schema }}<span v-if="partialSchemas.has(schema)" class="schema-status" role="status"> {{ tr('database.databaseSession.jinXianShiBuFenBiao') }}</span>
          </summary>
          <button
            v-for="table in visibleTables(schema)"
            :key="table.name"
            class="table-node"
            :class="{
              selected:
                selected?.schema === schema && selected?.name === table.name,
            }"
            :title="`${schema}.${table.name}`"
            @click="selectTable(table)"
          >
            <span>{{ table.type === 'VIEW' ? '◇' : '▦' }}</span
            >{{ table.name }}
          </button>
          <div v-if="loadingSchemas.includes(schema)" class="tree-empty">{{ tr('database.databaseSession.ongoingRead') }}</div>
          <div v-else-if="failedSchemas.has(schema)" class="tree-empty">
            <el-button link :title="failedSchemas.get(schema)" @click="loadOracleSchema(schema, metadataVersion, true)">{{ tr('database.databaseSession.againReadBiaoList') }}</el-button>
          </div>
        </details>
        <div v-if="metadataError && !loading && !schemas.length" class="tree-empty" role="status">{{ tr('database.databaseSession.jieGouReadFailed') }}</div>
        <div v-if="!tables.length && !loading && !metadataError && (!oracleMetadata || !schemas.length)" class="tree-empty">
          {{ tr('database.databaseSession.ciZhangHaoMeiYouKeHuoShiTu') }}
        </div>
      </div>
    </aside>
  </Teleport>
  <main
    :id="active ? `panel-database:${id}` : undefined"
    v-show="active"
    role="tabpanel"
    class="sql-main"
    :inert="compact && schemaOpen"
  >
    <div ref="tabStrip" class="sql-tabs">
      <button v-if="compact && metadataAvailable" ref="schemaToggle" :aria-expanded="schemaOpen" :aria-label="tr('database.databaseSession.liuLanDatabaseJieGou')" @click="schemaOpen = true">
        <AppIcon name="treeDatabase" :size="18" />
        {{ tr('database.databaseSession.jieGou') }}
      </button>
      <slot v-if="active && hasAccess" name="queries" :in-query="activeTab === 'query' && !resultFocused"
        :show-query="() => { activeTab = 'query'; resultFocused = false }" />
      <button
        v-if="hasAccess && (result || execution || working)"
        :class="{ active: activeTab === 'query' && resultFocused }"
        :aria-pressed="activeTab === 'query' && resultFocused"
        @click="activeTab = 'query'; resultFocused = true"
      >{{ tr('database.databaseSession.result2') }}</button>
      <div v-if="selected" class="structure-tab" :class="{ active: activeTab === 'structure' }">
        <button type="button" class="structure-tab-title"
          :title="tr('database.databaseSession.jieGouName', { name: selected.name })"
          :aria-pressed="activeTab === 'structure'" :disabled="gridPending" @click="showStructure">
          {{ tr('database.databaseSession.jieGouName', { name: selected.name }) }}
        </button>
        <button type="button" class="structure-tab-close"
          :aria-label="tr('database.databaseSession.closeStructure', { name: selected.name })"
          :title="tr('database.databaseSession.closeStructure', { name: selected.name })" @click="closeStructure">
          <AppIcon name="close" :size="15" />
        </button>
      </div>
      <span v-if="readOnlyAccess" class="limit-label">{{ tr('database.databasesView.readOnlyAccess') }}</span>
      <span v-else-if="manualOnly" class="limit-label">{{ tr('database.databaseSession.jinShouDongSql') }}</span>
    </div>
    <slot name="save-status" />
    <template v-if="hasAccess && (activeTab === 'query' || (!readOnlyAccess && !draftID && txn.live.value && !selected))">
      <div v-if="!resultFocused || (!readOnlyAccess && txn.manual.value) || working" class="query-toolbar">
        <SegmentedControl
          v-if="!readOnlyAccess && draftID && !resultFocused"
          :model-value="txn.manual.value"
          class="transaction-mode"
          size="small"
          :aria-label="tr('database.databaseSession.submitMoShi')"
          :options="[
            {
              value: false,
              label: tr('database.databaseSession.ziDongSubmit'),
              disabled: gridPending || manualOnly || working || busy || txn.changing.value || txn.live.value,
              title: txn.live.value ? tr('database.databaseSession.xianSubmitHuoHuiGunCurrentShiWu') : tr('database.databaseSession.ziDongSubmit'),
            },
            {
              value: true,
              label: tr('database.databaseSession.shouDongSubmit'),
              disabled: gridPending || working || busy || txn.changing.value || !hasAccess,
            },
          ]"
          @update:model-value="txn.setManual"
        />
        <template v-if="!readOnlyAccess && txn.manual.value">
          <el-tooltip :content="tr('database.databaseSession.submitShiWu')" :trigger="['hover', 'focus']">
            <el-button
              class="sql-icon-action" size="small" :aria-label="tr('database.databaseSession.submitShiWu')"
              :disabled="gridPending || working || busy || txn.changing.value || !txn.connected.value || txn.transaction.value?.state !== 'active'"
              @click="txn.end(true)"
            ><AppIcon name="databaseCommit" :size="18" /></el-button>
          </el-tooltip>
          <el-tooltip :content="tr('database.databaseSession.huiGunShiWu')" :trigger="['hover', 'focus']">
            <el-button
              class="sql-icon-action" size="small" :aria-label="tr('database.databaseSession.huiGunShiWu')"
              :disabled="gridPending || working || busy || txn.changing.value || !txn.connected.value || !['active', 'failed'].includes(txn.transaction.value?.state ?? '')"
              @click="txn.end(false)"
            ><AppIcon name="databaseRollback" :size="18" /></el-button>
          </el-tooltip>
        </template>
        <el-button v-if="!readOnlyAccess && txn.superseded.value" size="small" @click="txn.reconnect()">{{ tr('database.databaseSession.reconnect') }}</el-button>
        <span
          v-if="!readOnlyAccess && transactionStatus"
          class="transaction-state"
          :class="{ 'is-count': transactionCountVisible }"
          role="status"
          :title="transactionCountVisible ? tr('database.databaseSession.benDuanSuccessSqlShu') : txn.transaction.value?.message"
        >{{ transactionStatus }}</span>
        <el-tooltip
          v-if="draftID && !resultFocused"
          :content="tr('database.databaseSession.executeSqlCtrlEnterYouXuanXuanZhongContent')"
          placement="top"
          :trigger="['hover', 'focus']"
          :show-after="300"
          :enterable="false"
          :popper-style="{ pointerEvents: 'none' }"
        >
          <el-button
            type="primary"
            size="small"
            class="sql-icon-action oc-stable-loading"
            :aria-label="tr('database.databaseSession.executeSql')"
            :disabled="loading || !hasAccess || working || confirmVisible || txn.changing.value || (!readOnlyAccess && txn.live.value && !txn.connected.value)"
            :loading="busy"
            @click="prepare"
          >
            <AppIcon v-if="!busy" name="play" :size="17" />
          </el-button>
        </el-tooltip>
        <el-button
          v-if="working"
          size="small"
          type="danger"
          plain
          class="cancel-execution"
          :disabled="cancelState !== 'idle'"
          @click="cancel"
          >{{ cancelState === 'requested' ? tr('database.databaseSession.yiRequestCancel') : cancelState === 'requesting' ? tr('database.databaseSession.ongoingRequestCancel') : tr('database.databaseSession.cancelExecute') }}</el-button
        >
      </div>
      <div v-if="draftID" v-show="!resultFocused" class="editor-pane">
        <SQLEditor
          ref="sqlEditor"
          v-model="sql"
          :connection="connection"
          :schemas="schemaNames"
          :tables="tables"
          :catalog-ready="metadataAvailable && !loading && !metadataError"
          :readonly="!hasAccess || working"
          @execute="prepare"
          @selection-change="emit('selectionChange')"
          @copilot-selection="emit('copilotSelection')"
        />
      </div>
      <div v-if="draftID" class="results-pane">
        <div v-if="result || statusText || canCheckStatus" class="result-toolbar">
          <el-tabs
            v-if="result"
            ref="resultTabs"
            v-model="resultTab"
            :before-leave="leaveGrid"
            class="result-tabs"
          >
            <el-tab-pane
              v-for="entry in visibleResults"
              :key="entry.key"
              :name="entry.key"
            >
              <template #label>
                <span
                  :class="{ warning: entry.item.error_message }"
                  :title="entry.item.statement_sql"
                >{{ resultLabel(entry.item, entry.key) }}</span>
                <button
                  type="button"
                  class="result-tab-close"
                  :disabled="working"
                  :aria-label="tr('database.databaseSession.guanBiDiTiaoYuJuResult', { mode: entry.item.statement_index ?? Number(entry.key) + 1 })"
                  @click.stop="closeResult(entry.key)"
                  @keydown.stop
                >
                  <AppIcon name="close" :size="12" />
                </button>
              </template>
            </el-tab-pane>
            <el-tab-pane :label="tr('database.databaseSession.tongJi')" name="statistics" />
          </el-tabs>
          <div class="result-actions">
            <span v-if="statusText" class="execution-status" role="status" :title="statusText"
              :class="{ warning: execution?.status === 'unknown' }">{{ statusText }}</span>
            <span v-if="!txn.manual.value && result?.transaction_state && transactionStateLabels[result.transaction_state]" :class="{ warning: result.transaction_state === 'unknown' }">
              {{ script.state.value ? tr('database.databaseSession.zuiJinShiWu') : '' }}{{ transactionStateLabels[result.transaction_state] }}
            </span>
            <el-button
              v-if="canCheckStatus"
              size="small"
              text
              :loading="checkingStatus"
              :title="tr('database.databaseSession.readYiYouExecuteJiLuAgainExecuteSql')"
              @click="checkStatus"
            >{{ tr('database.databaseSession.heShiExecuteStatus') }}</el-button>
            <span ref="gridToolbar" class="grid-toolbar-target"></span>
            <AppDropdown
              v-if="displayedResult?.columns?.length"
              class="export-action"
              :disabled="!canExportCSV"
            >
              <template #trigger="{ trigger }">
                <el-button v-bind="trigger"
                  class="sql-icon-action" size="small" text
                  :aria-label="tr('database.databaseSession.daoChuResult')" :title="tr('database.databaseSession.daoChuResultExportScope', { exportScope })"
                  :disabled="!canExportCSV" :loading="exportingCSV"
                ><AppIcon v-if="!exportingCSV" name="download" :size="17" /></el-button>
              </template>
              <AppDropdownItem @click="exportResult('csv')">{{ punctuation.withParentheses('CSV', exportScope) }}</AppDropdownItem>
              <AppDropdownItem v-if="insertSQL" @click="exportResult('sql')">{{ punctuation.withParentheses('INSERT SQL', exportScope) }}</AppDropdownItem>
            </AppDropdown>
          </div>
        </div>
        <div v-if="script.state.value?.stopped" class="script-stopped" role="alert">{{ script.state.value.stopped }}</div>
        <el-alert
          v-if="executionNotice"
          :title="executionNotice"
          type="warning"
          :closable="false"
        />
        <el-alert
          v-if="result?.truncated || displayedResult?.truncated"
          :title="tr('database.databaseSession.resultYiDaDaoXianShiYiJieDuan')"
          type="warning"
          :closable="false"
        />
        <div v-if="displayedResult?.paged && (displayedResult.columns?.length || displayedResult.cursor_id || displayedResult.reread_available)" class="result-paging">
          <span>{{ tr('database.databaseSession.diYeXing', { displayedResult: displayedResult.cursor_page || '1', count: displayedResult.rows.length }) }}</span>
          <el-button
            v-if="displayedResult.can_fetch_more"
            size="small"
            :loading="!!fetchingCursor"
            :disabled="displayedResult.reread_available ? resultReadDisabled : working || !txn.live.value || txn.changing.value || txn.transaction.value?.state !== 'active'"
            @click="fetchNextPage"
          >{{ displayedResult.reread_available ? (displayedResult.returning ? tr('database.databaseSession.againExecuteEditBingQuXiaYiYe') : tr('database.databaseSession.againQueryXiaYiYe')) : tr('database.databaseSession.jiaZaiXiaYiYe') }}</el-button>
          <el-button
            v-if="displayedResult.reread_available && displayedResult.can_fetch_more"
            size="small"
            :disabled="resultReadDisabled"
            @click="prepareResultRead('all')"
          >{{ tr('database.databaseSession.zuiDuo500Xing', { description: displayedResult.returning ? tr('database.databaseSession.againExecuteEdit') : tr('database.databaseSession.againQuery') }) }}</el-button>
        </div>
        <div v-if="displayedResult?.error_code === 'agent_updating'" class="database-error" role="alert">
          {{ tr('common.forms.agentUpdating') }}
        </div>
        <div v-else-if="displayedResult?.error_message" class="database-error" role="alert">
          <pre>{{ databaseErrorText }}</pre>
          <pre v-if="displayedResult.statement_sql" class="error-query">{{ displayedResult.statement_sql.trim() }}</pre>
        </div>
        <el-table
          v-if="resultTab === 'statistics' && result"
          v-responsive-table
          :data="executionStats"
          class="execution-statistics"
        >
          <el-table-column prop="name" label="Name" min-width="140">
            <template #default="{ row }">
              <span
                :title="row.name === 'Updated Rows'
                  ? tr('database.databaseSession.databaseMingLingBaoGaoDeWuYiSubmit')
                  : row.name === 'Total time'
                    ? script.state.value
                      ? tr('database.databaseSession.shiJiSqlYuShiWuConfirmDengDai')
                      : tr('database.databaseSession.benCiExecuteGongZuoZongResultHuoQu')
                    : undefined"
              >{{ row.name }}</span>
            </template>
          </el-table-column>
          <el-table-column class-name="oc-mobile-full" prop="value" label="Value" min-width="180" />
        </el-table>
        <DatabaseResultGrid
          v-else-if="displayedResult?.columns?.length"
          ref="gridView"
          v-model:view="resultView"
          :result="displayedResult"
          :widths="manualWidths[widthKey] ?? {}" @resize="resizeColumn"
          :toolbar="gridToolbar"
          :compact="compact"
          :blocked="gridBlocked"
          :manual-rollback-risk="connection.engine === 'mariadb' && !!displayedResult.grid?.transaction"
          @transaction-changed="txn.refresh().catch(() => {})"
          :stream-must-close="connection.engine === 'mysql' || connection.engine === 'mariadb'"
          @stream-closed="displayedResult.can_fetch_more = false"
          @pending="gridPending = $event"
          @saved="applyGridRows"
        />
        <el-table
          v-else-if="displayedResult && !displayedResult.error_message && statementStats.length"
          v-responsive-table
          :data="statementStats"
          class="execution-statistics statement-properties"
        >
          <el-table-column prop="name" label="Name" width="150" />
          <el-table-column class-name="oc-mobile-full" prop="value" label="Value" min-width="200">
            <template #default="{ row }">
              <pre v-if="row.name === 'Query'" class="statement-query">{{ row.value }}</pre>
              <span v-else>{{ row.value }}</span>
            </template>
          </el-table-column>
        </el-table>
        <div v-else-if="!execution && !result" class="result-empty">
          <span>{{ tr('database.databaseSession.zanWuExecuteResult') }}</span>
        </div>
      </div>
    </template>
    <div v-else-if="!draftID && !selected" class="structure-empty"><slot name="empty" /></div>
    <div v-else-if="!selected" class="structure-empty">
      <h2>{{ tr('database.databaseSession.liuLanBiaoJieGou') }}</h2>
      <button v-if="compact && metadataAvailable" type="button" class="select-table" @click="schemaOpen = true">{{ tr('database.databaseSession.chooseBiao') }}</button>
      <p v-else>{{ metadataAvailable ? tr('database.databaseSession.congZuoCeJieGouShuHuoShiTu') : tr('database.databaseSession.ciConnectionCannotReadJieGou') }}</p>
    </div>
    <div v-else class="structure-pane">
      <header>
        <h2>{{ selected?.schema }}.{{ selected?.name }}</h2>
        <div class="structure-actions">
          <SegmentedControl v-if="hasAccess" :model-value="structureView" size="small"
            :aria-label="tr('database.databaseSession.objectView')"
            :options="[{ value: 'structure', label: tr('database.databaseSession.jieGou') }, { value: 'ddl', label: 'DDL' }]"
            @update:model-value="setStructureView" />
          <el-button v-if="structureView === 'ddl' && ddl" :aria-label="tr('database.sqlExecutionHistory.copySql')"
            @click="copyDDL(ddl)">
            <AppIcon :name="ddlCopyState === 'copied' ? 'check' : 'clipboard'" :size="15" />
            <span aria-live="polite">{{ ddlCopyState === 'copied' ? tr('database.sqlExecutionHistory.copied') : tr('database.sqlExecutionHistory.copySql') }}</span>
          </el-button>
          <el-button v-else-if="structureView === 'structure' && hasAccess && draftID" :disabled="running" @click="preview">
            {{ tr('database.databaseSession.shuJuYuLan') }}
          </el-button>
        </div>
      </header>
      <template v-if="structureView === 'ddl'">
        <p v-if="ddlLoading" class="structure-state" role="status">{{ tr('common.collectionState.loading') }}</p>
        <div v-else-if="ddlError" class="structure-state" role="alert">
          {{ ddlError === 'agent_updating' ? tr('common.forms.agentUpdating')
            : ddlError === 'limit' ? tr('database.databaseSession.ddlTooLarge') : tr('database.databaseSession.ddlUnavailable') }}
          <el-button v-if="ddlError !== 'limit'" link @click="loadDDL">{{ tr('common.collectionState.retry') }}</el-button>
        </div>
        <template v-else-if="ddl">
          <p v-if="ddlCopyState === 'failed'" class="ddl-note" role="alert">{{ tr('database.databaseSession.ddlCopyFailed') }}</p>
          <pre class="ddl-text" tabindex="0" aria-label="DDL"><code>{{ ddl }}</code></pre>
        </template>
      </template>
      <div v-else-if="!columns" class="structure-state">
        <el-button v-if="structureFailed" link @click="selectTable(selected)">{{ tr('database.databaseSession.againReadZiDuanYuIndex') }}</el-button>
        <span v-else role="status">{{ tr('database.databaseSession.ongoingReadZiDuanYuIndex') }}</span>
      </div>
      <template v-else>
        <h3>{{ tr('database.databaseSession.ziDuan') }}</h3>
        <el-table v-responsive-table :data="columns?.rows ?? []" :show-header="!!columns?.rows.length" :empty-text="tr('database.databaseSession.zanWuZiDuan')">
          <el-table-column
            v-for="(column, index) in columns?.columns"
            :key="index"
            :label="metadataLabels[column.toLowerCase()] ?? column"
            min-width="140"
            show-overflow-tooltip
          >
            <template #default="{ row }">{{ row[index] ?? 'NULL' }}</template>
          </el-table-column>
        </el-table>
        <h3>{{ tr('database.databaseSession.index') }}</h3>
        <el-table v-responsive-table :data="indexes?.rows ?? []" :show-header="!!indexes?.rows.length" :empty-text="tr('database.databaseSession.zanWuIndex')">
          <el-table-column
            v-for="(column, index) in indexes?.columns"
            :key="index"
            :label="metadataLabels[column.toLowerCase()] ?? column"
            min-width="160"
            show-overflow-tooltip
          >
            <template #default="{ row }">{{ row[index] ?? 'NULL' }}</template>
          </el-table-column>
        </el-table>
      </template>
    </div>
  </main>
  <ConfirmDialog
    v-model="confirmVisible"
    :title="tr('database.databaseSession.confirmExecuteSql')"
    width="760px"
    :close-on-click-modal="false"
    :busy="busy"
    :confirm-text="tr('database.databaseSession.confirmExecute')"
    @confirm="confirm"
    @closed="abandon"
  >
    <p class="confirmation-warning">
      {{ prepared?.reexecution && prepared.requires_confirmation
        ? `${prepared.reexecution.returning
          ? tr('database.databaseSession.againExecuteKeNengZaiCiEditShuJu')
          : tr('database.databaseSession.againQueryKeNengZaiCiFuZuoYong')}${prepared.reexecution.manual ? tr('database.databaseSession.zaiYuanShouDongShiWuHuoHuiGun') : tr('database.databaseSession.successHouZiDongSubmitCannotHuiGun')}`
        : prepared?.unfiltered_write
        ? tr('database.databaseSession.editYuJuWeiShiYongDingFanWei', { description: txn.manual.value ? tr('database.databaseSession.jiangZaiCurrentShouDongShiWuZhongExecute') : tr('database.databaseSession.successHouZiDongSubmitCannotHuiGun') })
        : plainWrite && !txn.manual.value
        ? tr('database.databaseSession.successHouZiDongSubmitCannotHuiGun')
        : txn.manual.value
        ? (connection.engine !== 'postgres'
          ? tr('database.databaseSession.ciSqlJiangZaiCurrentShouSessionZhongExecute')
          : tr('database.databaseSession.ciYuJuBaoHanXieWuNeiExecute'))
        : tr('database.databaseSession.ciYuJuBaoHanXieCannotHuiGun') }}
    </p>
    <pre class="confirmation-sql">{{ snapshot }}</pre>
  </ConfirmDialog>
</template>

<style scoped>
.schema-sidebar {
  width: 260px;
  flex-shrink: 0;
  border-right: 1px solid #333;
  background: #181818;
  display: flex;
  flex-direction: column;
}
@media (width > 900px) {
  .schema-sidebar {
    width: var(--workspace-schema-width, 260px);
    border-right: 0;
  }
}
.connection-details {
  padding: 20px 16px 16px;
  display: grid;
  gap: 6px;
  font-size: 13px;
}
.connection-details span {
  color: #929292;
  font-size: 12px;
}
.tree-tools {
  display: flex;
  padding: 0 12px 14px;
  gap: 8px;
}
.schema-tree {
  overflow: auto;
  padding: 0 8px 20px;
  font-size: 13px;
}
.schema-tree summary {
  cursor: pointer;
  padding: 10px 8px;
  line-height: 20px;
}
.schema-tree summary .schema-status {
  display: inline-block;
  vertical-align: top;
  line-height: 20px;
}
.schema-marker {
  padding: 0 8px;
  color: #c9a66b;
}
.table-node {
  width: 100%;
  border: 0;
  display: flex;
  gap: 10px;
  padding: 8px 12px 8px 32px;
  background: transparent;
  color: #c9c9c9;
  text-align: left;
  cursor: pointer;
  white-space: nowrap;
}
.table-node:hover:not(.selected) {
  background: var(--oc-hover);
}

.table-node.selected {
  background: color-mix(in srgb, #293449 var(--wallpaper-strong, 100%), transparent);
  color: #a8caff;
}
.tree-empty {
  padding: 20px 10px;
  color: #929292;
}
.schema-info {
  display: flex;
  align-items: center;
  gap: 6px;
  line-height: 18px;
  white-space: nowrap;
}
.schema-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}
.schema-status {
  flex: none;
  color: var(--oc-secondary);
  font-size: 12px;
}
.structure-state {
  display: flex;
  align-items: center;
  min-height: 36px;
  color: var(--oc-secondary);
}
.sql-main {
  --sql-toolbar-inline-padding: 12px;
  --sql-control-size: 32px;
  --result-checkbox-size: 14px;
  flex: 1;
  height: 100%;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
}
.sql-tabs {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 5px var(--sql-toolbar-inline-padding) 6px;
  border-bottom: 1px solid var(--oc-border);
}
.sql-tabs button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  min-height: 30px;
  padding: 0 12px;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  font-size: 13px;
  line-height: 1;
  cursor: pointer;
}
.sql-tabs button:hover {
  background: var(--oc-hover);
}
.sql-tabs button.active,
.structure-tab.active {
  background: var(--el-fill-color);
  color: var(--oc-text);
  font-weight: 600;
}
.structure-tab {
  display: inline-flex;
  align-items: center;
  min-width: 0;
  max-width: 100%;
  border-radius: var(--oc-radius-control);
  color: var(--oc-secondary);
}
.sql-tabs .structure-tab-title {
  display: block;
  min-width: 0;
  max-width: 16em;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: inherit;
}
.sql-tabs .structure-tab-close {
  flex: none;
  padding-inline: 6px;
}
.sql-tabs button:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}
.limit-label {
  margin-left: auto;
  padding-right: 18px;
  color: #888;
  font-size: 12px;
}
.transaction-state {
  color: #e5ba70;
  font-size: 13px;
}
.transaction-state.is-count {
  min-inline-size: var(--sql-control-size);
  padding-inline: 6px;
  border-radius: var(--oc-radius-control);
  background: var(--oc-hover);
  color: var(--oc-secondary);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  line-height: var(--sql-control-size);
  text-align: center;
}
.query-toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 8px var(--sql-toolbar-inline-padding);
  border-bottom: 1px solid #333;
}
.query-toolbar .transaction-mode {
  /* The segmented control adds 3px of padding above and below the options. */
  --segment-height: calc(var(--sql-control-size) - 6px);
}

@media (min-width: 901px) {
  .editor-pane {
    resize: vertical;
    overflow: hidden;
    max-height: 70%;
  }
}

.editor-pane {
  height: 42%;
  min-height: 180px;
}
.result-toolbar {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  flex-wrap: wrap;
  column-gap: 8px;
  padding-inline: calc((40px - var(--result-checkbox-size)) / 2) 12px;
  border-block: 1px solid var(--oc-border);
}
.result-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
  max-width: 100%;
  margin-inline-start: auto;
  font-size: 12px;
  color: var(--oc-secondary);
}
.result-actions > .el-button {
  margin-inline-start: 0;
}
.execution-status {
  max-width: 24em;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.results-pane {
  flex: 1;
  min-height: 0;
  overflow: auto;
  display: flex;
  flex-direction: column;
}
.results-pane > .el-alert {
  flex-shrink: 0;
}
.result-paging {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  flex-shrink: 0;
  gap: 12px;
  padding: 6px 18px;
  color: var(--oc-secondary);
  font-size: 12px;
}
.result-column-header {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.column-comment {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: #999;
  font-size: 12px;
  font-weight: 400;
}
.script-stopped {
  padding: 10px 18px;
  color: #e5ba70;
}
.database-error {
  margin: 12px 18px;
  padding: 4px 12px;
  border-left: 2px solid #e17878;
  color: #e8a0a0;
}
.database-error pre {
  margin: 0 0 6px;
  font: 13px/1.6 "SFMono-Regular", Consolas, monospace;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.error-query {
  color: #ddd;
}
.statement-query {
  margin: 0;
  font: 13px/1.6 "SFMono-Regular", Consolas, monospace;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.result-tabs {
  flex: 1 1 144px;
  min-width: 0;
}
.result-tabs :deep(.el-tabs__header) {
  margin: 0;
}
.result-tabs :deep(.el-tabs__nav-wrap.is-scrollable) {
  padding: 0 36px 0 0;
}
.result-tabs :deep(.el-tabs__nav-prev),
.result-tabs :deep(.el-tabs__nav-next) {
  display: grid;
  place-items: center;
  inset-block: 0;
  width: 18px;
}
.result-tabs :deep(.el-tabs__nav-prev) {
  right: 18px;
  left: auto;
}
.result-tabs :deep(.el-tabs__active-bar),
.result-tabs :deep(.el-tabs__nav-wrap::after) {
  display: none;
}
.result-tabs :deep(.el-tabs__nav .el-tabs__item.is-top) {
  height: 30px;
  margin: 4px 4px 4px 0;
  padding: 0 10px;
  border-radius: var(--oc-radius-control);
  font-size: 12px;
  color: var(--oc-secondary);
}
.result-tabs :deep(.el-tabs__nav .el-tabs__item.is-active) {
  background: var(--oc-hover);
  color: var(--oc-text);
}
.execution-statistics :deep(th.el-table__cell),
.execution-statistics :deep(td.el-table__cell) {
  height: 30px;
  padding: 4px 0;
}
.result-tab-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  margin-left: 6px;
  padding: 0;
  border: 0;
  border-radius: 3px;
  background: transparent;
  color: inherit;
  cursor: pointer;
}
.result-tab-close:hover,
.result-tab-close:focus-visible {
  background: color-mix(in srgb, #343434 var(--wallpaper-strong, 100%), transparent);
  color: #eee;
}
.result-tab-close:focus-visible {
  outline: 1px solid #649bea;
  outline-offset: 1px;
}
.result-empty,
.workspace-empty {
  display: grid;
  place-content: center;
  min-height: 180px;
  color: #999;
  font-size: 13px;
  padding: 20px;
}
html.personal-workspace-wallpaper .result-empty > span {
  padding: 6px 10px;
  border-radius: var(--oc-radius-control);
  background-color: var(--wallpaper-control-surface);
  color: var(--oc-secondary);
}
.structure-pane {
  padding: 24px;
  overflow: auto;
}
.structure-pane header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.structure-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.structure-state {
  gap: 8px;
}
.ddl-note {
  color: var(--oc-secondary);
}
.ddl-text {
  overflow: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  padding: 16px;
  border: 1px solid var(--oc-border);
  background: var(--oc-bg);
  color: var(--oc-text);
  line-height: 1.6;
}
.structure-pane h2 {
  font-size: 17px;
  font-weight: 500;
}
.structure-pane h3 {
  font-size: 13px;
  font-weight: 500;
  margin-top: 28px;
}
.confirmation-warning {
  margin: 0 0 14px;
}
.confirmation-sql {
  max-height: 360px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-word;
  margin: 0;
  color: var(--confirm-text);
  background: var(--confirm-surface);
  border: 1px solid var(--confirm-divider);
  border-radius: 12px;
  padding: 16px;
  font:
    13px/1.65 'Hack Nerd Font Mono',
    Consolas,
    monospace;
}
.warning {
  color: #e6a23c;
}
.null-value {
  color: #777;
  font-style: italic;
}
@media (max-width: 900px) {
  .schema-backdrop {
    position: absolute;
    inset: 0;
    z-index: 9;
    border: 0;
    background: rgb(0 0 0 / 40%);
    touch-action: none;
  }

  .schema-sidebar {
    position: absolute;
    inset: 0 auto 0 0;
    z-index: 10;
    width: min(340px, calc(100% - 32px));
    padding-bottom: env(safe-area-inset-bottom);
  }

  .connection-details {
    position: relative;
    padding-right: 52px;
    overflow-wrap: anywhere;
  }

  .schema-close {
    position: absolute;
    top: 8px;
    right: 8px;
    display: grid;
    place-items: center;
    width: 44px;
    height: 44px;
    border: 0;
    background: transparent;
    color: var(--oc-secondary);
    cursor: pointer;
  }

  .schema-tree {
    min-height: 0;
    overscroll-behavior: contain;
  }

  .schema-tree summary,
  .table-node {
    min-height: 44px;
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .table-node > span {
    flex-shrink: 0;
  }

  .schema-tree summary {
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
  }

  .sql-tabs {
    flex-wrap: wrap;
    flex-shrink: 0;
  }

  .sql-tabs button {
    display: flex;
    align-items: center;
    gap: 6px;
    min-height: 44px;
    height: auto;
    max-width: 100%;
    padding: 10px 14px;
    overflow-wrap: anywhere;
  }

  .sql-tabs .structure-tab-close {
    min-width: 44px;
  }

  .limit-label {
    padding: 8px 14px;
  }

  .structure-pane {
    padding: 16px;
  }

  .structure-pane header {
    align-items: flex-start;
    flex-wrap: wrap;
    gap: 8px;
  }

  .structure-pane h2 {
    overflow-wrap: anywhere;
  }
}
.structure-empty {
  margin: auto;
  padding: 20px;
  text-align: center;
  color: var(--oc-secondary);
}
.select-table {
  min-height: 44px;
  padding: 0 16px;
  color: var(--oc-text);
  background: var(--oc-button-bg);
  border: 0;
  border-radius: 4px;
  cursor: pointer;
}
.select-table:hover {
  background: var(--oc-button-hover-bg);
}
.sql-icon-action.el-button {
  width: var(--sql-control-size);
  height: var(--sql-control-size);
  padding: 0;
}
.grid-toolbar-target {
  display: flex;
  min-width: 0;
}
.cancel-execution { min-inline-size: 8em; }
.query-toolbar .el-button {
  box-sizing: border-box;
  height: var(--sql-control-size);
}
.query-toolbar > .sql-icon-action + .sql-icon-action {
  margin-left: 0;
}
@media (max-width: 900px) {
  .sql-main {
    --sql-control-size: 44px;
  }
  .query-toolbar:has(.transaction-mode) .transaction-state:not(.is-count) {
    order: 1;
    flex-basis: 100%;
  }
}
</style>
