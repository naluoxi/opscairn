<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { isAxiosError } from 'axios'
import { tr } from '@/i18n'
import {
  publicMonitorApi,
  type MonitorDevice,
  type MonitorSelection,
  type MonitorSettings,
} from '@/apis/publicMonitor'
import { formError } from '@/utils/forms'
import AppIcon from './AppIcon.vue'
import HostIcon from './HostIcon.vue'

const current = ref<MonitorSettings>()
const enabled = ref(false)
const selected = ref<MonitorSelection[]>([])
const devices = ['desktop', 'mobile'] as const
type WallpaperDraft = { action: 'keep' | 'replace' | 'remove'; preview: string; file?: File }
function emptyDraft(): WallpaperDraft {
  return { action: 'keep', preview: '' }
}
const drafts = reactive<Record<MonitorDevice, WallpaperDraft>>({
  desktop: emptyDraft(),
  mobile: emptyDraft(),
})
const busy = ref(false)
const error = ref('')
const conflict = ref(false)
const saved = ref(false)
let receipt: ReturnType<typeof setTimeout>
const drag = ref('')
let pointer: number | undefined
function imageURL(device: MonitorDevice) {
  const draft = drafts[device]
  const id = current.value?.wallpapers[device]
  return draft.preview || (draft.action === 'keep' && id ? publicMonitorApi.wallpaper(id, true) : '')
}
const dirty = computed(
  () =>
    current.value &&
    (enabled.value !== current.value.enabled ||
      devices.some((device) => drafts[device].action !== 'keep') ||
      JSON.stringify(selected.value) !== JSON.stringify(current.value.selected)),
)
const candidates = computed(() => new Map(current.value?.candidates.map((item) => [item.id, item])))
const remaining = computed(() => {
  const used = new Set(selected.value.map((item) => item.host_id))
  return current.value?.candidates.filter((item) => !used.has(item.id)) ?? []
})

function clearFile(device: MonitorDevice) {
  if (drafts[device].preview) URL.revokeObjectURL(drafts[device].preview)
  drafts[device] = emptyDraft()
}

function apply(settings: MonitorSettings) {
  current.value = settings
  enabled.value = settings.enabled
  selected.value = settings.selected.map((item) => ({ ...item }))
  devices.forEach(clearFile)
  conflict.value = false
}

async function reload() {
  busy.value = true
  error.value = ''
  try {
    apply(await publicMonitorApi.settings())
  } catch (cause) {
    error.value = formError(cause, tr('monitoring.public.loadSettings'))
  } finally {
    busy.value = false
  }
}

function chooseImage(device: MonitorDevice, event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  clearFile(device)
  drafts[device] = { action: 'replace', preview: URL.createObjectURL(file), file }
  input.value = ''
}

function removeImage(device: MonitorDevice) {
  clearFile(device)
  if (current.value?.wallpapers[device]) drafts[device].action = 'remove'
}

function add(event: Event) {
  const select = event.target as HTMLSelectElement
  const id = select.value
  const candidate = remaining.value.find((item) => item.id === id)
  if (candidate) selected.value.push({ host_id: id, name: candidate.name })
  select.value = ''
}

function move(id: string, at: number) {
  const from = selected.value.findIndex((item) => item.host_id === id)
  if (from < 0 || at < 0 || at >= selected.value.length || at === from) return
  const [item] = selected.value.splice(from, 1)
  selected.value.splice(at, 0, item)
}

async function moveWithKeyboard(event: KeyboardEvent, id: string, index: number) {
  const handle = event.currentTarget as HTMLButtonElement
  move(id, index)
  await nextTick()
  handle.focus({ preventScroll: true })
}

function startDrag(event: PointerEvent, id: string) {
  if (event.button !== 0 || !event.isPrimary || busy.value) return
  pointer = event.pointerId
  drag.value = id
  const list = (event.currentTarget as HTMLElement).closest('ol')
  list?.setPointerCapture(event.pointerId)
}

function dragOver(event: PointerEvent) {
  if (pointer !== event.pointerId || !drag.value) return
  const target = document
    .elementFromPoint(event.clientX, event.clientY)
    ?.closest<HTMLElement>('[data-monitor-selection]')
  if (target)
    move(
      drag.value,
      selected.value.findIndex((item) => item.host_id === target.dataset.monitorSelection),
    )
  const pane = (event.currentTarget as HTMLElement).closest('.settings-content')
  if (pane) {
    const bounds = pane.getBoundingClientRect()
    if (event.clientY < bounds.top + 36) pane.scrollBy(0, -18)
    if (event.clientY > bounds.bottom - 36) pane.scrollBy(0, 18)
  }
}

function endDrag() {
  drag.value = ''
  pointer = undefined
}

