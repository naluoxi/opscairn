<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { aiLibraryApi, type LibraryFile, type LibraryLimits } from '@/apis/aiLibrary'
import { bytes } from '@/apis/monitoring'
import { libraryError } from '@/ai/library'
import { confirmDialog } from '@/utils/dialogs'
import { locale, tr } from '@/i18n'
import AppIcon from './AppIcon.vue'
import CollectionState from './CollectionState.vue'

defineProps<{ canAttach: boolean; canNavigate: boolean; busy: boolean }>()
const emit = defineEmits<{
  close: []
  attach: [files: LibraryFile[]]
  open: [file: LibraryFile]
  deleted: [ids: string[]]
}>()
const visible = ref(true)
const source = ref<LibraryFile['source'] | ''>('')
const search = ref('')
const files = ref<LibraryFile[]>([])
const selected = ref<string[]>([])
const used = ref(0)
const limits = ref<LibraryLimits>()
const total = ref(0)
const page = ref(1)
const limit = 20
const pages = computed(() => Math.max(1, Math.ceil(total.value / limit)))
const loading = ref(false)
const removing = ref(false)
const error = ref('')
const removalError = ref('')
const lifetime = new AbortController()
let request: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined
onBeforeUnmount(() => {
  lifetime.abort()
  request?.abort()
  clearTimeout(timer)
})

async function load() {
  clearTimeout(timer)
  request?.abort()
  const current = new AbortController()
  request = current
  loading.value = true
  error.value = ''
  selected.value = []
  files.value = []
  try {
    const result = await aiLibraryApi.list({ page: page.value, limit, q: search.value.trim() || undefined, source: source.value || undefined }, current.signal)
    if (current.signal.aborted) return
    total.value = result.total
    used.value = result.used_bytes
    limits.value = result.limits
    if (page.value > pages.value) {
      page.value = pages.value
      return
    }
    files.value = result.items ?? []
  } catch (cause) {
    if (!current.signal.aborted) error.value = libraryError(cause)
  } finally {
    if (!current.signal.aborted) loading.value = false
  }
}

watch(search, () => {
  clearTimeout(timer)
  request?.abort()
  loading.value = true
  selected.value = []
  files.value = []
  timer = setTimeout(firstPage, 220)
})
function firstPage() {
  if (page.value === 1) void load()
  else page.value = 1
}
watch(source, firstPage)
watch(page, load, { immediate: true })

function toggleAll() {
  selected.value = selected.value.length === files.value.length ? [] : files.value.map(file => file.id)
}

async function remove(ids: string[]) {
  if (removing.value) return
  const label = tr('ai.aiChatView.delete')
  try {
    await confirmDialog(tr('ai.library.confirm', { count: ids.length }), label, { confirmButtonText: label, tone: 'danger' })
  } catch { return }
  if (lifetime.signal.aborted) return
  removalError.value = ''
  removing.value = true
  try {
    await aiLibraryApi.remove(ids, lifetime.signal)
    if (lifetime.signal.aborted) return
    emit('deleted', ids)
    await load()
  } catch (cause) {
    if (!lifetime.signal.aborted) removalError.value = libraryError(cause)
  } finally {
    removing.value = false
  }
}
function date(value: string) {
  return new Date(value).toLocaleString(locale.value, { dateStyle: 'medium', timeStyle: 'short' })
}
</script>

