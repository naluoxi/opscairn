<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { workspaceVolumes, type VolumeAction, type WorkspaceVolume } from '@/apis/aiWorkspace'
import { bytes } from '@/apis/monitoring'
import { locale, tr } from '@/i18n'
import { confirmDialog } from '@/utils/dialogs'
import { volumeError } from '@/utils/aiWorkspace'
import AIWorkspaceFiles from './AIWorkspaceFiles.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import AppIcon from './AppIcon.vue'

const router = useRouter()
const props = defineProps<{ chat?: string, disabled?: boolean, active?: boolean }>()
const emit = defineEmits<{ changed: [] }>()
const visible = ref(false)
const files = ref<WorkspaceVolume>()
const list = ref<WorkspaceVolume[]>([])
const selected = ref<string[]>([])
const search = ref('')
const days = ref(0)
const filter = ref('')
const loading = ref(false)
const busy = ref('')
const error = ref('')
const results = ref<string[]>([])
const pinning = ref('')
const feedback = ref<{ id: string, ok: boolean }>()
let feedbackTimer: ReturnType<typeof setTimeout> | undefined
const menuOpen = ref(false)
const pinLabel = (v: WorkspaceVolume) => tr(v.pinned ? 'settings.ws.unpin' : 'settings.ws.pin')
const progress = ref(0)
const states = ['running', 'stopped', 'pinned', 'idle', 'deleting'] as const
const state = (v: WorkspaceVolume) => v.deleting ? 'deleting' : v.running ? 'running' : 'stopped'
const date = (s: string) => new Date(s).toLocaleString(locale.value, { dateStyle: 'short', timeStyle: 'short' })
const name = (v: WorkspaceVolume) => v.title || '#' + v.conversation_id
const occupied = (items: WorkspaceVolume[]) => items.some(v => v.allocated == null) ? '—' :
  bytes(items.reduce((n, v) => n + (v.allocated ?? 0), 0))
