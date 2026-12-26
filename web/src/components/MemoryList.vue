<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { useListTable } from '@/composables/useListTable'
import { useReveal, waitForCrossfade } from '@/directives/reveal'
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { memoryApi, type MemoryEmbeddingAction, type MemoryEmbeddingStatus, type MemoryEntry, type MemoryKind, type MemoryRevision } from '@/apis/memory'
import { userApi } from '@/apis/users'
import type { Host, User } from '@/apis/types'
import { useAuth } from '@/stores/auth'
import { canDiscard, formError } from '@/utils/forms'
import { confirmDialog } from '@/utils/dialogs'
import AppIcon from './AppIcon.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import CollectionState from './CollectionState.vue'
import MemoryEditor from './MemoryEditor.vue'
import MemoryEntryContent from './MemoryEntryContent.vue'
import ResourceSelect from './ResourceSelect.vue'

const props = defineProps<{ kind: MemoryKind; hostId?: string; hosts: Host[]; hostsLoading?: boolean }>()
useListTable('listTable')

const { user } = useAuth()
const canCreate = computed(() => props.kind === 'personal'
  ? !!user.value && user.value.id !== '0'
  : user.value?.role === 'admin' && user.value.id !== '0')
const hostNames = computed(() => Object.fromEntries(props.hosts.map(host => [host.host_id, host.name])))
const items = ref<MemoryEntry[]>([])
const search = ref('')
const includeDeleted = ref(false)
const loading = ref(!!props.hostsLoading)
const error = ref('')
const nextOffset = ref<number | null>()
const opened = ref(false)
const detailLoading = ref(false)
const detailError = ref('')
const detailId = ref('')
const selected = ref<MemoryEntry>()
const editing = ref(false)
const editEntry = ref<MemoryEntry>()
const busy = ref(false)
const tab = ref('content')
const { vReveal, fadeOut, cancelFade } = useReveal()
const { vReveal: vRevision, fadeOut: fadeRevision, cancelFade: cancelRevision } = useReveal()
const switching = ref(false)
const history = ref<MemoryRevision[]>([])
const historyLoading = ref(false)
const historyError = ref('')
const selectedRevision = ref<MemoryRevision>()
const revisionContent = ref<HTMLElement>()
const panelLoading = ref(false)
const panelError = ref('')
const readers = ref<string[]>([])
const savedReaders = ref<string[]>([])
const readersSaved = ref(false)
const readerUsers = ref<User[]>([])
const readersReady = ref(false)
const readersDirty = computed(() => JSON.stringify([...readers.value].sort()) !== JSON.stringify([...savedReaders.value].sort()))
let listing: AbortController | undefined
let detailRequest: AbortController | undefined
let panelRequest: AbortController | undefined
let searchTimer: ReturnType<typeof setTimeout> | undefined
let indexTimer: ReturnType<typeof setTimeout> | undefined
let disposed = false
const indexBusy = ref('')
const indexError = ref('')
const indexLabels: Record<MemoryEmbeddingStatus, string> = {
  get disabled() { return tr('memory.memoryList.disabled') }, get pending() { return tr('memory.memoryList.pending') }, get processing() { return tr('memory.memoryList.chuLiZhong') }, get ready() { return tr('memory.memoryList.yiJiuXu') }, get failed() { return tr('memory.memoryList.failed') },
}
const factLabels = { get fact() { return tr('memory.memoryList.shiShi') }, get historical() { return tr('memory.memoryList.liShiJieLun') }, get hypothesis() { return tr('memory.memoryList.daiVerifyTuiCe') } }
const actionLabels: Record<string, string> = {
  get created() { return tr('memory.memoryList.xinZeng') }, get updated() { return tr('memory.memoryList.update') }, get deleted() { return tr('memory.memoryList.delete') }, get restored() { return tr('memory.memoryList.restore') }, get readers_updated() { return tr('memory.memoryList.diaoZhengGongXiang') },
}

