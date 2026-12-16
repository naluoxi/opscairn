<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { filesApi, maxFileSize, type FileCopyDirection, type FileTarget } from '@/apis/files'
import { hostApi } from '@/apis/hosts'
import { isAgentUpdating } from '@/utils/forms'
import { runFileCopyBatch } from '@/utils/fileCopyBatch'
import { personalSpaceApi } from '@/apis/personalSpace'
import { sshApi, type SSHConnection } from '@/apis/ssh'
import type { Host } from '@/apis/types'
import AppIcon from './AppIcon.vue'
import FileIconButton from './FileIconButton.vue'
import FilePathInput from './FilePathInput.vue'
import { useDirectoryHistory } from '@/composables/useDirectoryHistory'
import FormDialog from './FormDialog.vue'
import ResourceSelect from './ResourceSelect.vue'

const props = defineProps<{
  direction: FileCopyDirection
  source?: { path: string; name: string }
  sources?: { path: string; name: string }[]
  target?: FileTarget
  personalDirectory?: string
  destination?: { path: string; label?: string }
  unavailable?: boolean
}>()
const emit = defineEmits<{ close: []; copied: [] }>()
const toAsset = props.direction === 'space_to_asset'
const initialSource = props.source ?? props.sources?.[0]
const multiple = (props.sources?.length ?? 0) > 1
const pickSource = !initialSource
const browseAsset = !props.target
const listAsset = pickSource ? !toAsset : toAsset
const uploadFromSpace = toAsset && pickSource
const hosts = ref<Host[]>([])
const connections = ref<SSHConnection[]>([])
const hostId = ref('')
const channel = ref('')
const host = computed(() => hosts.value.find((item) => item.host_id === hostId.value))
const target = computed<FileTarget | undefined>(() => {
  if (props.target) return props.target
  if (!host.value || !channel.value) return undefined
  return channel.value === 'agent'
    ? { hostId: host.value.host_id, agentId: host.value.agent_id ?? undefined }
    : { hostId: host.value.host_id, connectionId: channel.value }
})
const directory = ref('')
const history = useDirectoryHistory()
const input = ref('')
const entries = ref<{ name: string; directory: boolean; size: string; symlink?: boolean }[]>([])
const selected = ref(initialSource)
const name = ref(initialSource?.name ?? '')
const attempted = ref(false)
const loadingHosts = ref(browseAsset)
const loadingConnections = ref(false)
const loading = ref(false)
const truncated = ref(false)
const choiceError = ref('')
const listError = ref('')
const error = ref('')
const collision = computed(() => !pickSource && entries.value.some((entry) => entry.name === name.value))
const validName = computed(() => (toAsset || !name.value.includes(':')) && name.value.trim() && !/[/\\\u0000-\u001f\u007f]/.test(name.value) &&
  name.value !== '.' && name.value !== '..' && new TextEncoder().encode(name.value).length <= 255)
const directoryReady = computed(() => directory.value && input.value === directory.value && !loading.value && !listError.value && !collision.value)
const ready = computed(() => !props.unavailable && target.value && selected.value &&
  (multiple ? !attempted.value : validName.value) &&
  (pickSource || !props.destination ? directoryReady.value : props.destination.path))
const controller = ref<AbortController>()
const lifetime = new AbortController()
let listing: AbortController | undefined

function join(parent: string, leaf: string) {
  return `${parent.replace(/\/$/, '')}/${leaf}`
}

function resetDirectory() {
  listing?.abort()
  directory.value = ''
  history.reset()
  input.value = ''
  entries.value = []
  loading.value = false
  listError.value = ''
  truncated.value = false
  if (pickSource) {
    selected.value = undefined
    name.value = ''
  }
}

