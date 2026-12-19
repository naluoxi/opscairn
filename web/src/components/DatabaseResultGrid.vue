<script setup lang="ts">
import SegmentedControl from './SegmentedControl.vue'
import { locale, tr, type MessageKey } from '@/i18n'
import { resultWidths } from '@/utils/resultWidths'
import { formatResultText } from '@/utils/resultText'
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { isAxiosError } from 'axios'
import type { TableInstance } from 'element-plus'
import { databaseApi, type GridState, type SQLResult } from '@/apis/databases'
import { useAlertDialog, confirmDialog } from '@/utils/dialogs'
import { hasCSVFormula } from '@/utils/csv'
import { copyResultRows, selectResultRow } from '@/utils/resultSelection'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import { formError } from '@/utils/forms'
import AppIcon from './AppIcon.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import ConfirmDialog from './ConfirmDialog.vue'

type Cell = string | null
const alertDialog = useAlertDialog()
const props = defineProps<{
  widths: Record<number, number>
  result: SQLResult
  toolbar?: HTMLElement
  compact: boolean
  blocked: boolean
  streamMustClose: boolean
  manualRollbackRisk: boolean
}>()
const emit = defineEmits<{
  resize: [index: number, pixels: number]
  pending: [value: boolean]
  streamClosed: []
  transactionChanged: []
  saved: [updates: Record<number, Cell[]>]
}>()
const host = ref<HTMLElement>()
const table = ref<TableInstance>()
const available = ref(900)
const font = ref('13px sans-serif')
const observer = new ResizeObserver(entries => {
  const width = entries[0]?.contentRect.width
  if (width) available.value = width
})
watch(host, el => {
  observer.disconnect()
  if (el) {
    observer.observe(el)
    const style = getComputedStyle(el.querySelector('.el-table') ?? el)
    font.value = style.fontSize + ' ' + style.fontFamily
  }
}, { flush: 'post' })
onBeforeUnmount(() => observer.disconnect())
const context = document.createElement('canvas').getContext('2d')!
const autoWidths = computed(() => {
  // A detached canvas does not inherit the page language for font fallback.
  context.canvas.lang = locale.value
  context.font = font.value
  return resultWidths(props.result.columns, props.result.column_comments, props.result.rows, available.value,
    text => context.measureText(text).width)
})
function widthAt(index: number) { return props.widths[index] ?? autoWidths.value[index] ?? 100 }
function setWidth(index: number, pixels: number) { emit('resize', index, Math.round(Math.max(52, Math.min(1600, pixels)))) }
// Update the table width after the column props flush, before the next paint.
watch(() => props.widths, () => table.value?.doLayout(), { deep: true, flush: 'post' })
let drag: { pointer: number; index: number; start: number; width: number } | undefined
function startResize(index: number, e: PointerEvent) {
  if (e.button !== 0) return
  drag = { index, pointer: e.pointerId, start: e.clientX, width: widthAt(index) }
  const handle = e.currentTarget as HTMLElement
  handle.setPointerCapture(e.pointerId)
}
function moveResize(e: PointerEvent) {
  if (drag && drag.pointer === e.pointerId) setWidth(drag.index, drag.width + e.clientX - drag.start)
}
const capability = ref<GridState>()
const view = defineModel<'table' | 'text'>('view', { required: true })
const textArea = ref<HTMLPreElement>()
const resultText = computed(() => formatResultText(props.result.columns, props.result.rows))

async function showText() {
  if (editing.value || saving.value) return
  view.value = 'text'
  await nextTick()
  textArea.value?.focus({ preventScroll: true })
}

function selectText(event: KeyboardEvent) {
  if ((event.ctrlKey || event.metaKey) && !event.altKey && !event.shiftKey && !event.isComposing
      && event.key.toLowerCase() === 'a') {
    event.preventDefault()
    event.stopPropagation()
    const selection = window.getSelection()
    if (selection && textArea.value) {
      const range = document.createRange()
      range.selectNodeContents(textArea.value)
      selection.removeAllRanges()
      selection.addRange(range)
    }
  }
}

