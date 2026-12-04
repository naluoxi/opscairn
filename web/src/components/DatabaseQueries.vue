<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import type { DatabaseConnection } from '@/apis/databases'
import { useAuth } from '@/stores/auth'
import { useDatabaseTransaction } from '@/databaseTransaction'
import { useAlertDialog, confirmDialog, promptDialog } from '@/utils/dialogs'
import { loadDrafts, mergeDrafts, newDraftID, saveDrafts, type Drafts, type QueryDraft } from '@/sqlDrafts'
import DatabaseSession from './DatabaseSession.vue'
import SQLExecutionHistory from './SQLExecutionHistory.vue'
import QueryDraftTab from './QueryDraftTab.vue'
import AppIcon from './AppIcon.vue'

const alertDialog = useAlertDialog()
const props = defineProps<{ connection: DatabaseConnection; active: boolean }>()
const hasAccess = computed(() => props.connection.access === 'read_only' || props.connection.access === 'read_write')
const emit = defineEmits<{ selectionChange: []; copilotSelection: [] }>()
const { user } = useAuth()
const owner = user.value!.id
const connectionID = props.connection.id
const initial = (): Drafts => ({ active: 'first', tabs: [{ id: 'first', title: tr('database.databaseQueries.query1'), sql: '' }] })
const placeholder: QueryDraft = { id: '', title: '', sql: '' }
const savedVisible = ref(false)
const historyVisible = ref(false)
const txn = useDatabaseTransaction(connectionID, owner, props.connection.sql_capability === 'manual',
  props.connection.engine === 'postgres' && !!props.connection.jdbc_driver_id)
const doc = ref<Drafts>(initial())
const ready = ref(false)
const visited = ref(new Set<string>())
const opened = computed(() => doc.value.tabs.filter(t => !t.closed))
const mountedTabs = computed(() => {
  if (!ready.value) return []
  if (!opened.value.length) return [placeholder]
  return opened.value.filter(t => visited.value.has(t.id))
})
const panels = new Map<string, InstanceType<typeof DatabaseSession>>()
const current = () => panels.get(doc.value.active)
function bindPanel(id: string, panel: unknown) {
  if (panel) panels.set(id, panel as InstanceType<typeof DatabaseSession>)
  else panels.delete(id)
}
const problem = ref<'' | 'load' | 'save' | 'conflict' | 'size'>('')
const reconciling = ref(false)
const syncing = ref(false)
let revision = 0
let base = initial()
let disposed = false
let timer: ReturnType<typeof setTimeout> | undefined
let task: Promise<boolean> | undefined
const copy = (d: Drafts): Drafts => ({ active: d.active, tabs: d.tabs.map(t => ({ ...t })) })
const differs = () => JSON.stringify(copy(doc.value)) !== JSON.stringify(copy(base))
function queueSave() {
  clearTimeout(timer)
  if (problem.value === 'size') problem.value = ''
  if (!problem.value) timer = setTimeout(() => { void flush() }, 320)
}

async function store() {
  syncing.value = true
  try {
    while (!disposed && user.value?.id === owner && hasAccess.value && ready.value && differs()) {
      const snapshot = copy(doc.value)
      const encoder = new TextEncoder()
      const sizes = snapshot.tabs.map(tab => encoder.encode(tab.sql).length)
      if (snapshot.tabs.length > 32 || sizes.some(size => size > 256 * 1024)
        || sizes.reduce((total, size) => total + size, 0) > 1024 * 1024) {
        problem.value = 'size'
        return false
      }
      const ack = await saveDrafts(connectionID, owner, revision, snapshot)
      if (disposed || user.value?.id !== owner || !hasAccess.value) return false
      revision = ack.revision
      base = snapshot
    }
    return true
  } catch (err) {
    problem.value = (err as { response?: {status: number} }).response?.status === 409 ? 'conflict' : 'save'
    return false
  } finally { syncing.value = false }
}
function flush(): Promise<boolean> {
  clearTimeout(timer)
  if (!ready.value || !differs()) return Promise.resolve(true)
  if (problem.value === 'conflict') return Promise.resolve(false)
  if (!task) task = store().finally(() => { task = undefined })
  return task
}