async function load(path = listAsset ? '' : '/', historyIndex?: number, resetHistory = false) {
  const fileTarget = target.value
  if (!fileTarget || controller.value) return
  listing?.abort()
  const request = new AbortController()
  listing = request
  loading.value = true
  listError.value = ''
  error.value = ''
  if (pickSource) {
    selected.value = undefined
    name.value = ''
  }
  try {
    const result = listAsset
      ? await filesApi.list(fileTarget, path, request.signal)
      : await personalSpaceApi.list(path || '/', request.signal)
    if (request.signal.aborted) return
    directory.value = result.path
    input.value = result.path
    if (resetHistory) history.reset()
    history.commit(result.path, historyIndex)
    entries.value = result.entries
    truncated.value = 'truncated' in result && result.truncated === true
  } catch (cause) {
    if (!request.signal.aborted) {
      listError.value = isAgentUpdating(cause)
        ? tr('common.forms.agentUpdating')
        : tr('files.fileCopyDialog.cannotReadDirectoryQingJianChaHuoConnectionPermission')
    }
  } finally {
    if (!request.signal.aborted) loading.value = false
  }
}

watch(hostId, async (id, _, onCleanup) => {
  channel.value = ''
  connections.value = []
  choiceError.value = ''
  resetDirectory()
  const current = host.value
  loadingConnections.value = false
  if (!current) return
  let stale = false
  onCleanup(() => { stale = true })
  loadingConnections.value = current.can_ssh_terminal && current.ssh_count > 0
  if (loadingConnections.value) {
    try {
      const result = await sshApi.list(id)
      if (!stale) connections.value = result.connections
    } catch {
      if (!stale) choiceError.value = tr('files.fileCopyDialog.cannotReadSshConnection')
    } finally {
      if (!stale) loadingConnections.value = false
    }
  }
  if (stale) return
  const agent = current.agent_id && current.online && current.can_agent_terminal
  if (agent && connections.value.length === 0) channel.value = 'agent'
  if (!agent && connections.value.length === 1) channel.value = connections.value[0]!.id
})

watch(channel, () => {
  resetDirectory()
  if (target.value) void load()
})

onMounted(async () => {
  if (props.destination && !pickSource) return
  if (props.target) {
    await load()
    return
  }
  try {
    const visible = await hostApi.list(lifetime.signal)
    hosts.value = visible.filter((item) =>
      (item.agent_id && item.online && item.can_agent_terminal) ||
      (item.can_ssh_terminal && item.ssh_count > 0))
  } catch {
    if (!lifetime.signal.aborted) choiceError.value = tr('files.fileCopyDialog.cannotReadAssetList')
  } finally {
    loadingHosts.value = false
  }
})

onUnmounted(() => {
  lifetime.abort()
  listing?.abort()
  controller.value?.abort()
})

async function submit() {
  if (!ready.value || !target.value || !selected.value || controller.value) return
  const request = new AbortController()
  controller.value = request
  error.value = ''
  const destinationDirectory = props.destination?.path ?? (pickSource ? props.personalDirectory ?? '/' : directory.value)
  const queue = multiple && props.sources ? props.sources : [{ ...selected.value, name: name.value }]
  attempted.value = true
  const asset = { kind: 'asset' as const, target: { ...target.value }, path: '' }
  const personal = { kind: 'personal' as const, path: '' }
  try {
    const task = await runFileCopyBatch(toAsset ? personal : asset, { ...(toAsset ? asset : personal), path: destinationDirectory }, queue, request.signal, () => request.abort())
    emit('copied')
    if (!task.failed) emit('close')
    else error.value = task.state
  } finally {
    controller.value = undefined
  }
}

function selectDirectory() {
  const leaf = directory.value.split('/').pop()
  if (!leaf) return
  selected.value = { path: directory.value, name: leaf }
  name.value = leaf
  error.value = ''
}

function activate(entry: { name: string; directory: boolean }) {
  const path = join(directory.value, entry.name)
  if (entry.directory) {
    void load(path)
  } else {
    selected.value = { path, name: entry.name }
    name.value = entry.name
    error.value = ''
  }
}
</script>