const selected = ref(new Set<number>())
const anchor = ref(-1)
const editing = ref(false)
const saving = ref(false)
const stoppedSave = ref<{ detail: string; label: MessageKey }>()
const stopReason = computed(() => stoppedSave.value?.detail)
const saveReceipt = ref('')
const { state: copyState, copy: writeCopy, reset: resetCopy } = useCopyFeedback({ selectionFirst: true })
const manualCopyOpen = ref(false)
const manualCopyText = ref('')
watch(selected, resetCopy)
watch(() => props.blocked, () => { saveReceipt.value = '' })
const drafts = ref<Record<number, Record<number, Cell>>>({})
const active = ref<{ row: number; col: number }>()
const changed = computed(() => Object.keys(drafts.value).length)
watch(() => editing.value && props.blocked && !!changed.value && !stopReason.value, unavailable => {
  if (unavailable) void alertDialog(tr('database.databaseResultGrid.shiWuConnectionUnavailableEditNotYetSave'), tr('database.databaseResultGrid.cannotSaveEdit'))
})
const all = computed(() => props.result.rows.length > 0 && selected.value.size === props.result.rows.length)
watch(() => changed.value > 0 || saving.value, value => emit('pending', value))
onBeforeUnmount(() => emit('pending', false))

watch(() => props.result.grid?.id ?? props.result, async (_, __, onCleanup) => {
  let relevant = true
  onCleanup(() => { relevant = false })
  selected.value = new Set()
  anchor.value = -1
  editing.value = false
  stoppedSave.value = undefined
  saveReceipt.value = ''
  active.value = undefined
  drafts.value = {}
  capability.value = undefined
  const page = props.result.grid
  if (!page) return
  try {
    const state = await databaseApi.inspectGrid(page)
    if (relevant && state.writable?.length) {
      capability.value = state
      if (state.rows) emit('saved', state.rows)
    }
  } catch { /* The result remains available for reading and copying. */ }
}, { immediate: true })

function select(row: number, event: MouseEvent, toggle = false) {
  selected.value = selectResultRow(selected.value, row, anchor.value, event.shiftKey, toggle || event.ctrlKey || event.metaKey)
  if (!event.shiftKey || anchor.value < 0) anchor.value = row
}
function rowClass({ rowIndex }: { rowIndex: number }) {
  return selected.value.has(rowIndex) ? 'grid-selected' : ''
}
function selectAll() {
  selected.value = all.value ? new Set() : new Set(props.result.rows.keys())
  anchor.value = -1
}
function keepRangeSelection(event: MouseEvent) {
  if (view.value === 'table' && !editing.value && (event.shiftKey || event.ctrlKey || event.metaKey)) event.preventDefault()
}
function rowClicked(row: Cell[], _column: unknown, event: MouseEvent) {
  if (editing.value || (!event.shiftKey && !event.ctrlKey && !event.metaKey && window.getSelection()?.toString())) return
  const index = props.result.rows.indexOf(row)
  if (index >= 0) select(index, event)
  host.value?.focus({ preventScroll: true })
}
async function copy(headers: boolean) {
  const rows = props.result.rows.filter((_, index) => selected.value.has(index))
  if (!rows.length) return
  if (hasCSVFormula(headers ? props.result.columns : [], rows)) {
    try {
      await confirmDialog(tr('database.databaseResultGrid.suoXuanContentKeNengBeiCopyYuanZhi'), tr('database.databaseResultGrid.copyResult'), { type: 'warning' })
    } catch { return }
  }
  const text = copyResultRows(props.result.columns, rows, headers)
  await writeCopy(text)
  if (copyState.value === 'failed') {
    manualCopyText.value = text
    manualCopyOpen.value = true
  }
}

function selectManualCopy(event: FocusEvent) {
  const field = event.target as HTMLTextAreaElement
  field.setSelectionRange(0, field.value.length, 'backward')
  field.scrollTop = 0
  field.scrollLeft = 0
}