async function load() {
  if (!hasAccess.value) {
    visited.value.add('first')
    ready.value = true
    return
  }
  try {
    const saved = await loadDrafts(connectionID, owner)
    if (disposed || user.value?.id !== owner || !hasAccess.value) return
    base = copy(saved)
    revision = saved.revision
    doc.value = copy(base)
    problem.value = ''
    if (!saved.active && saved.tabs.length < 32) {
      const tab = !saved.revision ? initial().tabs[0]! : freshTab()
      doc.value.tabs.push(tab)
      doc.value.active = tab.id
      queueSave()
    }
    visited.value.add(doc.value.active)
    ready.value = true
  } catch { problem.value = 'load' }
}
async function reconcile() {
  if (syncing.value || reconciling.value) return
  reconciling.value = true
  try {
    if (problem.value === 'load') {
      await load()
      return
    }
    if (problem.value === 'conflict') {
      if (!await mayLeaveQuery()) return
      const remote = await loadDrafts(connectionID, owner)
      if (disposed || !hasAccess.value || user.value?.id !== owner) return
      const merged = mergeDrafts(base, doc.value, remote)
      base = copy(remote)
      revision = remote.revision
      doc.value = merged
      visited.value.add(merged.active)
    }
    problem.value = ''
    await flush()
  } catch {
    // Keep the last local version and its retry action on a failed read.
  } finally {
    reconciling.value = false
  }
}
function beforeUnload(e: BeforeUnloadEvent) {
  if (ready.value && differs()) { e.preventDefault(); e.returnValue = '' }
}
function visibility() {
  if (document.hidden && !problem.value) void flush()
}
onMounted(() => {
  void load()
  window.addEventListener('beforeunload', beforeUnload)
  document.addEventListener('visibilitychange', visibility)
})
watch(() => [props.active, hasAccess.value, user.value?.id] as const, ([active, allowed, actor]) => {
  if (!active || !allowed || actor !== owner) historyVisible.value = false
})
watch(() => hasAccess.value, (allowed) => {
  if (!allowed) {
    savedVisible.value = false
    ready.value = true
    clearTimeout(timer)
    doc.value = initial()
    base = initial()
    problem.value = ''
    visited.value = new Set(['first'])
  } else { ready.value = false; void load() }
})
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
  window.removeEventListener('beforeunload', beforeUnload)
  document.removeEventListener('visibilitychange', visibility)
})
async function mayLeaveQuery() {
  const pane = current()
  if (pane && !pane.canSwitch()) {
    void alertDialog(tr('database.databaseQueries.qingXianWanChengCurrentQueryZhongDeAction'), tr('database.databaseQueries.queryActionJinXingZhong'))
    return false
  }
  return !pane || await pane.leaveGrid()
}
async function focusOpenTab() {
  await nextTick()
  const panel = document.getElementById('panel-database:' + connectionID)
  const label = panel?.querySelector<HTMLButtonElement>('.draft-title[aria-pressed="true"]')
  const button = label ?? panel?.querySelector<HTMLButtonElement>('.saved-queries-button')
  button?.focus({ preventScroll: true })
}
async function select(id: string, keyboard = false) {
  if (id === doc.value.active) { savedVisible.value = false; return }
  if (!await mayLeaveQuery()) return
  const tab = doc.value.tabs.find(t => t.id === id)
  if (!tab) return
  tab.closed = false
  savedVisible.value = false
  doc.value.active = id
  visited.value.add(id)
  emit('selectionChange')
  queueSave()
  await nextTick()
  panels.get(id)?.showQuery()
  if (keyboard) await focusOpenTab()
}
function updateText(tab: QueryDraft, sql: string) {
  if (tab.sql === sql) return
  tab.sql = sql
  queueSave()
}
function freshTab(): QueryDraft {
  let n = 1
  while (doc.value.tabs.some(t => t.title === tr('database.databaseQueries.defaultQueryTitle', { number: n }))) n++
  return { id: newDraftID(), title: tr('database.databaseQueries.defaultQueryTitle', { number: n }), sql: '' }
}
async function add(statement = '') {
  if (!await mayLeaveQuery() || disposed || !props.active || !hasAccess.value || user.value?.id !== owner) return
  if (statement && !historyVisible.value) return
  if (doc.value.tabs.length >= 32) {
    void alertDialog(tr('database.databaseQueries.saved32GeQueryDeleteYiJianBiaoQian'), tr('database.databaseQueries.queryShuLiangYiDaShangXian'))
    return
  }
  if (statement) {
    const encoder = new TextEncoder()
    const bytes = doc.value.tabs.reduce((n, tab) => n + encoder.encode(tab.sql).length, encoder.encode(statement).length)
    if (bytes > 1024 * 1024) {
      void alertDialog(tr('database.databaseQueries.savedQueryZongLiangJiangChaoZheTiaoSql'), tr('database.databaseQueries.queryRongLiangYiDaShangXian'))
      return
    }
  }
  const tab = freshTab()
  tab.sql = statement
  historyVisible.value = false
  doc.value.tabs.push(tab)
  doc.value.active = tab.id
  visited.value.add(tab.id)
  emit('selectionChange')
  queueSave()
}
function closeHistory(reason?: string) {
  historyVisible.value = false
  if (reason) void alertDialog(reason, tr('database.databaseQueries.cannotReadExecuteLiShi'))
}
async function rename(tab: QueryDraft) {
  try {
    const name = (await promptDialog('', tr('database.databaseQueries.zhongMingMingQueryBiaoQian'), { inputValue: tab.title,
      inputValidator: value => !!value.trim() && Array.from(value.trim()).length <= 32 || tr('database.databaseQueries.enter132GeZiFu') })).value.trim()
    if (name && name !== tab.title) { tab.title = name; queueSave() }
  } catch { /* cancelled */ }
}
function move(tab: QueryDraft, delta: number) {
  const adjacent = opened.value[opened.value.indexOf(tab) + delta]
  if (!adjacent) return
  const i = doc.value.tabs.indexOf(tab)
  const target = doc.value.tabs.indexOf(adjacent)
  doc.value.tabs.splice(i, 1)
  doc.value.tabs.splice(target, 0, tab)
  queueSave()
}
async function close(tab: QueryDraft, permanent = false, keyboard = false) {
  if (tab.id === doc.value.active && !await mayLeaveQuery()) return
  if (permanent) {
    try {
      await confirmDialog(tr('database.databaseQueries.jiangCongBenZhangHaoZaiYeCannotRestore'),
        tr('database.databaseQueries.confirmDeleteQuery', { title: tab.title }), { type: 'warning', tone: 'danger', confirmButtonText: tr('database.databaseQueries.deleteQuery'), cancelButtonText: tr('database.databaseQueries.cancel') })
    } catch { return }
  }
  const index = opened.value.indexOf(tab)
  if (permanent) doc.value.tabs = doc.value.tabs.filter(t => t.id !== tab.id)
  else tab.closed = true
  panels.get(tab.id)?.forgetResult()
  visited.value.delete(tab.id)
  if (doc.value.active === tab.id) {
    doc.value.active = opened.value[Math.min(index, opened.value.length - 1)]?.id ?? ''
    visited.value.add(doc.value.active)
    emit('selectionChange')
  }
  queueSave()
  if (keyboard) await focusOpenTab()
}
async function beforeExecute() {
  // Only physical cursors occupy the shared manual connection. Re-query windows are independent.
  for (const panel of panels.values()) await panel.closeCursors()
}
async function requestClose() {
  if (!await flush()) return false
  return await current()?.requestClose() ?? true
}
onBeforeRouteLeave(async () => await flush())
function getSelection() { return current()?.getSelection() }
defineExpose({ requestClose, getSelection })
</script>