<template>
  <FormDialog
    append-to-body
    :model-value="true"
    :title="uploadFromSpace ? tr('files.fileCopyDialog.congGeRenSpaceShangChuan') : toAsset ? tr('files.fileCopyDialog.copyDaoAsset') : tr('files.fileCopyDialog.copyDaoGeRenSpace')"
    :busy="!!controller"
    @update:model-value="emit('close')"
  >
    <el-form label-position="top" class="copy-form" @submit.prevent>
      <el-form-item v-if="multiple" :label="tr('files.fileCopyDialog.yuanFileXiang', { count: sources?.length })">
        <ul class="copy-entries copy-source-list">
          <li v-for="file in sources" :key="file.path">{{ file.name }}</li>
        </ul>
      </el-form-item>
      <el-form-item v-else-if="initialSource" :label="tr('files.fileCopyDialog.yuanFile')">
        <span class="copy-path">{{ initialSource.path }}</span>
      </el-form-item>
      <template v-if="browseAsset">
        <el-form-item :label="tr('files.fileCopyDialog.asset')">
          <ResourceSelect v-model="hostId" filterable :placeholder="tr('files.fileCopyDialog.chooseAsset')" :disabled="!!controller" :loading="loadingHosts" :aria-label="tr('files.fileCopyDialog.asset')">
            <el-option v-for="item in hosts" :key="item.host_id" :value="item.host_id" :label="item.name" />
          </ResourceSelect>
        </el-form-item>
        <el-form-item v-if="host" :label="tr('files.fileCopyDialog.connect')">
          <ResourceSelect v-model="channel" :placeholder="tr('files.fileCopyDialog.chooseConnection')" :disabled="!!controller || loadingConnections" :loading="loadingConnections" :aria-label="tr('files.fileCopyDialog.connect')">
            <el-option v-if="host.agent_id && host.online && host.can_agent_terminal" value="agent" label="Agent" />
            <el-option v-for="item in connections" :key="item.id" :value="item.id" :label="`SSH · ${item.name}`" />
          </ResourceSelect>
        </el-form-item>
        <div v-if="!loadingHosts && !hosts.length && !choiceError" class="copy-muted">{{ tr('files.fileCopyDialog.zanWuAvailableDeAgentHuoSshAsset') }}</div>
        <div v-if="choiceError" class="copy-error" role="alert">{{ choiceError }}</div>
      </template>
      <el-form-item v-if="target && (pickSource || !destination)" :label="pickSource ? tr('files.fileCopyDialog.yuanFileDirectory') : tr('files.fileCopyDialog.muBiaoDirectory')">
        <div class="copy-browser">
          <div class="copy-navigation file-navigation">
            <FileIconButton class="nav-back" :label="tr('files.fileCopyDialog.houTui')" icon="arrowLeft" :disabled="!history.previous.value || loading || !!controller" @click="load(history.previous.value!.path, history.previous.value!.index)" />
            <FileIconButton class="nav-forward" :label="tr('files.fileCopyDialog.qianJin')" icon="arrowRight" :disabled="!history.next.value || loading || !!controller" @click="load(history.next.value!.path, history.next.value!.index)" />
            <FileIconButton :label="tr('files.fileCopyDialog.shangJiDirectory')" icon="arrowUp" :disabled="!directory || directory === '/' || loading || !!controller" @click="load(directory.slice(0, directory.lastIndexOf('/')) || '/')" />
            <FilePathInput v-model="input" :disabled="loading || !!controller" @submit="load(input)" />
            <FileIconButton :label="tr('files.fileCopyDialog.refreshDirectory')" icon="refresh" :loading="loading" :disabled="!directory || !!controller" @click="load(directory, undefined, true)" />
          </div>
          <el-button
            v-if="pickSource && directory && directory !== '/'"
            :disabled="loading || !!controller"
            @click="selectDirectory"
          >{{ tr('files.fileCopyDialog.chooseCurrentFileJia') }}</el-button>
          <div v-if="truncated" class="copy-muted">{{ tr('files.fileCopyDialog.directoryListYiJieDuanKeJingQianWang') }}</div>
          <div v-loading="loading" class="copy-entries">
            <button
              v-for="entry in entries.filter((item) => !item.symlink && (item.directory || pickSource))"
              :key="entry.name"
              type="button"
              class="copy-entry"
              :class="{ selected: pickSource && selected?.path === join(directory, entry.name) }"
              :aria-pressed="pickSource && !entry.directory ? selected?.path === join(directory, entry.name) : undefined"
              :disabled="loading || !!controller || (!entry.directory && Number(entry.size) > maxFileSize)"
              :title="entry.name"
              @click="activate(entry)"
            >
              <AppIcon :name="entry.directory ? 'folder' : 'file'" :size="16" />
              <span>{{ entry.name }}</span>
            </button>
            <span v-if="listError" class="copy-error" role="alert">{{ listError }}</span>
            <span v-else-if="!loading && !entries.some((item) => !item.symlink && (item.directory || pickSource))" class="copy-muted">
              {{ pickSource ? tr('files.fileCopyDialog.directoryWeiKong') : tr('files.fileCopyDialog.wuZiDirectory') }}
            </span>
          </div>
        </div>
      </el-form-item>
      <el-form-item v-if="destination" :label="tr('files.fileCopyDialog.muBiaoDirectory')">
        <span v-if="destination.label" class="copy-target">{{ destination.label }}</span>
        <span class="copy-path">{{ destination.path }}</span>
      </el-form-item>
      <el-form-item v-else-if="pickSource" :label="tr('files.fileCopyDialog.muBiaoDirectory')">
        <span class="copy-path">{{ personalDirectory || '/' }}</span>
      </el-form-item>
      <el-form-item v-if="selected && !multiple" :label="tr('files.fileCopyDialog.muBiaoFileMing')">
        <el-input v-model="name" :aria-label="tr('files.fileCopyDialog.muBiaoFileMing')" :disabled="!!controller" @input="error = ''" @keydown.enter.prevent="submit" />
        <div v-if="collision" class="copy-error" role="alert">{{ tr('files.fileCopyDialog.tongMingFileHuoDirectoryYiEditFileMing') }}</div>
      </el-form-item>
      <div v-if="unavailable" class="copy-error" role="alert">{{ tr('files.fileCopyDialog.connectionYiDuanKaiQingReconnectHouAction') }}</div>
      <div v-if="error" class="copy-error" role="alert">{{ error }}</div>
    </el-form>
    <template #footer>
      <el-button v-if="controller" @click="controller.abort()">{{ tr('files.fileCopyDialog.cancelCopy') }}</el-button>
      <el-button v-else @click="emit('close')">{{ tr('files.fileCopyDialog.close') }}</el-button>
      <el-button type="primary" :disabled="!ready" :loading="!!controller" @click="submit">{{ uploadFromSpace ? tr('files.fileCopyDialog.upload') : tr('files.fileCopyDialog.copy') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.copy-target {
  width: 100%;
  color: var(--oc-secondary);
}

.copy-path {
  overflow-wrap: anywhere;
  font-family: var(--oc-mono);
}

.copy-browser {
  width: 100%;
  min-width: 0;
}

.copy-entries {
  max-height: 168px;
  min-height: 40px;
  overflow: auto;
  margin-top: 8px;
  padding: 4px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
}

.copy-source-list {
  width: 100%;
  margin: 0;
  padding: 4px 12px;
  list-style: none;
  overflow-wrap: anywhere;
}

.copy-entry {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 5px 8px;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-text);
  text-align: left;
  font: inherit;
  cursor: pointer;
}

.copy-entry svg {
  flex: none;
}

.copy-entry span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.copy-entry:hover,
.copy-entry:focus-visible,
.copy-entry.selected {
  background: var(--oc-selected);
}

.copy-entry:disabled {
  opacity: 0.6;
  cursor: default;
}

.copy-muted {
  color: var(--oc-muted);
}

.copy-entries > .copy-muted,
.copy-entries > .copy-error {
  display: block;
  padding: 0 8px;
}

.copy-error {
  color: var(--el-color-danger);
}

</style>
