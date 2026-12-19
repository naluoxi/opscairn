<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { filesApi, type FileEndpoint } from '@/apis/files'
import { personalSpaceApi } from '@/apis/personalSpace'
import type { AssetFileChoice, FileChoices } from '@/composables/useFileChoices'
import { formError } from '@/utils/forms'
import { useDirectoryHistory } from '@/composables/useDirectoryHistory'
import ResourceSelect from './ResourceSelect.vue'
import FilePathInput from './FilePathInput.vue'
import FileIconButton from './FileIconButton.vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ choices: FileChoices; source: FileEndpoint; busy: boolean }>()
const selectedID = ref(props.source.kind === 'asset' ? 'personal' : '')
const asset = ref<AssetFileChoice>()
const path = ref('')
const input = ref('')
const entries = ref<{ name: string; directory: boolean; symlink?: boolean }[]>([])
const loading = ref(false)
const error = ref('')
const truncated = ref(false)
const history = useDirectoryHistory()
let request: AbortController | undefined
const online = computed(() => selectedID.value === 'personal' || props.choices.choices.value.some(choice => choice.id === selectedID.value))
const directories = computed(() => entries.value.filter(entry => entry.directory || entry.symlink))
const destination = computed(() => {
  if (loading.value || error.value || !path.value || path.value !== input.value || !online.value) return undefined
  if (selectedID.value === 'personal') return { kind: 'personal' as const, path: path.value, label: tr('files.fileDestinationPicker.personalSpace') }
  if (!asset.value) return undefined
  return { kind: 'asset' as const, target: { ...asset.value.target }, path: path.value, label: asset.value.label }
})
async function load(directory = path.value, historyIndex?: number, resetHistory = false) {
  if (props.busy || !online.value || !selectedID.value) return
  request?.abort()
  const current = new AbortController()
  request = current
  loading.value = true
  error.value = ''
  try {
    const result = selectedID.value === 'personal'
      ? await personalSpaceApi.list(directory || '/', current.signal)
      : await filesApi.list(asset.value!.target, directory, current.signal)
    if (current.signal.aborted || request !== current) return
    entries.value = result.entries
    path.value = input.value = result.path
    if (resetHistory) history.reset()
    history.commit(result.path, historyIndex)
    truncated.value = 'truncated' in result && result.truncated === true
  } catch (cause) {
    if (!current.signal.aborted && request === current) error.value = formError(cause, tr('files.fileDestinationPicker.cannotReadMuBiaoDirectoryQingZhongShi'))
  } finally {
    if (request === current) loading.value = false
  }
}
function select(id: string) {
  if (props.busy || id === selectedID.value) return
  const choice = props.choices.choices.value.find(item => item.id === id)
  if (id !== 'personal' && !choice) return
  request?.abort()
  selectedID.value = id
  asset.value = choice
  path.value = input.value = ''
  entries.value = []
  history.reset()
  error.value = ''
  void load(id === 'personal' ? '/' : '')
}
function parent() {
  void load(path.value.replace(/\/+$/, '').replace(/\/[^/]*$/, '') || '/')
}
onMounted(() => { if (selectedID.value === 'personal') void load('/') })
onUnmounted(() => request?.abort())
defineExpose({ destination })
</script>

<template>
  <section class="destination-picker" :aria-label="tr('files.fileDestinationPicker.muBiaoDirectoryChoose')" :inert="busy">
    <div class="destination-location">
      <ResourceSelect :model-value="selectedID || undefined" filterable :aria-label="tr('files.fileDestinationPicker.muBiaoWeiZhi')" :placeholder="tr('files.fileDestinationPicker.chooseMuBiaoAssetConnection')" :disabled="busy" @update:model-value="select">
        <el-option v-if="source.kind === 'asset'" value="personal" :label="tr('files.fileDestinationPicker.personalSpace')" />
        <el-option v-if="asset && !online" :value="asset.id" :label="tr('files.fileDestinationPicker.unavailable', { label: asset.label })" disabled />
        <el-option v-for="choice in choices.choices.value" :key="choice.id" :value="choice.id" :label="choice.label" />
      </ResourceSelect>
      <FileIconButton :label="tr('files.fileDestinationPicker.againTanCeAssetConnection')" icon="scan" :loading="choices.loading.value" :disabled="busy" @click="choices.refresh" />
    </div>
    <p v-if="choices.loadError.value" role="alert">{{ tr('files.fileDestinationPicker.cannotReadAssetListQingAgainTanCe') }}</p>
    <div v-if="selectedID" class="file-navigation destination-path">
      <FileIconButton class="nav-back" :label="tr('files.fileDestinationPicker.houTui')" icon="arrowLeft" :disabled="!history.previous.value || busy || loading || !online" @click="load(history.previous.value!.path, history.previous.value!.index)" />
      <FileIconButton class="nav-forward" :label="tr('files.fileDestinationPicker.qianJin')" icon="arrowRight" :disabled="!history.next.value || busy || loading || !online" @click="load(history.next.value!.path, history.next.value!.index)" />
      <FileIconButton :label="tr('files.fileDestinationPicker.shangJiDirectory')" icon="arrowUp" :disabled="busy || loading || !path || path === '/' || !online" @click="parent" />
      <FilePathInput v-model="input" :disabled="busy || loading || !online" @submit="load(input)" />
      <FileIconButton :label="tr('files.fileDestinationPicker.refreshDirectory')" icon="refresh" :loading="loading" :disabled="busy || !online" @click="load(path, undefined, true)" />
    </div>
    <p v-if="selectedID && !online && !choices.loading.value && !choices.loadError.value" role="alert">{{ tr('files.fileDestinationPicker.muBiaoConnectionUnavailableQingAgainHuoTanCe') }}</p>
    <p v-else-if="loading" role="status">{{ tr('files.fileDestinationPicker.loading') }}</p>
    <div v-else-if="online && error" role="alert">
      <p>{{ error }}</p>
      <el-button :disabled="busy" @click="load(input)">{{ tr('files.fileDestinationPicker.retry') }}</el-button>
    </div>
    <template v-else-if="selectedID && path && online">
      <p v-if="truncated" role="status">{{ tr('files.fileDestinationPicker.jinXianShiQian10000DeLuJing') }}</p>
      <ul class="destination-directories">
        <li v-for="entry in directories" :key="entry.name">
          <button type="button" :disabled="busy" @click="load(`${path.replace(/\/$/, '')}/${entry.name}`)">
            <AppIcon name="folder" :size="16" />
            <span>{{ entry.name }}{{ entry.symlink ? ' ↗' : '' }}</span>
          </button>
        </li>
      </ul>
      <p v-if="!directories.length" role="status">{{ tr('files.fileDestinationPicker.wuZiDirectory') }}</p>
    </template>
  </section>
</template>

<style scoped>
.destination-location {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 10px;
}
.destination-path {
  margin-bottom: 10px;
}
.destination-location :deep(.oc-resource-select),
.destination-path :deep(.el-input) {
  min-width: 0;
  flex: 1;
}
.destination-picker p {
  color: var(--oc-secondary);
  overflow-wrap: anywhere;
}
.destination-directories {
  list-style: none;
  margin: 0;
  padding: 0;
}
.destination-directories button {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-height: 44px;
  padding: 8px;
  border: 0;
  border-bottom: 1px solid var(--oc-border);
  background: transparent;
  color: var(--oc-text);
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.destination-directories button:hover,
.destination-directories button:focus-visible {
  background: var(--oc-hover);
}
.destination-directories svg {
  flex-shrink: 0;
}
.destination-directories span {
  overflow-wrap: anywhere;
}
</style>