<template>
  <section v-if="active && !ready" class="draft-status" role="status">
    {{ problem === 'load' ? tr('database.databaseQueries.queryCaoGaoLoadFailed') : tr('database.databaseQueries.ongoingReadQueryCaoGao') }}
    <button v-if="problem" @click="reconcile">{{ tr('database.databaseQueries.retry') }}</button>
  </section>
  <DatabaseSession v-for="tab in mountedTabs" :key="tab.id" :ref="p => bindPanel(tab.id, p)"
    :draftID="tab.id" :connection="connection" :active="active && tab.id === doc.active"
    :text="tab.sql" :transaction="txn" :before-execute="beforeExecute"
    @edit="value => updateText(tab, value)" @selection-change="emit('selectionChange')" @copilot-selection="emit('copilotSelection')">
    <template #queries="{ inQuery, showQuery }">
      <div class="query-drafts" :aria-label="tr('database.databaseQueries.sqlQueryBiaoQian')">
        <QueryDraftTab v-for="(item, index) in opened" :key="item.id" :title="item.title"
          :first="index === 0" :last="index === opened.length - 1" :current="doc.active === item.id"
          :chosen="inQuery && doc.active === item.id"
          @select="keyboard => item.id === doc.active ? showQuery() : select(item.id, keyboard)" @rename="rename(item)"
          @move="delta => move(item, delta)" @close="keyboard => close(item, false, keyboard)" @remove="keyboard => close(item, true, keyboard)" />
      </div>
      <button type="button" class="draft-action" :aria-label="tr('database.databaseQueries.xinJianQueryBiaoQian')"
        :title="doc.tabs.length >= 32 ? tr('database.databaseQueries.yiDaDao32GeSavedQueryShangXian') : tr('database.databaseQueries.xinJianQueryBiaoQian')"
        @click="add()"><AppIcon name="plus" :size="16" /></button>
      <button type="button" class="draft-action saved-queries-button" :aria-label="tr('database.databaseQueries.savedQuery')" :title="tr('database.databaseQueries.savedQuery')"
        @click="savedVisible = true"><AppIcon name="folder" :size="16" /></button>
      <button type="button" class="draft-action" :aria-label="tr('database.databaseQueries.sqlExecuteLiShi')" :title="tr('database.databaseQueries.sqlExecuteLiShi')"
        @click="historyVisible = true"><AppIcon name="history" :size="17" /></button>
    </template>
    <template #empty>
      <button type="button" class="saved-open" @click="savedVisible = true">{{ tr('database.databaseQueries.openSavedQuery') }}</button>
    </template>
    <template #save-status>
      <div v-if="problem" class="draft-status" role="alert">
        <span>{{ problem === 'conflict' ? tr('database.databaseQueries.qiTaDeviceYiUpdateCaoNotYetSave') : problem === 'size' ? tr('database.databaseQueries.caoGaoChaoChuSaveShangJi1Mib') : tr('database.databaseQueries.queryCaoGaoNotYetSave') }}</span>
        <button v-if="problem !== 'size'" :disabled="reconciling" @click="reconcile">{{ problem === 'conflict' ? tr('database.databaseQueries.heBingCaoGao') : tr('database.databaseQueries.zhongShiSave') }}</button>
      </div>
    </template>
  </DatabaseSession>
  <SQLExecutionHistory v-if="historyVisible && active && hasAccess && user?.id === owner"
    :connection="connection" :owner="owner" @close="closeHistory" @load="statement => add(statement)" />
  <el-dialog v-model="savedVisible" :title="tr('database.databaseQueries.savedQuery')" width="min(420px, 92vw)" append-to-body>
    <div v-if="!doc.tabs.length">{{ tr('database.databaseQueries.haiMeiYouSavedDeQuery') }}</div>
    <div v-for="item in doc.tabs" :key="item.id" class="saved-row">
      <button type="button" class="saved-open" @click="select(item.id)">
        <AppIcon name="file" :size="15" /><span>{{ item.title }}</span>
        <small v-if="!item.closed">{{ tr('database.databaseQueries.yiOpen') }}</small>
      </button>
      <button type="button" class="draft-action oc-action-danger" :aria-label="tr('database.databaseQueries.deleteQueryLabel', { title: item.title })" :title="tr('database.databaseQueries.deleteQuery')"
        @click="close(item, true)"><AppIcon name="trash" :size="15" /></button>
    </div>
  </el-dialog>