function sourceLabel(source?: MemoryEntry['source']) {
  if (source?.kind === 'manual') return tr('memory.memoryList.renGong')
  if (source?.kind === 'ai') return 'AI'
  if (source?.kind === 'mcp') return 'MCP'
  return '—'
}

function invalidate(error: unknown) {
  const status = (error as { response?: { status?: number } }).response?.status
  if (status === 401 || status === 403 || status === 404) {
    selected.value = undefined
    history.value = []
    readers.value = []
    savedReaders.value = []
    editing.value = false
    editEntry.value = undefined
  }
}

async function refresh(append = false, quiet = false) {
  if (disposed || props.hostsLoading || (props.kind === 'machine' && !props.hostId)) return
  if (!quiet) {
    clearTimeout(searchTimer)
    searchTimer = undefined
  }
  listing?.abort()
  const request = new AbortController()
  listing = request
  if (!quiet) {
    loading.value = true
    error.value = ''
  }
  if (!append && !quiet) {
    items.value = []
    nextOffset.value = undefined
  }
  try {
    const result = await memoryApi.list({
      kind: props.kind,
      host_id: props.hostId,
      query: search.value.trim(),
      include_deleted: includeDeleted.value,
      offset: append ? nextOffset.value ?? 0 : 0,
      limit: quiet ? Math.max(20, items.value.length) : 20,
    }, request.signal)
    if (disposed || request !== listing) return
    items.value = append ? [...items.value, ...result.items] : result.items
    nextOffset.value = result.next_offset
  } catch (cause) {
    if (request.signal.aborted || request !== listing) return
    if (quiet) return
    error.value = formError(cause, tr('memory.memoryList.memoryListLoadFailed'))
    invalidate(cause)
  } finally {
    if (request === listing) {
      loading.value = false
      scheduleIndexRefresh()
    }
  }
}

function scheduleIndexRefresh() {
  clearTimeout(indexTimer)
  if (disposed || items.value.length > 50 || !items.value.some(entry =>
    entry.embedding_status === 'pending' || entry.embedding_status === 'processing')) return
  indexTimer = setTimeout(() => {
    if (!loading.value && !searchTimer && !indexBusy.value) void refresh(false, true)
    else scheduleIndexRefresh()
  }, 2000)
}

async function queueIndex(entry: MemoryEntry, action: MemoryEmbeddingAction) {
  if (indexBusy.value || !entry.can_write || entry.deleted_at) return
  indexBusy.value = entry.id
  indexError.value = ''
  try {
    await memoryApi.queueEmbedding(entry.id, action)
    items.value = items.value.map(item => item.id === entry.id && item.version === entry.version
      ? { ...item, embedding_status: 'pending' } : item)
    scheduleIndexRefresh()
  } catch (cause) {
    indexError.value = formError(cause, tr('memory.memoryList.weiNengAnPaiMemoryIndexRenWu'))
    invalidate(cause)
  } finally {
    indexBusy.value = ''
  }
}

watch(search, () => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(() => void refresh(), 300)
})
watch(includeDeleted, () => void refresh())
watch(() => [props.kind, props.hostId, props.hostsLoading], () => {
  opened.value = false
  editing.value = false
  selected.value = undefined
  editEntry.value = undefined
  search.value = ''
  includeDeleted.value = false
  indexError.value = ''
  detailRequest?.abort()
  panelRequest?.abort()
  void refresh()
}, { immediate: true })
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(searchTimer)
  clearTimeout(indexTimer)
  listing?.abort()
  detailRequest?.abort()
  panelRequest?.abort()
})
onBeforeRouteLeave(() => canDiscard(opened.value && readersDirty.value, busy.value))