function valueAt(row: number, col: number) {
  const fields = drafts.value[row]
  return fields && col in fields ? fields[col] : props.result.rows[row][col]
}
function change(row: number, col: number, value: Cell) {
  saveReceipt.value = ''
  const fields = { ...drafts.value[row] }
  if (value === props.result.rows[row][col]) delete fields[col]
  else fields[col] = value
  if (Object.keys(fields).length) drafts.value[row] = fields
  else delete drafts.value[row]
}
function editCell(row: number, col: number) {
  if (props.blocked || saving.value || stopReason.value) return
  active.value = { row, col }
  void nextTick(() => host.value?.querySelector<HTMLTextAreaElement>('textarea')?.focus())
}
async function beginEditing() {
  if (props.blocked || saving.value) return
  const result = props.result
  if (props.streamMustClose && result.can_fetch_more && result.cursor_execution_id && result.cursor_id) {
    try {
      await confirmDialog(tr('database.databaseResultGrid.editCurrentYeXuYaoGuanJiXuRead'), tr('database.databaseResultGrid.editCurrentYe'), {
        confirmButtonText: tr('database.databaseResultGrid.guanBiYouBiaoBingEdit'), cancelButtonText: tr('database.databaseResultGrid.cancel'),
      })
    } catch { return }
    try {
      await databaseApi.closeCursor(result.cursor_execution_id, result.cursor_id)
    } catch (error) {
      if (result === props.result) void alertDialog(formError(error, tr('database.databaseResultGrid.cannotGuanBiYouBiaoNotJinRuEdit')), tr('database.databaseResultGrid.cannotEditResult'))
      return
    }
    if (result !== props.result) return
    emit('streamClosed')
  }
  saveReceipt.value = ''
  if (view.value === 'table') editing.value = true
}
function beforeUnload(event: BeforeUnloadEvent) {
  event.preventDefault()
  event.returnValue = ''
}
watch(() => !!changed.value || saving.value, (dirty, _, cleanup) => {
  if (!dirty) return
  window.addEventListener('beforeunload', beforeUnload)
  cleanup(() => window.removeEventListener('beforeunload', beforeUnload))
})
async function leave() {
  if (saving.value) return false
  if (changed.value) {
    try {
      await confirmDialog(tr('database.databaseResultGrid.fangQiResultBiaoGeZhongSaveDeEdit'), tr('database.databaseResultGrid.fangQiEdit'), { tone: 'danger', confirmButtonText: tr('database.databaseResultGrid.fangQiEdit'), cancelButtonText: tr('database.databaseResultGrid.jiXuEdit') })
    } catch { return false }
  }
  editing.value = false
  drafts.value = {}
  active.value = undefined
  return true
}
function stopSaving(detail: string, label: MessageKey = 'database.databaseResultGrid.unsaved') {
  stoppedSave.value = { detail, label }
  void alertDialog(detail, tr('database.databaseResultGrid.saveEdit'))
}
async function save() {
  const page = props.result.grid
  if (!editing.value || !page || !capability.value || !changed.value || props.blocked || saving.value || stopReason.value) return
  const changes = Object.entries(drafts.value).map(([row, cells]) => ({ row: Number(row), cells }))
  saving.value = true
  saveReceipt.value = ''
  try {
    const state = await databaseApi.saveGrid(page, capability.value.generation, changes)
    capability.value = state
    drafts.value = {}
    if (!host.value?.querySelector('.grid-input :focus')) active.value = undefined
    emit('saved', state.rows ?? {})
    saveReceipt.value = page.transaction ? tr('database.databaseResultGrid.yiXieRuXingDaiSubmit', { count: changes.length }) : tr('database.databaseResultGrid.yiSubmitXing', { count: changes.length })
  } catch (error) {
    const code = isAxiosError(error) ? error.response?.data?.code : undefined
    if (code === 'agent_updating') {
      void alertDialog(tr('common.forms.agentUpdating'), tr('database.databaseResultGrid.editWeiSave'))
    } else if (code === 'grid_rejected') {
      try {
        capability.value = await databaseApi.inspectGrid(page)
        if (!capability.value.writable?.length) stopSaving(tr('database.databaseResultGrid.resultYeYiShiXiaoQingAgainQuery'))
        else void alertDialog(formError(error, tr('database.databaseResultGrid.editWeiSaveQingJianChaHouZaiSave')), tr('database.databaseResultGrid.editWeiSave'))
      } catch {
        stopSaving(tr('database.databaseResultGrid.connectionUnavailableQingHeShiShuHouAgainQuery'))
      }
    } else if (isAxiosError(error) && error.response?.status === 429) {
      void alertDialog(tr('database.databaseResultGrid.currentRequestFanMangEditNotZaiCiSave'), tr('database.databaseResultGrid.editWeiSave'))
    } else if (code === 'grid_conflict') {
      stopSaving(tr('database.databaseResultGrid.shuJuHuoShiWuYiHouHeDui'))
    } else if (code === 'grid_tx_rolled_back') {
      stopSaving(tr('database.databaseResultGrid.bingFaChongTuYiShiSubmitDeEdit'), 'database.databaseSession.yiHuiGun')
    } else if (code === 'grid_stale') {
      stopSaving(tr('database.databaseResultGrid.resultYeVersionYiBianHuaHouAgainQuery'))
    } else if (code === 'grid_readonly') {
      stopSaving(tr('database.databaseResultGrid.ciYeYiCannotKeKaoEditDeXing'))
    } else if (isAxiosError(error) && [403, 404].includes(error.response?.status ?? 0)) {
      stopSaving(tr('database.databaseResultGrid.yuanSessionHuoDatabasePermissionYiShiXiao'), 'common.status.unknown')
    } else {
      stopSaving(tr('database.databaseResultGrid.saveResultWeiConfirmQingHeHouAgainQuery'), 'common.status.unknown')
    }
  } finally {
    saving.value = false
    if (page.transaction) emit('transactionChanged')
  }
}
function keydown(event: KeyboardEvent) {
  if (view.value !== 'table' || !(event.ctrlKey || event.metaKey) || event.altKey || event.isComposing) return
  const key = event.key.toLowerCase()
  if (key === 's' && editing.value && changed.value && !event.shiftKey) {
    event.preventDefault()
    event.stopPropagation()
    if (!event.repeat) void save()
  } else if (key === 'c' && selected.value.size && !(event.target instanceof HTMLTextAreaElement) && !window.getSelection()?.toString()) {
    event.preventDefault()
    void copy(event.shiftKey)
  }
}
defineExpose({ leave })
</script>