const filtered = computed(() => list.value.filter(v => {
  if (filter.value === 'pinned' && !v.pinned) return false
  if (filter.value === 'idle' && (v.active || v.deleting)) return false
  if (filter.value && !['idle', 'pinned'].includes(filter.value) && filter.value !== state(v)) return false
  if (days.value && (v.active || Date.now() - Date.parse(v.last_used) < days.value * 86400000)) return false
  return [name(v), v.username, v.conversation_id].some(s => s.toLowerCase().includes(search.value.trim().toLowerCase()))
}))
const selectable = computed(() => filtered.value.filter(v => !v.deleting))
const selectedIDs = computed(() => new Set(selected.value))
const chosen = computed(() => selectable.value.filter(v => selectedIDs.value.has(v.instance)))
const removable = computed(() => chosen.value.filter(v => !v.pinned && !v.active && !v.deleting))
const releasable = computed(() => chosen.value.filter(v => v.running && !v.active && !v.deleting))
const pinnable = computed(() => chosen.value.filter(v => !v.pinned && !v.deleting))
watch([search, days, filter], () => { selected.value = [] })
let request: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
  clearTimeout(feedbackTimer)
  request?.abort()
})
function schedule() {
  clearTimeout(timer)
  if (disposed || (!visible.value && !props.chat)) return
  if (!visible.value && !props.active && !list.value.length && !error.value) return
  timer = setTimeout(() => {
    if (document.hidden || menuOpen.value || busy.value || files.value || selected.value.length || loading.value) schedule()
    else void load()
  }, props.active || visible.value ? 5000 : 30000)
}
async function load() {
  if (disposed || busy.value) return
  request?.abort()
  const current = new AbortController()
  request = current
  loading.value = true
  error.value = ''
  try {
    const data = await workspaceVolumes.list(props.chat, current.signal)
    if (current.signal.aborted) return
    list.value = Array.isArray(data) ? data : []
    selected.value = []
  } catch (cause) {
    if (!current.signal.aborted) error.value = volumeError(cause)
  } finally {
    if (!current.signal.aborted) {
      loading.value = false
      schedule()
    }
  }
}
onMounted(() => { if (props.chat) void load() })
watch(() => props.active, () => { if (props.chat && !files.value) void load() })
function show() {
  results.value = []
  selected.value = []
  files.value = undefined
  visible.value = true
  void load()
}
async function browse(v: WorkspaceVolume) {
  if (!v.running && !await confirmDialog(tr('settings.ws.wake'), tr('settings.ws.browse')).then(() => true, () => false)) return
  if (!disposed) files.value = v
}
function command(v: WorkspaceVolume, key: string) {
  if (key === 'chat') void router.push({ name: 'ai-chat', params: { conversationId: v.conversation_id } })
  if (key === 'release') void apply('release', [v])
  if (key === 'remove') void apply(v.pinned ? 'remove_pinned' : 'remove', [v])
}
async function apply(action: VolumeAction, targets: WorkspaceVolume[]) {
  if (!targets.length || busy.value || disposed) return
  const removing = action === 'remove' || action === 'remove_pinned'
  const label = tr(`settings.ws.${action === 'remove_pinned' ? 'remove' : action}`)
  if (!removing && action !== 'release' && targets.length === 1) pinning.value = targets[0]!.instance
  busy.value = label
  progress.value = 0
  results.value = []
  try {
    if (removing || targets.length > 1) {
      const message = tr(removing ? 'settings.ws.confirm' : 'settings.ws.batch', {
        count: targets.length, size: occupied(targets),
        name: name(targets[0]!),
      })
      if (!await confirmDialog(message, label, { tone: removing ? 'danger' : undefined, closeOnClickModal: false,
        confirmButtonText: label }).then(() => true, () => false)) return
      if (action === 'remove_pinned' && !await confirmDialog(tr('settings.ws.confirmPinned'), label,
        { tone: 'danger', closeOnClickModal: false, confirmButtonText: label }).then(() => true, () => false)) return
    }
    for (const v of targets) {
      if (disposed) break
      try {
        await workspaceVolumes.apply(v, action, !props.chat)
        progress.value++
      } catch (cause) {
        results.value.push(name(v) + ' · ' + volumeError(cause, true))
      }
    }
    if (!disposed) {
      if (targets.length > 1 || results.value.length) results.value.unshift(label + ' · ' + progress.value + ' / ' + targets.length)
      emit('changed')
    }
  } finally {
    busy.value = ''
    if (!disposed) await load()
    if (!disposed && pinning.value) {
      clearTimeout(feedbackTimer)
      feedback.value = { id: pinning.value, ok: progress.value === 1 }
      feedbackTimer = setTimeout(() => { feedback.value = undefined }, 1500)
    }
    pinning.value = ''
  }
}
</script>