async function open(entry: Pick<MemoryEntry, 'id'>) {
  detailRequest?.abort()
  panelRequest?.abort()
  const request = new AbortController()
  detailRequest = request
  selected.value = undefined
  detailId.value = entry.id
  history.value = []
  selectedRevision.value = undefined
  readers.value = []
  savedReaders.value = []
  readersReady.value = false
  detailError.value = ''
  panelError.value = ''
  tab.value = 'content'
  opened.value = true
  detailLoading.value = true
  try {
    const result = await memoryApi.read(entry.id, request.signal)
    if (!disposed && request === detailRequest) selected.value = result
  } catch (cause) {
    if (request.signal.aborted || request !== detailRequest) return
    detailError.value = formError(cause, tr('memory.memoryList.memoryLoadFailed'))
    invalidate(cause)
  } finally {
    if (request === detailRequest) detailLoading.value = false
  }
}

async function close(done: () => void) {
  if (!(await canDiscard(readersDirty.value, busy.value))) return
  cancelTabChange()
  detailRequest?.abort()
  panelRequest?.abort()
  done()
}

function create() {
  editEntry.value = undefined
  editing.value = true
}

async function edit() {
  if (!selected.value?.can_write || selected.value.deleted_at || busy.value) return
  if (!(await canDiscard(readersDirty.value))) return
  readers.value = [...savedReaders.value]
  editEntry.value = selected.value
  editing.value = true
}

async function saved(entry: MemoryEntry) {
  selected.value = entry
  tab.value = 'content'
  history.value = []
  selectedRevision.value = undefined
  await refresh()
}

function entryInvalidated() {
  selected.value = undefined
  opened.value = false
  void refresh()
}

function cancelTabChange() {
  if (!switching.value) return
  panelRequest?.abort()
  cancelFade()
  switching.value = false
}

function startPanelRequest() {
  panelRequest?.abort()
  panelLoading.value = false
  historyLoading.value = false
  panelRequest = new AbortController()
  return panelRequest
}

async function changeTab(next: string | number, previous: string | number) {
  if (next === tab.value) return true
  if (busy.value) return false
  if (previous === 'readers' && !(await canDiscard(readersDirty.value))) return false
  cancelRevision()
  const request = startPanelRequest()
  switching.value = true
  try {
    // Keep the visible tab intact until the destination has data or an error.
    if (next === 'history') await loadHistory(request)
    if (next === 'readers') await loadReaders(request)
    if (request.signal.aborted || request !== panelRequest || !selected.value || busy.value) return false
    if (next === 'readers' && (!selected.value.can_write || selected.value.deleted_at)) return false
    if (!await fadeOut()) return false
    if (previous === 'readers') readers.value = [...savedReaders.value]
    selectedRevision.value = undefined
    return true
  } finally {
    if (request === panelRequest) switching.value = false
  }
}

async function loadHistory(request = startPanelRequest()) {
  if (!selected.value) return
  historyLoading.value = true
  historyError.value = ''
  history.value = []
  try {
    const result = await memoryApi.history(selected.value.id, request.signal)
    if (!disposed && request === panelRequest && !request.signal.aborted) history.value = result.items
  } catch (cause) {
    if (request.signal.aborted || request !== panelRequest) return
    historyError.value = formError(cause, tr('memory.memoryList.liShiVersionLoadFailed'))
    invalidate(cause)
  } finally {
    if (request === panelRequest) historyLoading.value = false
  }
}

async function viewRevision(revision: MemoryRevision) {
  if (revision.version === selectedRevision.value?.version) cancelRevision()
  else if (selectedRevision.value && !await fadeRevision()) return
  selectedRevision.value = revision
  await nextTick()
  if (window.matchMedia('(max-width: 1024px)').matches) {
    // The outgoing snapshot stays at its original screen coordinates.
    await waitForCrossfade()
    if (!opened.value || tab.value !== 'history' || selectedRevision.value?.version !== revision.version) return
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    revisionContent.value?.scrollIntoView({ block: 'start', behavior: reduced ? 'instant' : 'smooth' })
  }
}