<template>
  <div ref="host" class="result-grid" role="region" :aria-label="tr('database.databaseResultGrid.queryResult')" :tabindex="view === 'table' ? 0 : -1" @keydown="keydown" @mousedown="keepRangeSelection">
    <Teleport v-if="toolbar" :to="toolbar">
      <div class="grid-tools" @keydown="keydown">
        <SegmentedControl
          :model-value="view"
          size="small"
          :aria-label="tr('database.databaseResultGrid.resultShiTu')"
          :options="[
            { value: 'table', label: tr('database.databaseResultGrid.biaoGe') },
            {
              value: 'text',
              label: tr('database.databaseResultGrid.text'),
              disabled: editing || saving,
              title: editing ? tr('database.databaseResultGrid.tuiChuEditHouKeChaKanText') : undefined,
            },
          ]"
          @update:model-value="$event === 'text' ? showText() : view = 'table'"
        />
        <AppDropdown v-if="view === 'table' && selected.size" @command="copy($event === 'headers')">
          <template #trigger="{ trigger }">
            <button v-bind="trigger" class="grid-action" type="button" :aria-label="copyState === 'copied' ? tr('database.databaseResultGrid.yiCopyXing', { count: selected.size }) : tr('database.databaseResultGrid.copySuoXuanXing')" :title="tr('database.databaseResultGrid.copySuoXuanXing')">
              <AppIcon :name="copyState === 'copied' ? 'check' : 'clipboard'" :size="15" /><span>{{ selected.size }}</span>
            </button>
          </template>
          <AppDropdownItem command="rows">{{ tr('database.databaseResultGrid.copySuoXuanXing') }}</AppDropdownItem>
          <AppDropdownItem command="headers">{{ tr('database.databaseResultGrid.hanLieMingCopy') }}</AppDropdownItem>
        </AppDropdown>
        <button v-if="view === 'table' && capability?.writable?.length && !editing" class="grid-action" type="button"
          :aria-label="tr('database.databaseResultGrid.editResult')" :title="tr('database.databaseResultGrid.editResult')" :disabled="blocked" @click="beginEditing">
          <AppIcon name="edit" :size="16" />
        </button>
        <template v-if="editing">
          <button class="grid-action grid-save" :class="{ 'has-receipt': stopReason || saveReceipt }" type="button"
            :aria-label="saving ? tr('database.databaseResultGrid.ongoingSaveEdit') : stopReason || saveReceipt || tr('database.databaseResultGrid.saveEdit')"
            :title="stopReason || saveReceipt || tr('database.databaseResultGrid.saveEditCtrlS')" :aria-busy="saving"
            :disabled="!changed && !saveReceipt && !stopReason"
            :aria-disabled="!changed || saving || blocked || !!stopReason" @click="save">
            <template v-if="saving">{{ tr('database.databaseResultGrid.saveZhong') }}</template>
            <template v-else>
              <AppIcon :name="stopReason ? 'warning' : 'check'" :size="15" />
              {{ stoppedSave ? tr(stoppedSave.label) : saveReceipt ? (result.grid?.transaction ? tr('database.databaseResultGrid.daiSubmit') : tr('database.databaseResultGrid.yiSubmit')) : tr('database.databaseResultGrid.save') }}
            </template>
          </button>
          <button class="grid-action" type="button" :aria-label="tr('database.databaseResultGrid.tuiChuEdit')" :title="tr('database.databaseResultGrid.tuiChuEdit')" :disabled="saving" @click="leave"><AppIcon name="close" :size="15" /></button>
        </template>
      </div>
    </Teleport>
    <span class="copy-announcement" role="status">{{ copyState === 'copied' ? tr('database.databaseResultGrid.yiCopyXing', { count: selected.size }) : saveReceipt }}</span>
    <div v-if="editing && !stopReason && manualRollbackRisk" class="grid-notice" role="status">{{ tr('database.databaseResultGrid.bingFaChongTuKeNengWuHuiGun') }}</div>
    <template v-if="view === 'text'">
      <pre ref="textArea" class="result-text" :class="{ 'is-empty': !result.rows.length }" tabindex="0" role="textbox" :aria-label="tr('database.databaseResultGrid.queryResultText')"
        aria-readonly="true" aria-multiline="true" dir="ltr" @keydown="selectText">{{ resultText }}</pre>
      <span v-if="!result.rows.length" class="result-empty">{{ tr('database.databaseResultGrid.queryResultWeiKong') }}</span>
    </template>
    <el-table v-else ref="table" :data="result.rows" :fit="false" height="100%" :empty-text="tr('database.databaseResultGrid.queryResultWeiKong')"
      :row-class-name="rowClass"
      @row-click="rowClicked">
      <el-table-column :width="40" align="center">
        <template #header>
          <input type="checkbox" :aria-label="tr('database.databaseResultGrid.chooseCurrentYeQuanBuXing')" :checked="all" :indeterminate="selected.size > 0 && !all" @change="selectAll">
        </template>
        <template #default="{ $index }">
          <label class="row-selector" @click.stop><input type="checkbox" :aria-label="tr('database.databaseResultGrid.chooseDiXing', { rowNumber: $index + 1 })" :checked="selected.has($index)" @click.stop="select($index, $event, true)"></label>
        </template>
      </el-table-column>
      <el-table-column v-for="(column, index) in result.columns" :key="index" :label="column"
        :width="widthAt(index)" :show-overflow-tooltip="!editing">
        <template #header><div class="grid-heading">
          <span>{{ column }}</span>
          <small v-if="result.column_comments?.[index]" :title="result.column_comments[index]">{{ result.column_comments[index] }}</small>
          <span class="column-grip" role="separator" aria-orientation="vertical" :aria-label="tr('database.databaseResultGrid.resizeColumn', { column })"
            :aria-valuenow="widthAt(index)" :aria-valuemin="52" :aria-valuemax="1600" tabindex="0"
            @pointerdown.stop.prevent="startResize(index,$event)" @pointermove="moveResize"
            @lostpointercapture="drag = undefined" @click.stop
            @keydown.left.stop.prevent="setWidth(index,widthAt(index)-12)"
            @keydown.right.stop.prevent="setWidth(index,widthAt(index)+12)" />
        </div></template>
        <template #default="{ $index }">
          <div v-if="editing && active?.row === $index && active?.col === index" class="grid-input">
            <textarea :aria-label="tr('database.databaseResultGrid.diXing', { rowNumber: $index + 1, column })" rows="1" :value="valueAt($index, index) ?? ''"
              :placeholder="valueAt($index,index) === null ? 'NULL' : ''" :readonly="saving || blocked || !!stopReason"
              @input="change($index, index, ($event.target as HTMLTextAreaElement).value)"
              @keydown.esc.stop="active = undefined" />
            <button type="button" :title="tr('database.databaseResultGrid.sheWeiNull')" :aria-label="tr('database.databaseResultGrid.sheWeiNull')" :disabled="saving || blocked || !!stopReason" @click="change($index, index, null)">∅</button>
          </div>
          <button v-else-if="editing && capability?.writable?.includes(index)" type="button" class="grid-cell"
            :class="{ dirty: drafts[$index] && index in drafts[$index], 'grid-null': valueAt($index,index) === null }"
            :disabled="saving || blocked || !!stopReason" :aria-label="tr('database.databaseResultGrid.editDiXing', { rowNumber: $index + 1, column })"
            @click.stop="editCell($index,index)">{{ valueAt($index,index) ?? 'NULL' }}</button>
          <span v-else :class="{ 'grid-null': valueAt($index,index) === null }">{{ valueAt($index,index) ?? 'NULL' }}</span>
        </template>
      </el-table-column>
    </el-table>
  </div>
  <ConfirmDialog
    v-model="manualCopyOpen"
    :title="tr('database.databaseResultGrid.cannotXieRuJianTieBan')"
    :confirm-text="tr('assets.confirmationHost.dismiss')"
    :show-cancel="false"
    width="620px"
    @confirm="manualCopyOpen = false"
    @closed="manualCopyText = ''"
  >
    <label class="manual-result-copy">
      <span>{{ tr('database.databaseResultGrid.manualCopy') }}</span>
      <textarea :value="manualCopyText" rows="7" readonly autofocus @focus="selectManualCopy" />
    </label>
  </ConfirmDialog>