<template>
  <el-dialog v-model="visible" append-to-body align-center class="oc-form-dialog" style="align-self:center"
    :title="tr('ai.library.title')" width="min(890px, calc(100vw - 24px))"
    :close-on-click-modal="!removing" :close-on-press-escape="!removing" :show-close="!removing" @closed="emit('close')">
    <div class="library">
      <div class="controls">
        <el-input v-model="search" clearable maxlength="255" :disabled="removing"
          :placeholder="tr('ai.library.search')" :aria-label="tr('ai.library.search')">
          <template #prefix><AppIcon name="search" :size="16" /></template>
        </el-input>
        <div v-if="limits" class="usage">
          <span>{{ bytes(used) }} / {{ bytes(limits.quota_bytes) }}</span>
          <progress :aria-label="tr('ai.library.quota')" :value="used" :max="limits.quota_bytes" />
        </div>
      </div>
      <div class="filters">
        <button v-for="value in (['', 'upload', 'delivery'] as const)" :key="value" type="button"
          :disabled="removing" :aria-pressed="source === value" @click="source = value">
          {{ tr(value === 'upload' ? 'ai.library.uploads' : value === 'delivery' ? 'ai.library.deliveries' : 'alerts.alertsView.quanBu') }}
        </button>
      </div>
      <CollectionState class="results" :key="page" :loading="loading" :count="files.length" :error="error"
        :empty-text="tr(search || source ? 'ai.library.noMatch' : 'ai.library.empty')" @retry="load">
        <div v-for="file in files" :key="file.id" class="entry" :class="{ chosen: selected.includes(file.id) }">
          <label class="select">
            <input type="checkbox" v-model="selected" :value="file.id" :disabled="removing" :aria-label="file.name" />
          </label>
          <span class="icon" :title="tr(file.source === 'upload' ? 'ai.library.uploads' : 'ai.library.deliveries')">
            <AppIcon :name="file.source === 'upload' ? 'upload' : 'file'" :size="17" />
          </span>
          <div class="info">
            <bdi :title="file.name">{{ file.name }}</bdi>
            <div class="meta">
              <span>{{ bytes(file.size_bytes) }}</span>
              <button v-if="file.conversation_id" type="button" class="conversation" :disabled="!canNavigate || removing"
                :title="file.conversation_title" @click="emit('open', file)">
                <AppIcon name="chat" :size="13" />
                <bdi>{{ file.conversation_title || tr('ai.library.open') }}</bdi>
              </button>
            </div>
          </div>
          <div class="dates">
            <span>{{ date(file.created_at) }}</span>
            <small v-if="file.expires_at">{{ tr('ai.private.until', { time: date(file.expires_at) }) }}</small>
          </div>
          <div class="actions">
            <a :href="aiLibraryApi.download(file.id)" :download="file.name" :title="tr('database.databasesView.download')" :aria-label="tr('ai.aiTurnContent.xiaZai', { label: file.name })">
              <AppIcon name="download" :size="17" />
            </a>
            <button type="button" :aria-label="tr('ai.aiChatView.delete') + ' ' + file.name" :title="tr('ai.aiChatView.delete')"
              :disabled="removing || busy" @click="remove([file.id])">
              <AppIcon name="trash" :size="17" />
            </button>
          </div>
        </div>
      </CollectionState>
      <p v-if="removalError" class="oc-state-error" role="alert">{{ removalError }}</p>
      <div class="footer">
        <label class="select">
          <input type="checkbox" :checked="!!selected.length && selected.length === files.length"
            :indeterminate="!!selected.length && selected.length < files.length"
            :aria-label="tr('ai.library.select')" :disabled="!files.length || removing" @change="toggleAll" />
          <span>{{ selected.length }} / {{ total }}</span>
        </label>
        <div v-if="pages > 1" class="pager">
          <button type="button" :aria-label="tr('audit.auditLogView.shangYiYe')" :disabled="loading || removing || page <= 1" @click="page--">
            <AppIcon name="chevronLeft" :size="16" />
          </button>
          {{ page }} / {{ pages }}
          <button type="button" :aria-label="tr('audit.auditLogView.xiaYiYe')" :disabled="loading || removing || page >= pages" @click="page++">
            <AppIcon class="next" name="chevronLeft" :size="16" />
          </button>
        </div>
        <div class="buttons">
          <el-button type="danger" link :disabled="busy || removing || !selected.length" :loading="removing" @click="remove(selected)">
            {{ tr('ai.aiChatView.delete') }}
          </el-button>
          <el-button type="primary" :disabled="!canAttach || removing || !selected.length || selected.length > 16"
            :title="selected.length > 16 ? tr('ai.library.countLimit') : undefined"
            @click="emit('attach', files.filter(file => selected.includes(file.id)))">
            {{ tr('ai.library.attach') }}
          </el-button>
        </div>
      </div>
    </div>
  </el-dialog>