</template>

<style scoped>
.query-drafts { display: flex; min-width: 0; overflow-x: auto; align-items: center; gap: 4px; scrollbar-width: thin; }
.draft-action, .saved-open {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  cursor: pointer;
  font: inherit;
}
.draft-action:not(.oc-action-danger),
.saved-open {
  color: var(--oc-secondary);
}
.draft-action { flex: none; min-width: 30px; min-height: 30px; }
.draft-action:not(.oc-action-danger):hover:enabled,
.saved-open:hover {
  color: var(--oc-text);
  background: var(--oc-hover);
}
.draft-action:disabled { opacity: 0.45; cursor: default; }
.saved-row { display: flex; align-items: center; gap: 8px; }
.saved-open { flex: 1; min-width: 0; justify-content: flex-start; padding: 10px; gap: 8px; text-align: left; }
.saved-open span { overflow-wrap: anywhere; }
.saved-open small { margin-left: auto; white-space: nowrap; color: var(--oc-secondary); }
.draft-status { padding: 8px 12px; color: var(--el-color-warning); background: var(--el-bg-color); }
.draft-status button { color: inherit; background: transparent; border: 0; text-decoration: underline; cursor: pointer; }
@media (max-width: 900px) {
  .draft-action { min-width: 40px; min-height: 44px; }
}
</style>