async function loadReaders(request = startPanelRequest()) {
  if (!selected.value) return
  readersSaved.value = false
  const id = selected.value.id
  panelLoading.value = true
  panelError.value = ''
  readerUsers.value = []
  readersReady.value = false
  try {
    const current = await memoryApi.read(id, request.signal)
    if (disposed || request !== panelRequest || request.signal.aborted) return
    selected.value = current
    if (!current.can_write || current.deleted_at) {
      readers.value = []
      savedReaders.value = []
      tab.value = 'content'
      return
    }
    const [grants, users] = await Promise.all([
      memoryApi.readers(id, request.signal), userApi.list(),
    ])
    if (disposed || request !== panelRequest || request.signal.aborted) return
    readerUsers.value = users.filter(item => item.role === 'user')
    readers.value = [...grants.user_ids]
    savedReaders.value = [...grants.user_ids]
    readersReady.value = true
  } catch (cause) {
    if (request.signal.aborted || request !== panelRequest) return
    panelError.value = formError(cause, tr('memory.memoryList.gongXiangUserLoadFailed'))
    invalidate(cause)
  } finally {
    if (request === panelRequest) panelLoading.value = false
  }
}

async function saveReaders() {
  if (!selected.value || busy.value || !readersDirty.value || panelLoading.value || panelError.value) return
  busy.value = true
  readersSaved.value = false
  panelError.value = ''
  try {
    selected.value = await memoryApi.setReaders(selected.value, [...readers.value])
    savedReaders.value = [...readers.value]
    readersSaved.value = true
    await refresh()
  } catch (cause) {
    panelError.value = formError(cause)
    invalidate(cause)
  } finally {
    busy.value = false
  }
}

async function reloadReaders() {
  if (busy.value || !(await canDiscard(readersDirty.value))) return
  await loadReaders()
}

async function remove() {
  const entry = selected.value
  if (!entry?.can_write || busy.value) return
  const confirmed = await confirmDialog(tr('memory.memoryList.keZaiXianShiDeletedZhongZheTiaoMemory'), tr('memory.memoryList.jiangMemoryYiRuDeleted'), {
    confirmButtonText: tr('memory.memoryList.delete'), cancelButtonText: tr('memory.memoryList.cancel'), type: 'warning', tone: 'danger',
  }).then(() => true, () => false)
  if (!confirmed) return
  busy.value = true
  try {
    selected.value = (await memoryApi.remove(entry, crypto.randomUUID())).entry
    await refresh()
  } catch (cause) {
    detailError.value = formError(cause)
    invalidate(cause)
    await refresh()
  } finally {
    busy.value = false
  }
}