</template>

<style scoped>
.library { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; color: var(--oc-text); font-size: 13px; }
.controls,.filters,.entry,.meta,.select,.actions,.footer,.pager,.buttons,.conversation { display: flex; align-items: center; }
.controls,.footer { justify-content: space-between; gap: 14px; }
.controls .el-input { max-width: 370px; }
.usage { display: grid; gap: 5px; font-size: 12px; white-space: nowrap; color: var(--oc-secondary); }
progress { width: 100%; min-width: 140px; appearance: none; height: 5px; border: none; border-radius: 6px; overflow: hidden; background: var(--oc-border); }
progress::-webkit-progress-bar { background: var(--oc-border); }
progress::-webkit-progress-value { background: var(--oc-primary); }
progress::-moz-progress-bar { background: var(--oc-primary); }
button:not(.el-button),a { font: inherit; color: var(--oc-secondary); background: transparent; padding: 0; border: 0; border-radius: 6px; cursor: pointer; }
button:not(.el-button):disabled { opacity: .5; cursor: default; }
.filters { gap: 4px; flex-wrap: wrap; }
.filters button { padding: 6px 12px; }
.filters button[aria-pressed=true] { background: var(--el-color-primary-light-9); color: var(--oc-primary); font-weight: 600; }
.results { overflow: auto; overscroll-behavior: contain; height: clamp(165px, 48dvh, 440px); border-block: 1px solid var(--oc-border); }
.entry { display: grid; grid-template-columns: auto auto minmax(0, 1fr) auto auto; gap: 12px; padding: 10px 4px; }
.entry + .entry { border-top: 1px solid var(--oc-border); }
.entry.chosen { background: var(--oc-hover); }
.select { gap: 10px; padding: 0 6px; min-height: 32px; cursor: pointer; color: var(--oc-secondary); }
.select input { width: 16px; height: 16px; margin: 0; accent-color: var(--oc-primary); }
.icon { display: grid; place-items: center; width: 34px; height: 34px; border-radius: 8px; background: var(--oc-hover); color: var(--oc-secondary); }
.info,.dates { display: grid; gap: 4px; min-width: 0; }
.info > bdi { font-weight: 600; }
bdi { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.meta,.conversation { min-width: 0; gap: 5px; }
.meta { gap: 14px; }
.meta,.dates { color: var(--oc-secondary); font-size: 12px; white-space: nowrap; }
.dates { justify-items: end; }
.dates small { font: inherit; color: var(--oc-muted); }
.conversation svg { flex-shrink: 0; }
.conversation:hover:enabled { color: var(--oc-primary); }
.actions button,.actions a,.pager button { display: grid; place-items: center; width: 34px; height: 34px; }
.actions a:hover,.filters button:hover:enabled,.pager button:hover:enabled { background: var(--oc-hover); color: var(--oc-primary); }
.actions button:hover:enabled { background: var(--oc-hover); color: var(--el-color-danger); }
.pager { gap: 4px; }
.next { transform: rotate(180deg); }
.buttons { margin-left: auto; }
@media (max-width: 660px) {
  .controls,.footer { flex-wrap: wrap; gap: 8px; }
  .controls .el-input,.usage { width: 100%; max-width: none; }
  .usage { display: flex; align-items: center; gap: 10px; }
  progress { min-width: 0; }
  .entry { grid-template-columns: auto minmax(0, 1fr) auto; gap: 6px; padding-inline: 0; }
  .icon { display: none; }
  .dates { grid-column: 2/-1; display: flex; flex-wrap: wrap; gap: 4px; white-space: normal; font-size: 11px; }
  .dates small::before { content: '· '; }
  .actions { grid-area: 1/3; }
  .actions button,.actions a { width: 36px; height: 40px; }
  .select { padding-inline: 4px; }
  .filters button { padding-inline: 8px; }
  .buttons { flex-wrap: wrap; row-gap: 6px; }
  .results { height: clamp(160px, 100dvh - 375px, 420px); }
}
</style>