<template>
  <button v-if="chat && list.length" class="shortcut" type="button" :title="tr('settings.ws.manage')" :aria-label="tr('settings.ws.manage')" @click="show">
    <AppIcon name="folder" :size="18" /><span>{{ tr('navigation.router.workspace') }}</span>
    <i v-if="list[0]?.running"></i>
  </button>
  <el-button v-else-if="!chat" link type="primary" :disabled="disabled" @click="show">{{ tr('settings.ws.manage') }}</el-button>
  <el-dialog v-if="visible" v-model="visible" append-to-body align-center class="oc-form-dialog" style="align-self:center"
    :title="tr('settings.ws.manage')" :width="chat ? 'min(590px, 94vw)' : 'min(1060px, 94vw)'"
    :close-on-click-modal="!busy" :close-on-press-escape="!busy" :show-close="!busy">
    <div class="manager" :class="{ single: chat }">
      <div v-if="!chat" class="summary">
        <span>{{ tr('settings.aiWorkspace.volumes') }} <b>{{ list.length }}</b></span>
        <span>{{ tr('settings.ws.running') }} <b>{{ list.filter(v => v.running).length }}</b></span>
        <span>{{ tr('settings.ws.pinned') }} <b>{{ list.filter(v => v.pinned).length }}</b></span>
        <span>{{ tr('settings.ws.used') }} <b>{{ occupied(list) }}</b></span>
        <el-button link type="primary" :loading="loading" :disabled="!!busy" @click="load">{{ tr('assets.agentEnrollment.refreshStatus') }}</el-button>
      </div>
      <div v-if="!chat" class="filters">
        <el-input v-model="search" clearable :placeholder="tr('settings.ws.search')" :aria-label="tr('settings.ws.search')">
          <template #prefix><AppIcon name="search" :size="16" /></template>
        </el-input>
        <select v-model="filter" :aria-label="tr('settings.ws.all')">
          <option value="">{{ tr('settings.ws.all') }}</option>
          <option v-for="k of states" :key="k" :value="k">{{ tr(`settings.ws.${k}`) }}</option>
        </select>
        <label>{{ tr('settings.ws.days') }} <el-input-number v-model="days" :min="0" :max="3650" :precision="0" :controls="false" /></label>
      </div>
      <div v-if="error" role="alert" class="oc-state-error">{{ error }}
        <el-button v-if="chat" link type="primary" :loading="loading" @click="load">{{ tr('assets.agentEnrollment.refreshStatus') }}</el-button>
      </div>
      <div class="items">
        <p v-if="!filtered.length && !loading && !error">{{ tr('settings.ws.empty') }}</p>
        <div v-if="!chat && filtered.length" class="columns">
          <input type="checkbox" :disabled="!!busy || !selectable.length" :aria-label="tr('ai.library.select')"
            :checked="!!chosen.length && chosen.length === selectable.length"
            :indeterminate="!!chosen.length && chosen.length < selectable.length"
            @change="selected = chosen.length === selectable.length ? [] : selectable.map(v => v.instance)" />
          <span>{{ tr('ai.aiChatView.conversations') }}</span>
          <span>{{ tr('ai.toolPresentation.status') }}</span>
          <span>{{ tr('monitoring.workspaceStatus.ciPan') }}</span>
          <span>{{ tr('settings.ws.last') }}</span>
          <span>{{ tr('audit.auditLogView.actions') }}</span>
        </div>
        <div v-for="v in filtered" :key="v.instance" class="volume" :class="{ chosen: selectedIDs.has(v.instance) }">
          <input v-if="!chat" type="checkbox" v-model="selected" :value="v.instance" :aria-label="name(v)" :disabled="!!busy || v.deleting" />
          <div class="identity">
            <strong :title="name(v)">{{ name(v) }}</strong>
            <small>{{ v.username }}</small>
          </div>
          <div class="state">
            <span :class="state(v)">{{ tr(`settings.ws.${state(v)}`) }}</span>
            <small v-if="v.active">{{ tr('settings.aiWorkspace.tasks') }} {{ v.active }}</small>
          </div>
          <div class="usage">
            {{ bytes(v.allocated) }} <span>/ {{ v.gib }} GiB</span>
            <small v-if="v.allocated != null">{{ tr(v.sparse ? 'settings.ws.sparse' : 'settings.ws.full') }}</small>
          </div>
          <div class="dates">
            <span>{{ tr('settings.ws.last') }} </span>{{ date(v.last_used) }}
            <small v-if="v.pinned">{{ tr('settings.ws.pinned') }}</small>
            <small v-else-if="v.expires">{{ tr('settings.ws.expiry') }} {{ date(v.expires) }}</small>
          </div>
          <div v-if="!v.deleting" class="actions">
            <button v-if="v.owned" class="icon" type="button" :title="tr('settings.ws.browse')" :aria-label="tr('settings.ws.browse')"
              :disabled="!!busy || !!error" @click="browse(v)"><AppIcon name="folder" :size="17" /></button>
            <button class="icon" type="button" :disabled="!!busy || !!error" :aria-pressed="v.pinned"
              :title="pinLabel(v)" :aria-label="pinLabel(v)" @click="apply(v.pinned ? 'unpin' : 'pin', [v])">
              <span v-if="pinning === v.instance" class="spinner" />
              <AppIcon v-else-if="feedback?.id === v.instance" :name="feedback.ok ? 'check' : 'close'"
                :style="{color: feedback.ok ? 'var(--oc-success)' : 'var(--oc-danger)'}" :size="17" />
              <svg v-else width="17" height="17" viewBox="0 0 24 24" :fill="v.pinned ? 'currentColor' : 'none'"
                stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="m14 3 7 7-2 1-4 4-1 5L4 10l5-1 4-4zM9 15l-6 6" />
              </svg>
            </button>
            <AppDropdown :disabled="!!busy || !!error" @command="command(v, $event)" @visible-change="menuOpen = $event">
              <template #trigger="{ trigger }">
                <button v-bind="trigger" type="button" class="icon" :aria-label="tr('docker.dockerView.gengDuoAction2')"
                  :title="tr('docker.dockerView.gengDuoAction2')" :disabled="!!busy || !!error"><AppIcon name="more" /></button>
              </template>
              <AppDropdownItem v-if="v.owned && !chat" command="chat"><AppIcon name="chat" :size="16" />{{ tr('ai.library.open') }}</AppDropdownItem>
              <AppDropdownItem command="release" :disabled="!!v.active || !v.running">
                <AppIcon name="disconnect" :size="16" />{{ tr('settings.ws.release') }}
              </AppDropdownItem>
              <AppDropdownItem command="remove" divided class="oc-action-danger volume-remove" :disabled="!!v.active">
                <AppIcon name="trash" :size="16" />{{ tr('settings.ws.remove') }}
              </AppDropdownItem>
            </AppDropdown>
          </div>
        </div>
      </div>
      <div v-if="!chat && chosen.length" class="batch">
        <span>{{ chosen.length }} / {{ filtered.length }}</span>
        <el-button link :disabled="!pinnable.length || !!busy || !!error" @click="apply('pin', pinnable)">{{ tr('settings.ws.pin') }} ({{ pinnable.length }})</el-button>
        <el-button link :disabled="!releasable.length || !!busy || !!error" @click="apply('release', releasable)">{{ tr('settings.ws.release') }} ({{ releasable.length }})</el-button>
        <el-button link type="danger" :disabled="!removable.length || !!busy || !!error" @click="apply('remove', removable)">{{ tr('settings.ws.remove') }} ({{ removable.length }}) · {{ occupied(removable) }}</el-button>
      </div>
      <div v-if="(busy && !pinning) || results.length" class="results" role="status">
        <span v-if="busy">{{ busy }} … {{ progress }}</span>
        <div v-for="(line,i) in results" :key="i" :class="{ 'oc-state-error': i }">{{ line }}</div>
      </div>
    </div>
    <AIWorkspaceFiles v-if="files" :volume="files" @close="files = undefined; load()" />
  </el-dialog>