async function restore(revision?: MemoryRevision) {
  const entry = selected.value
  if (!entry?.can_write || busy.value) return
  if (revision) {
    const confirmed = await confirmDialog(tr('memory.memoryList.jiangCurrentMemoryContentRestoreDaoVersion', { version: revision.version }), tr('memory.memoryList.restoreLiShiVersion'), {
      confirmButtonText: tr('memory.memoryList.restore'), cancelButtonText: tr('memory.memoryList.cancel'),
    }).then(() => true, () => false)
    if (!confirmed) return
  }
  busy.value = true
  try {
    selected.value = (await memoryApi.restore(entry, crypto.randomUUID(), revision?.version)).entry
    selectedRevision.value = undefined
    await refresh()
    tab.value = 'content'
  } catch (cause) {
    detailError.value = formError(cause)
    invalidate(cause)
    await refresh()
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="oc-collection">
    <div class="oc-toolbar oc-list-toolbar" :inert="hostsLoading">
      <el-input v-model="search" :placeholder="tr('memory.memoryList.searchContent')" clearable class="oc-search" @keyup.enter="refresh()">
        <template #prefix><AppIcon name="search" :size="16" /></template>
      </el-input>
      <el-checkbox v-model="includeDeleted">{{ tr('memory.memoryList.xianShiDeleted') }}</el-checkbox>
      <div class="oc-list-actions">
        <el-button :loading="loading" @click="refresh()">
          <template #icon>
            <AppIcon name="refresh" :size="15" />
          </template>
          {{ tr('memory.memoryList.refresh') }}
        </el-button>
        <el-button v-if="canCreate" type="primary" :disabled="loading || !!error || busy" @click="create">
          <AppIcon name="plus" :size="16" />{{ tr('memory.memoriesView.xinJianMemory') }}
        </el-button>
      </div>
    </div>
    <p v-if="indexError" class="oc-state-error" role="alert">{{ indexError }}</p>
    <CollectionState
      :loading="loading"
      :error="error"
      :count="items.length"
      :searching="!!search"
      :empty-text="tr('memory.memoryList.zanWuMemory')"
      @retry="refresh()"
      @clear="search = ''"
    >
      <el-table ref="listTable" v-responsive-table class="oc-list-surface" v-loading="loading" :data="items" row-key="id" @row-click="open">
        <el-table-column class-name="oc-mobile-primary" :label="tr('memory.entry.content')" min-width="300">
          <template #default="{ row }">
            <button class="memory-summary" @click.stop="open(row)">{{ row.content }}</button>
          </template>
        </el-table-column>
        <el-table-column :label="tr('memory.memoryList.xingZhi')" width="125">
          <template #default="{ row }">{{ factLabels[row.fact_type as keyof typeof factLabels] }}</template>
        </el-table-column>
        <el-table-column :label="tr('memory.memoryList.laiYuan')" width="100">
          <template #default="{ row }">{{ sourceLabel(row.source) }}</template>
        </el-table-column>
        <el-table-column class-name="oc-mobile-full" :label="tr('memory.memoryList.updatedAt')" min-width="180">
          <template #default="{ row }">{{ new Date(row.updated_at).toLocaleString(locale) }}</template>
        </el-table-column>
        <el-table-column :label="tr('memory.memoryList.status')" width="85">
          <template #default="{ row }">
            <span :class="{ deleted: row.deleted_at }">{{ row.deleted_at ? tr('memory.memoryList.deleted') : tr('memory.memoryList.youXiao') }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="tr('memory.memoryList.xiangLiangIndex')" min-width="100">
          <template #default="{ row }">
            {{ row.embedding_status === 'failed' && row.embedding_failure === 'dimension_mismatch'
              ? tr('memory.memoryList.failedWeiShuBuFu')
              : indexLabels[row.embedding_status as MemoryEmbeddingStatus] ?? '—' }}
          </template>
        </el-table-column>
        <el-table-column :label="tr('memory.memoryList.actions')" width="108" fixed="right" class-name="oc-actions">
          <template #default="{ row }">
            <el-button link type="primary" @click.stop="open(row)">{{ tr('memory.memoryList.view') }}</el-button>
            <AppDropdown
              v-if="row.can_write && !row.deleted_at && row.embedding_status && row.embedding_status !== 'disabled'"
              :disabled="!!indexBusy"
            >
              <template #trigger="{ trigger }">
                <el-button v-bind="trigger" link :aria-label="tr('memory.memoryList.gengDuoAction', { summary: row.content })" :disabled="!!indexBusy" @click.stop>
                  <AppIcon name="more" :size="16" />
                </el-button>
              </template>
              <AppDropdownItem v-if="row.embedding_status === 'failed'" @click="queueIndex(row, 'retry')">{{ tr('memory.memoryList.zhongShiIndex') }}</AppDropdownItem>
              <AppDropdownItem @click="queueIndex(row, 'rebuild')">{{ tr('memory.memoryList.rebuildIndex') }}</AppDropdownItem>
            </AppDropdown>
          </template>
        </el-table-column>
      </el-table>
    </CollectionState>
    <div v-if="!error && !loading && items.length" class="memory-footer">
      <span>{{ tr('memory.memoryList.tiaoMemory', { count: items.length }) }}</span>
      <el-button v-if="typeof nextOffset === 'number'" text @click="refresh(true)">{{ tr('memory.memoryList.jiaZaiGengDuo') }}</el-button>
    </div>
  </div>
  <el-drawer
    v-model="opened"
    :title="tr('memory.memoryList.memoryXiangQing')"
    size="min(760px, 100vw)"
    :before-close="close"
    :close-on-press-escape="!busy"
    :show-close="!busy"
    :close-on-click-modal="false"
    destroy-on-close
  >
    <CollectionState
      :loading="detailLoading"
      :error="detailError"
      :count="selected ? 1 : 0"
      :empty-text="tr('memory.memoryList.memoryUnavailable')"
      @retry="detailId && open({ id: detailId })"
    >
      <template v-if="selected">
        <el-tabs v-model="tab" :before-leave="changeTab" :aria-busy="switching" @tab-click="cancelTabChange">
          <el-tab-pane
            v-reveal:content.change="{ key: tab, ready: tab === 'content' }"
            :label="tr('memory.memoryList.content')" name="content"
          >
            <MemoryEntryContent :entry="selected" :host-names="hostNames" />
          </el-tab-pane>
          <el-tab-pane
            v-reveal:content.change="{ key: tab, ready: tab === 'history' && !historyLoading }"
            :inert="switching"
            :label="tr('memory.memoryList.liShiVersion')" name="history"
          >
            <CollectionState
              :loading="historyLoading"
              :error="historyError"
              :count="history.length"
              :empty-text="tr('memory.memoryList.zanWuLiShiVersion')"
              @retry="loadHistory()"
            >
              <el-table
                v-responsive-table
                :data="history"
                row-key="version"
                highlight-current-row
                @row-click="viewRevision"
              >
                <el-table-column class-name="oc-mobile-primary" :label="tr('memory.memoryList.version')" width="90">
                  <template #default="{ row }">{{ row.version }}</template>
                </el-table-column>
                <el-table-column :label="tr('memory.memoryList.bianGeng')" width="110">
                  <template #default="{ row }">{{ actionLabels[row.action] || tr('memory.memoryList.update') }}</template>
                </el-table-column>
                <el-table-column :label="tr('memory.memoryList.actionZhe')" min-width="120">
                  <template #default="{ row }">{{ row.actor_name || '—' }}</template>
                </el-table-column>
                <el-table-column class-name="oc-mobile-full" :label="tr('memory.memoryList.time')" min-width="180">
                  <template #default="{ row }">{{ new Date(row.created_at).toLocaleString(locale) }}</template>
                </el-table-column>
                <el-table-column :label="tr('memory.memoryList.actions')" width="80" class-name="oc-action-cell">
                  <template #default="{ row }">
                    <el-button link @click.stop="viewRevision(row)">{{ tr('memory.memoryList.view') }}</el-button>
                  </template>
                </el-table-column>
              </el-table>
              <div
                v-if="selectedRevision"
                ref="revisionContent"
                v-revision:content="{ key: selectedRevision.version }"
                class="revision-content"
              >
                <MemoryEntryContent :entry="selectedRevision.entry" :host-names="hostNames" />
                <el-button
                  v-if="selected.can_write && selectedRevision.version !== selected.version"
                  :loading="busy"
                  class="restore-version"
                  @click="restore(selectedRevision)"
                >{{ tr('memory.memoryList.restoreCiVersion') }}</el-button>
              </div>
            </CollectionState>
          </el-tab-pane>
          <el-tab-pane
            v-if="kind === 'environment' && selected.can_write && !selected.deleted_at"
            v-reveal:content.change="{ key: tab, ready: tab === 'readers' && !panelLoading }"
            :inert="switching"
            :label="tr('memory.memoryList.gongXiangUser')"
            name="readers"
          >
            <el-alert v-if="readersReady && panelError" :title="panelError" type="error" :closable="false" class="oc-form-error" />
            <el-button v-if="readersReady && panelError" :disabled="busy" class="reload-readers" @click="reloadReaders">{{ tr('memory.memoryList.reload') }}</el-button>
            <CollectionState
              :loading="panelLoading"
              :error="!readersReady ? panelError : ''"
              :count="readerUsers.length"
              :empty-text="tr('memory.memoryList.zanWuPuTongUser')"
              @retry="loadReaders()"
            >
              <el-form label-position="top" :disabled="busy || panelLoading">
                <el-form-item :label="tr('memory.memoryList.yunXuReadDeUser')">
                  <ResourceSelect v-model="readers" multiple filterable clearable :placeholder="tr('memory.memoryList.chooseUser')">
                    <el-option
                      v-for="person in readerUsers"
                      :key="person.id"
                      :value="person.id"
                      :label="`${person.username}${person.enabled ? '' : tr('memory.memoryList.yiJinYong')}`"
                    />
                  </ResourceSelect>
                </el-form-item>
                <el-button
                  class="save-readers oc-stable-loading"
                  type="primary"
                  :disabled="!readersDirty || !!panelError"
                  :loading="busy"
                  :aria-busy="busy"
                  @click="saveReaders"
                >{{ readersSaved && !readersDirty ? tr('memory.memoryList.gongXiangSaved') : tr('memory.memoryList.saveGongXiangUser') }}</el-button>
              </el-form>
            </CollectionState>
          </el-tab-pane>
        </el-tabs>
      </template>
    </CollectionState>
    <template #footer>
      <div class="detail-footer">
        <el-button
          v-if="selected?.can_write && !selected.deleted_at"
          link
          type="danger"
          :disabled="busy || switching || !!detailError"
          @click="remove"
        >{{ tr('memory.memoryList.delete') }}</el-button>
        <span class="footer-spacer" />
        <el-button :disabled="busy" @click="close(() => opened = false)">{{ tr('memory.memoryList.close') }}</el-button>
        <el-button
          v-if="selected?.can_write && selected.deleted_at"
          type="primary"
          :loading="busy"
          :disabled="switching || !!detailError"
          @click="restore()"
        >{{ tr('memory.memoryList.restoreMemory') }}</el-button>
        <el-button v-else-if="selected?.can_write" type="primary" :disabled="busy || switching || !!detailError" @click="edit">{{ tr('memory.memoryList.edit') }}</el-button>
      </div>
    </template>
  </el-drawer>
  <MemoryEditor
    v-model="editing"
    :kind="kind"
    :host-id="hostId"
    :entry="editEntry"
    :hosts="hosts"
    @saved="saved"
    @uncertain="refresh()"
    @invalidated="entryInvalidated"
  />
</template>

<style scoped>
.save-readers {
  min-width: calc(6em + 32px);
}

.memory-summary {
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  overflow: hidden;
  max-width: 100%;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--oc-text);
  font: inherit;
  line-height: 1.7;
  text-align: left;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  cursor: pointer;
}
.memory-summary:hover {
  color: var(--oc-primary);
}
.memory-footer,
.detail-footer {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.memory-footer {
  justify-content: space-between;
  padding: 14px 0;
  color: var(--oc-muted);
  font-size: 12px;
}
.footer-spacer {
  flex: 1;
}
.detail-footer {
  width: 100%;
}
.revision-content {
  margin-top: 24px;
  padding-top: 20px;
  border-top: 1px solid var(--oc-border);
}
.restore-version {
  margin-top: 20px;
}
.reload-readers {
  margin-bottom: 14px;
}
.deleted {
  color: var(--el-color-danger);
}

@media (max-width: 600px) {
  .detail-footer :deep(.el-button) {
    margin-left: 0;
  }

  .revision-content {
    scroll-margin-top: 12px;
  }
}
</style>