async function save() {
  if (!current.value || busy.value || !dirty.value || conflict.value) return
  const body = new FormData()
  body.append(
    'settings',
    JSON.stringify({
      enabled: enabled.value,
      version: current.value.version,
      selected: selected.value,
      wallpapers: { desktop: drafts.desktop.action, mobile: drafts.mobile.action },
    }),
  )
  for (const device of devices) {
    const file = drafts[device].file
    if (file) body.append(device, file)
  }
  busy.value = true
  error.value = ''
  saved.value = false
  clearTimeout(receipt)
  try {
    apply(await publicMonitorApi.save(body))
    saved.value = true
    receipt = setTimeout(() => {
      saved.value = false
    }, 1500)
  } catch (cause) {
    conflict.value = isAxiosError(cause) && cause.response?.status === 409
    error.value = formError(cause)
  } finally {
    busy.value = false
  }
}

onMounted(reload)
onBeforeUnmount(() => {
  devices.forEach(clearFile)
  clearTimeout(receipt)
})
</script>

<template>
  <form class="publication-form" :aria-busy="busy" @submit.prevent="save">
    <fieldset :disabled="busy || !current">
      <div class="publication-line">
        <label for="public-monitor-switch">{{ tr('monitoring.public.enable') }}</label>
        <el-switch id="public-monitor-switch" v-model="enabled" :disabled="busy || !current" />
        <a v-if="current?.enabled" href="/status" target="_blank" rel="noopener" class="open-board">
          {{ tr('monitoring.public.open') }}<AppIcon name="arrowRight" :size="14" />
        </a>
      </div>
      <div class="publication-wallpapers">
        <strong>{{ tr('monitoring.public.background') }}</strong>
        <div class="wallpaper-devices">
          <div v-for="device in devices" :key="device" class="publication-wallpaper" :data-device="device">
            <label class="wallpaper-picker">
              <span>{{
                tr(
                  device === 'desktop'
                    ? 'appearance.personalAppearanceSettings.desktop'
                    : 'appearance.personalAppearanceSettings.mobile',
                )
              }}</span>
              <span class="wallpaper-preview">
                <img v-if="imageURL(device)" :src="imageURL(device)" alt="" />
                <AppIcon v-else name="upload" />
              </span>
              <input
                type="file"
                accept="image/png,image/jpeg,image/webp"
                @change="chooseImage(device, $event)"
              />
            </label>
            <button v-if="imageURL(device)" type="button" class="clear-image" @click="removeImage(device)">
              {{ tr('monitoring.public.clear') }}
            </button>
          </div>
        </div>
      </div>
      <div class="selected-heading">
        <strong>{{ tr('monitoring.public.selected') }}</strong>
        <select :aria-label="tr('monitoring.public.add')" :disabled="!remaining.length" @change="add">
          <option value="">{{ tr('monitoring.public.add') }}</option>
          <option v-for="item in remaining" :key="item.id" :value="item.id">{{ item.name }}</option>
        </select>
      </div>
      <div v-if="selected.length" class="selection-labels" aria-hidden="true">
        <span>{{ tr('assets.hostsView.assetName') }}</span><span>{{ tr('monitoring.public.name') }}</span>
      </div>
      <ol
        class="monitor-selections"
        @pointermove="dragOver"
        @pointerup="endDrag"
        @pointercancel="endDrag"
        @lostpointercapture="endDrag"
      >
        <li
          v-for="(item, index) in selected"
          :key="item.host_id"
          :data-monitor-selection="item.host_id"
          :class="{ dragging: drag === item.host_id }"
        >
          <button
            type="button"
            class="drag-handle"
            :aria-label="tr('monitoring.public.reorder', { name: item.name })"
            :title="tr('monitoring.public.reorder', { name: item.name })"
            @pointerdown="startDrag($event, item.host_id)"
            @keydown.up.prevent="moveWithKeyboard($event, item.host_id, index - 1)"
            @keydown.down.prevent="moveWithKeyboard($event, item.host_id, index + 1)"
          >
            <span aria-hidden="true">⠿</span>
          </button>
          <HostIcon :icon-key="candidates.get(item.host_id)?.icon" />
          <div class="selection-name">
            <span>{{ candidates.get(item.host_id)?.name }}</span>
            <input v-model="item.name" :aria-label="tr('monitoring.public.name')" required maxlength="128" />
          </div>
          <button
            class="remove-selection"
            type="button"
            :aria-label="tr('appearance.appearanceImagePicker.yiChu', { label: item.name })"
            @click="selected.splice(index, 1)"
          >
            <AppIcon name="close" :size="15" />
          </button>
        </li>
      </ol>
      <p v-if="current && !selected.length" class="selection-empty">{{ tr('monitoring.public.noNodes') }}</p>
      <el-button
        type="primary"
        native-type="submit"
        class="oc-save-feedback"
        :loading="busy"
        :disabled="!dirty || busy || conflict"
        :aria-label="tr('appearance.watermarkSettings.save')"
      >
        <AppIcon v-if="saved && !dirty" name="check" :size="16" />
        <AppIcon v-else-if="error && dirty" name="close" :size="16" />
        <template v-else>{{ tr('appearance.watermarkSettings.save') }}</template>
      </el-button>
    </fieldset>
    <div v-if="error" role="alert" class="publication-error">
      {{ error }}
      <el-button link type="primary" :disabled="busy" @click="reload">{{
        tr('appearance.watermarkSettings.reload')
      }}</el-button>
    </div>
  </form>