</template>

<style scoped>
.manual-result-copy {
  display: grid;
  gap: 8px;
}
.manual-result-copy textarea {
  box-sizing: border-box;
  width: 100%;
  padding: 8px;
  resize: none;
  border: 1px solid var(--confirm-border);
  border-radius: 7px;
  background: var(--confirm-surface);
  color: var(--confirm-text);
  font: 13px/1.5 var(--oc-mono);
  white-space: pre;
}
.manual-result-copy textarea:focus {
  outline: none;
  border-color: var(--confirm-primary);
  box-shadow: inset 0 0 0 1px var(--confirm-primary);
}
.copy-announcement {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip-path: inset(50%);
}
.result-grid {
  flex: 1;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.result-grid:focus-visible {
  outline: 2px solid var(--el-color-primary);
  outline-offset: -2px;
}
.result-text {
  flex: 1;
  min-height: 5em;
  min-width: 0;
  width: 100%;
  box-sizing: border-box;
  margin: 0;
  padding: 12px 14px;
  overflow: auto;
  user-select: text;
  cursor: text;
  border: 0;
  border-radius: 0;
  background: transparent;
  color: var(--el-text-color-primary);
  font: 13px/1.65 "Noto Sans Mono CJK SC", "Sarasa Mono SC", "MS Gothic", var(--oc-mono);
  font-variant-ligatures: none;
  white-space: pre;
}
.result-text:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}
.result-text.is-empty {
  flex: 0 0 auto;
  min-height: 0;
  padding-bottom: 0;
}
.result-empty {
  color: var(--el-text-color-secondary);
  padding: 8px 14px;
}
.row-selector {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 24px;
  width: 100%;
  cursor: pointer;
}
.result-grid :deep(td.el-table__cell), .result-grid :deep(th.el-table__cell) {
  padding: 3px 0;
  height: 32px;
}
.result-grid input[type=checkbox] {
  width: var(--result-checkbox-size, 14px);
  height: var(--result-checkbox-size, 14px);
  margin: 0;
  accent-color: var(--el-color-primary);
  cursor: pointer;
  vertical-align: middle;
}
.result-grid :deep(.grid-selected td.el-table__cell) {
  background: color-mix(in srgb, var(--el-color-primary-light-9) var(--wallpaper-strong, 100%), transparent);
}
.grid-tools, .grid-action, .grid-input {
  display: inline-flex;
  align-items: center;
}
.grid-tools {
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 3px;
}
.grid-action {
  justify-content: center;
  gap: 4px;
  min-width: 28px;
  min-height: 28px;
  padding: 2px 6px;
  border: 0;
  border-radius: 4px;
  color: var(--el-text-color-regular);
  background: transparent;
  font: inherit;
  cursor: pointer;
}
.grid-action:hover, .grid-cell:hover {
  background: var(--el-fill-color-light);
}
.grid-save, .grid-cell.dirty {
  color: var(--el-color-primary);
}
.grid-action:disabled,
.grid-save[aria-disabled="true"] {
  opacity: .5;
  cursor: default;
}
.grid-save.has-receipt {
  color: var(--oc-secondary);
  opacity: 1;
}
.grid-heading {
  display: flex;
  flex-direction: column;
  line-height: 1.35;
}
.grid-heading small, .grid-null {
  font-weight: normal;
  color: var(--el-text-color-secondary);
}
.grid-heading small {
  font-size: 11px;
  overflow: hidden;
  text-overflow: ellipsis;
}
.grid-cell {
  display: block;
  width: 100%;
  text-align: left;
  min-height: 25px;
  padding: 0 3px;
  background: transparent;
  border: 1px solid transparent;
  border-radius: 3px;
  color: inherit;
  font: inherit;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  cursor: text;
}
.grid-cell.dirty {
  border-style: solid;
  border-color: var(--el-color-primary);
}
.grid-input {
  width: 100%;
  border: 1px solid var(--el-color-primary);
  border-radius: 3px;
}
.grid-input textarea {
  min-width: 0;
  width: 100%;
  padding: 3px;
  background: var(--el-bg-color);
  border: none;
  color: inherit;
  font: inherit;
  resize: none;
  outline: none;
}
.grid-input button {
  min-width: 24px;
  border: none;
  background: transparent;
  color: var(--el-text-color-secondary);
  cursor: pointer;
}
.grid-cell:disabled {
  cursor: default;
  user-select: text;
}
.grid-notice {
  padding: 6px 10px;
  font-size: 13px;
  line-height: 1.5;
  color: var(--el-color-warning-dark-2);
}
.grid-save { min-inline-size: 6em; justify-content: center; }
.grid-cell:hover, .grid-cell:focus-visible {
  border-color: var(--el-border-color);
}
.grid-input:focus-within {
  box-shadow: 0 0 0 1px var(--el-color-primary);
}
@media (max-width: 700px) {
  .grid-action, .row-selector { min-height: 36px; }
  .grid-input textarea, .grid-cell { min-height: 30px; }
}

.result-grid :deep(th.el-table__cell) { position: relative; }
.column-grip {
  position: absolute; z-index: 1; right: 0; top: 0; bottom: 0; width: 14px;
  cursor: col-resize; touch-action: none; user-select: none;
}
.column-grip::after { content: ''; position: absolute; right: 1px; top: 22%; bottom: 22%; border-right: 1px solid var(--oc-border); }
.column-grip:hover::after, .column-grip:focus-visible::after { border-color: var(--oc-primary); }
.column-grip:focus-visible { outline: 1px solid var(--oc-primary); outline-offset: -2px; }
@media (max-width: 700px) { .column-grip { width: 20px; } }
</style>