</template>

<style scoped>
.shortcut { display: inline-flex; align-items: center; gap: 6px; background: none; border: 0; color: var(--oc-secondary); cursor: pointer; padding: 8px; margin-inline-start: auto; white-space: nowrap; font: inherit; font-size: 13px; }
.shortcut:hover { color: var(--oc-primary); }
.shortcut i { background: var(--oc-success); border-radius: 50%; width: 6px; height: 6px; }
.manager { display: grid; grid-template-columns: minmax(0,1fr); gap: 14px; font-size: 13px; color: var(--oc-text); max-height: 74dvh; overflow: auto; }
.summary, .filters, .batch, .actions, label { display: flex; gap: 10px 16px; align-items: center; flex-wrap: wrap; }
.summary, small, .results { color: var(--oc-secondary); }
.summary b { color: var(--oc-text); font-weight: 600; }
.summary .el-button { margin-inline-start: auto; }
.filters .el-input { width: min(100%, 300px); }
.filters .el-input-number { width: 76px; }
select { color: var(--oc-text); border: 1px solid var(--oc-border); border-radius: var(--oc-radius-control); padding: 6px 10px; background: var(--oc-bg); font: inherit; }
.items { max-height: 46dvh; overflow: auto; overscroll-behavior: contain; }
.volume, .columns { display: grid; grid-template-columns: 18px minmax(0, 1.5fr) minmax(92px, .75fr) minmax(122px, 1fr) minmax(175px, 1.25fr) 112px; gap: 14px; align-items: center; padding: 13px 10px; }
.columns { position: sticky; top: 0; z-index: 1; padding-block: 9px; border-radius: var(--oc-radius-control); background: var(--oc-bg); font-size: 12px; color: var(--oc-secondary); }
.columns span:last-child { text-align: end; padding-inline-end: 8px; }
.volume + .volume { border-top: 1px solid var(--oc-border); }
.volume.chosen { background: var(--oc-selected); }
.identity strong { display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 14px; font-weight: 550; }
small { display: block; margin-top: 4px; font-size: 12px; overflow-wrap: anywhere; }
.usage, .dates { font-variant-numeric: tabular-nums; }
.usage span { color: var(--oc-secondary); }
.dates > span { display: none; }
.state > span { display: inline-flex; gap: 7px; align-items: center; }
.state > span::before { content: ""; width: 6px; height: 6px; flex: none; border-radius: 50%; background: var(--oc-muted, var(--oc-secondary)); }
.state .running::before { background: var(--oc-success); }
.state .deleting::before { background: var(--oc-warning); }
.actions { flex-wrap: nowrap; justify-content: flex-end; gap: 4px; }
.icon { padding: 0; display: inline-grid; place-items: center; width: 32px; height: 32px; border: 0; border-radius: var(--oc-radius-control); background: transparent; color: var(--oc-secondary); cursor: pointer; }
.icon:enabled:is(:hover,:focus-visible,[aria-expanded=true]) { background: var(--oc-hover); color: var(--oc-text); }
.volume-remove.oc-action-danger:enabled { color: var(--oc-danger-ink); }
.icon[aria-pressed=true] { color: var(--oc-primary); }
.icon:disabled { opacity: .55; cursor: default; }
.spinner { border: 2px solid currentColor; border-right-color: transparent; width: 14px; height: 14px; border-radius: 50%; animation: spin .75s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.batch { gap: 8px 12px; border-top: 1px solid var(--oc-border); padding-block-start: 12px; }
.batch .el-button { margin: 0; font-size: 13px; }
input { margin: 0; width: 15px; height: 15px; accent-color: var(--oc-primary); }
.results { max-height: 100px; overflow: auto; overflow-wrap: anywhere; }
.single .volume { grid-template-columns: minmax(0,1fr) auto; padding: 0; gap: 16px; }
.single .identity { grid-column: 1; }
.single .actions { grid-column: 2; grid-row: 1; }
.single .state { grid-column: 1 / -1; }
.single .dates > span { display: inline; }
@media (max-width: 880px) {
  .shortcut span, .columns span:not(:nth-child(2)) { display: none; }
  .volume, .columns { grid-template-columns: 18px minmax(0,1fr) auto; gap: 9px; padding: 10px 4px; }
  .manager:not(.single) .volume > div { grid-column: 2 / -1; }
  .manager:not(.single) .volume .identity { grid-column: 2; }
  .manager:not(.single) .volume .actions { grid-column: 3; grid-row: 1; }
  .icon { width: 36px; height: 38px; }
  .actions { gap: 0; }
  .dates > span { display: inline; }
  .usage small { display: inline; margin-inline-start: 8px; }
  .items { max-height: 42dvh; }
  .single .usage, .single .dates { grid-column: 1 / -1; }
}
</style>