</template>

<style scoped>
.publication-form {
  max-width: 700px;
  font-size: 14px;
}
.publication-form fieldset {
  min-width: 0;
  margin: 0;
  padding: 0;
  border: 0;
}
.publication-line,
.selected-heading,
.open-board {
  display: flex;
  align-items: center;
  gap: 12px;
}
.publication-line {
  flex-wrap: wrap;
}
.open-board {
  margin-left: auto;
  gap: 5px;
  color: var(--oc-primary);
  text-decoration: none;
  font-size: 13px;
}
.publication-wallpapers {
  margin-top: 14px;
  padding-block: 14px;
  border-block: 1px solid var(--oc-border);
}
.publication-form strong {
  font-size: 14px;
  font-weight: 600;
}
.wallpaper-devices {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
  max-width: 480px;
  margin-top: 8px;
}
.publication-wallpaper {
  position: relative;
  min-width: 0;
}
.wallpaper-picker {
  display: grid;
  gap: 6px;
  color: var(--oc-secondary);
  font-size: 13px;
  cursor: pointer;
}
.wallpaper-picker input {
  position: absolute;
  width: 1px;
  height: 1px;
  opacity: 0;
}
.wallpaper-preview {
  display: grid;
  place-items: center;
  width: 100%;
  height: 66px;
  overflow: hidden;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  background: var(--oc-hover);
}
.wallpaper-preview img {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: cover;
}
.wallpaper-picker:focus-within .wallpaper-preview {
  outline: 2px solid var(--oc-primary);
}
.clear-image {
  position: absolute;
  top: 0;
  right: 0;
  padding: 0 2px;
  border: 0;
  background: transparent;
  color: var(--oc-primary);
  font: inherit;
  font-size: 13px;
  cursor: pointer;
}
.selected-heading {
  justify-content: space-between;
  margin: 18px 0 9px;
}
.selected-heading select {
  width: fit-content;
  max-width: 55%;
  padding: 6px 9px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  background: var(--oc-surface);
  color: var(--oc-text);
  font: inherit;
  font-size: 13px;
}
.monitor-selections {
  margin: 0 0 16px;
  padding: 0;
  list-style: none;
}
.monitor-selections li {
  display: flex;
  align-items: center;
  gap: 10px;
  min-height: 46px;
  border-bottom: 1px solid var(--oc-border);
}
.monitor-selections li.dragging {
  background: var(--oc-selected);
}
.drag-handle,
.remove-selection {
  display: grid;
  place-items: center;
  flex: none;
  width: 32px;
  height: 36px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--oc-muted);
  cursor: pointer;
}
.drag-handle {
  touch-action: none;
  cursor: grab;
  font-size: 22px;
}
.drag-handle:active {
  cursor: grabbing;
}
.selection-name {
  display: grid;
  flex: 1;
  grid-template-columns: minmax(5em, 0.8fr) minmax(7em, 1fr);
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.selection-labels {
  display: grid;
  grid-template-columns: minmax(5em, 0.8fr) minmax(7em, 1fr);
  gap: 10px;
  padding: 0 42px 3px 86px;
  color: var(--oc-muted);
  font-size: 12px;
}
.selection-name span {
  overflow-wrap: anywhere;
  color: var(--oc-secondary);
  font-size: 13px;
}
.selection-name input {
  box-sizing: border-box;
  min-width: 0;
  width: 100%;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  padding: 6px 8px;
  color: var(--oc-text);
  background: var(--oc-surface);
  font: inherit;
}
.selection-empty {
  color: var(--oc-muted);
}
.publication-error {
  margin-top: 10px;
  color: var(--oc-danger);
}
@media (max-width: 600px) {
  .monitor-selections li {
    gap: 5px;
  }
  .monitor-selections .host-icon {
    --host-icon-size: 19px;
  }
  .selection-name {
    gap: 5px;
    grid-template-columns: minmax(0, 0.85fr) minmax(0, 1fr);
  }
  .drag-handle,
  .remove-selection {
    width: 25px;
  }
  .selection-labels {
    grid-template-columns: minmax(0, 0.85fr) minmax(0, 1fr);
    padding: 0 30px 3px 54px;
    gap: 5px;
  }
}
</style>
