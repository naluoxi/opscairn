<script setup lang="ts">
import { useReveal } from '@/directives/reveal'
import { locale, tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import type { TableInstance } from 'element-plus'
import { personalSpaceApi, type PersonalSpaceEntry, type PersonalSpaceStatus } from '@/apis/personalSpace'
import { bytes } from '@/apis/monitoring'
import { confirmDialog, promptDialog, useAlertDialog } from '@/utils/dialogs'
import { formError, hasFormErrorDetail } from '@/utils/forms'
import AppIcon from './AppIcon.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import FileIconButton from './FileIconButton.vue'
import FilePathInput from './FilePathInput.vue'
import FileClipboardActions from './FileClipboardActions.vue'
import { clipboardChange } from '@/stores/fileClipboard'
import { sameFileEndpoint } from '@/utils/fileCopySelection'
import CollectionState from './CollectionState.vue'
import FileCopyDialog from './FileCopyDialog.vue'
import { deleteFiles } from '@/utils/deleteFiles'
import { updateUploadProgress, useFileTransferProgress, type FileUploadProgress } from '@/composables/useFileTransferProgress'
import { maxFileSize } from '@/apis/files'
import { useDirectoryHistory } from '@/composables/useDirectoryHistory'

const props = defineProps<{ selectionEnabled?: boolean; initialPath?: string }>()
const emit = defineEmits<{ status: [status: PersonalSpaceStatus] }>()
const split = computed(() => props.selectionEnabled === true)
const copySource = ref<{ path: string; name: string }>()
const copyFromAsset = ref(false)
const status = ref<PersonalSpaceStatus>()
const statusLoading = ref(false)
const statusError = ref('')
const currentPath = ref(props.initialPath ?? '/')
const inputPath = ref(props.initialPath ?? '/')
const entries = ref<PersonalSpaceEntry[]>([])
const history = useDirectoryHistory()
const loading = ref(true)
const changingDirectory = ref(false)
const { vReveal, fadeOut, cancelFade } = useReveal()
const loadError = ref('')
const alertDialog = useAlertDialog()
const operationBusy = ref(false)
const personalTable = ref<TableInstance>()
const selection = ref<PersonalSpaceEntry[]>([])
const picker = ref<HTMLInputElement>()
const controller = ref<AbortController>()
const transfer = ref<FileUploadProgress>()
const parentEntry: PersonalSpaceEntry = { name: '..', directory: true, size: '0', modified: '' }
const tableEntries = computed(() => {
  const sorted = [...entries.value].sort((a, b) => Number(b.directory) - Number(a.directory) || a.name.localeCompare(b.name))
  return currentPath.value === '/' ? sorted : [parentEntry, ...sorted]
})
watch(currentPath, () => personalTable.value?.setScrollTop(0), { flush: 'post' })
const blocked = computed(() => statusLoading.value || loading.value || !!loadError.value || !!statusError.value || !!controller.value || operationBusy.value || !status.value?.enabled)
let listing: AbortController | undefined
let statusRequest: AbortController | undefined
let disposed = false
useFileTransferProgress(transfer, controller)
function selectable(entry: PersonalSpaceEntry) {
  return entry.name !== '..'
}
function fileRowClass({ row }: { row: PersonalSpaceEntry }) {
  return row.name === '..' ? 'file-parent-row' : ''
}
function join(path: string, name: string) {
  return `${path.replace(/\/$/, '')}/${name}`
}

function validName(value: string) {
  return value.trim() !== '' && value !== '.' && value !== '..'
    && !/[\\/\u0000-\u001f\u007f]/.test(value) && new TextEncoder().encode(value).length <= 255
    || tr('files.personalFilePane.enterDanGeNameBuNengZhiZiFu')
}

async function load(path = currentPath.value, historyIndex?: number, resetHistory = false) {
  if (!status.value?.enabled) return
  personalTable.value?.clearSelection()
  listing?.abort()
  cancelFade()
  const request = new AbortController()
  listing = request
  const target = path.startsWith('/') ? path : `/${path}`
  changingDirectory.value = target !== currentPath.value
  loading.value = true
  loadError.value = ''
  try {
    const result = await personalSpaceApi.list(target, request.signal)
    if (disposed || request !== listing) return
    const directory = result.path.startsWith('/') ? result.path : `/${result.path}`
    if (directory !== currentPath.value && !await fadeOut()) return
    entries.value = result.entries
    currentPath.value = directory
    inputPath.value = currentPath.value
    if (resetHistory) history.reset()
    history.commit(currentPath.value, historyIndex)
  } catch (error) {
    if (!request.signal.aborted && request === listing) loadError.value = formError(error, tr('files.personalFilePane.directoryLoadFailed'))
  } finally {
    if (request === listing) loading.value = changingDirectory.value = false
  }
}

async function refreshStatus() {
  statusRequest?.abort()
  const request = new AbortController()
  statusRequest = request
  statusLoading.value = true
  statusError.value = ''
  try {
    const result = await personalSpaceApi.status(undefined, request.signal)
    if (!disposed && statusRequest === request) {
      status.value = result
      emit('status', result)
    }
  } catch (error) {
    if (!request.signal.aborted && statusRequest === request) statusError.value = formError(error, tr('files.personalFilePane.geRenSpaceLoadFailed'))
  } finally {
    if (statusRequest === request) statusLoading.value = false
  }
}

async function refresh(resetHistory = false) {
  await refreshStatus()
  if (!statusError.value && !disposed && status.value?.enabled) await load(currentPath.value, undefined, resetHistory)
  else loading.value = false
}

function parent() {
  void load(currentPath.value.replace(/\/+$/, '').replace(/\/[^/]*$/, '') || '/')
}

async function mkdir() {
  if (blocked.value) return
  const directory = currentPath.value
  let name: string
  try {
    name = (await promptDialog(tr('files.personalFilePane.zaiZhongXinJianDirectory', { directory }), tr('files.personalFilePane.xinJianDirectory'), {
      confirmButtonText: tr('files.personalFilePane.chuangJian'),
      inputValidator: validName,
    })).value
  } catch {
    return
  }
  if (disposed || blocked.value || directory !== currentPath.value) return
  operationBusy.value = true
  try {
    await personalSpaceApi.mkdir(join(directory, name))
  } catch (cause) {
    void alertDialog(formError(cause, tr('files.personalFilePane.chuangJianResultWeiConfirmQingDirectoryHeShi')), tr('files.personalFilePane.chuangJianDirectory', { name }))
  } finally {
    operationBusy.value = false
    if (!disposed) await refresh()
  }
}

async function remove(entry?: PersonalSpaceEntry) {
  if (blocked.value) return
  const endpoint = { kind: 'personal' as const, path: currentPath.value }
  const queue = (entry ? [entry] : [...selection.value]).map(({ name, directory }) => ({ name, directory, path: join(currentPath.value, name) }))
  if (!queue.length) return
  operationBusy.value = true
  let attempted = false
  try {
    attempted = await deleteFiles(endpoint, queue)
  } finally {
    operationBusy.value = false
    if (attempted && !disposed) await refresh()
  }
}

function download(entry: PersonalSpaceEntry) {
  if (blocked.value) return
  const anchor = document.createElement('a')
  anchor.href = personalSpaceApi.downloadURL(join(currentPath.value, entry.name))
  anchor.download = entry.name
  anchor.target = '_blank'
  anchor.rel = 'noopener'
  anchor.click()
}

async function upload(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || blocked.value) return
  if (entries.value.some((entry) => entry.name === file.name && entry.directory)) {
    void alertDialog(tr('files.personalFilePane.yuXianYouDirectoryTongMingGaiFileMing'), tr('files.personalFilePane.shangChuan', { name: file.name }))
    return
  }
  const destination = join(currentPath.value, file.name)
  const request = new AbortController()
  controller.value = request
  transfer.value = { name: file.name, loaded: 0, total: file.size, state: tr('files.personalFilePane.shangChuanZhong'), phase: 'transferring' }
  const send = (overwrite: boolean) => personalSpaceApi.upload(destination, file, overwrite, request.signal, (loaded) => {
    if (!transfer.value) return
    transfer.value.loaded = loaded
    updateUploadProgress(transfer.value, loaded >= file.size ? 'saving' : 'transferring',
      loaded >= file.size ? tr('files.personalFilePane.dengDaiSave') : tr('files.personalFilePane.shangChuanZhong'))
  })
  try {
    try {
      await send(false)
    } catch (error) {
      const response = (error as { response?: { status?: number; data?: { code?: string } } }).response
      if (response?.status !== 409 || response.data?.code !== 'exists') throw error
      updateUploadProgress(transfer.value, 'transferring', tr('files.personalFilePane.dengDaiFuGaiConfirm'))
      const confirmed = await confirmDialog(tr('files.personalFilePane.geRenSpace', { destination }), tr('files.personalFilePane.fuGaiTongMingFile'), {
        confirmButtonText: tr('files.personalFilePane.fuGai'), cancelButtonText: tr('files.personalFilePane.cancel'), type: 'warning', tone: 'danger', closeOnClickModal: false,
      }).then(() => true, () => false)
      if (!confirmed || disposed || request.signal.aborted) {
        updateUploadProgress(transfer.value, 'cancelled', tr('files.personalFilePane.notOverwritten'))
        return
      }
      transfer.value.loaded = 0
      updateUploadProgress(transfer.value, 'transferring', tr('files.personalFilePane.shangChuanZhong'))
      await send(true)
    }
    transfer.value.loaded = file.size
    updateUploadProgress(transfer.value, 'completed', tr('files.personalFilePane.shangChuanWanCheng'))
  } catch (error) {
    if (transfer.value) {
      const fallback = tr('files.personalFilePane.shangChuanResultWeiConfirmQingRefreshHeShi')
      const response = (error as { response?: { status: number; data?: { code?: string } } }).response
      const confirmedFailure = response?.data?.code === 'no_space' ||
        (response && response.status >= 400 && response.status < 500 && response.status !== 408 && hasFormErrorDetail(error))
      updateUploadProgress(transfer.value, !request.signal.aborted && confirmedFailure ? 'error' : 'unconfirmed',
        request.signal.aborted ? tr('files.personalFilePane.yiCancelQingRefreshHeShi') : formError(error, fallback))
    }
  } finally {
    controller.value = undefined
    if (!disposed) await refresh()
  }
}

function modified(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString(locale.value)
}


function beforeUnload(event: BeforeUnloadEvent) {
  if (controller.value || operationBusy.value) {
    event.preventDefault()
    event.returnValue = ''
  }
}
async function requestClose() {
  if (copySource.value || copyFromAsset.value || operationBusy.value) return false
  if (!controller.value) return true
  const leave = await confirmDialog(tr('files.personalFilePane.chuanShuNotYetWanChengConfirmLiKai'), tr('files.personalFilePane.zhongDuanChuanShu'), {
    confirmButtonText: tr('files.personalFilePane.zhongDuanBingLiKai'), cancelButtonText: tr('files.personalFilePane.jiXuChuanShu'), type: 'warning', tone: 'danger',
  }).then(() => true, () => false)
  if (leave) controller.value?.abort()
  return leave
}

watch(clipboardChange, change => {
  if (!change || loading.value || operationBusy.value || controller.value || inputPath.value !== currentPath.value) return
  const endpoint = { kind: 'personal' as const, path: currentPath.value }
  if ([change.source, change.destination].some(item => sameFileEndpoint(item, endpoint) && item.path === currentPath.value)) void load()
})
let initialLoad: Promise<void>
defineExpose({
  whenReady: () => initialLoad,
  currentDirectory: currentPath,
  destination: computed(() => !blocked.value && inputPath.value === currentPath.value ? { kind: 'personal' as const, path: currentPath.value } : undefined),
  selectedFiles: computed(() => selection.value.map(({ name, directory }) => ({ name, directory, path: join(currentPath.value, name) }))),
  requestClose,
  refreshDirectory: refresh,
})
onMounted(() => {
  initialLoad = refresh()
  window.addEventListener('beforeunload', beforeUnload)
})
onUnmounted(() => {
  window.removeEventListener('beforeunload', beforeUnload)
  disposed = true
  listing?.abort()
  statusRequest?.abort()
  controller.value?.abort()
})
</script>

<template>
  <div class="personal-file-pane" :class="{ 'split-pane': split }">
    <section class="oc-collection" :aria-label="tr('files.personalFilePane.geRenSpaceFile')">
      <div v-if="status?.enabled" class="space-toolbar file-toolbar">
        <form class="space-path file-navigation" @submit.prevent="load(inputPath)">
          <FileIconButton class="nav-back" :label="tr('files.personalFilePane.houTui')" icon="arrowLeft" :disabled="!history.previous.value || !!controller || operationBusy || loading" @click="load(history.previous.value!.path, history.previous.value!.index)" />
          <FileIconButton class="nav-forward" :label="tr('files.personalFilePane.qianJin')" icon="arrowRight" :disabled="!history.next.value || !!controller || operationBusy || loading" @click="load(history.next.value!.path, history.next.value!.index)" />
          <FileIconButton :label="tr('files.personalFilePane.shangJiDirectory')" icon="arrowUp" :disabled="currentPath === '/' || !!controller || operationBusy || loading" @click="parent" />
          <FilePathInput v-model="inputPath" :disabled="!!controller || operationBusy || loading" @submit="load(inputPath)" />
          <FileIconButton :label="tr('files.personalFilePane.refreshDirectory')" icon="refresh" :loading="statusLoading || loading" :disabled="!!controller || operationBusy" @click="refresh(true)" />
        </form>
        <div class="space-actions">
          <AppDropdown v-if="!split" align="start" :disabled="blocked">
            <template #trigger="{ trigger }">
              <FileIconButton v-bind="trigger" :label="tr('files.personalFilePane.shangChuanHuoCongAssetCopy')" icon="upload" :tooltip="false" :disabled="blocked" />
            </template>
            <AppDropdownItem @click="picker?.click()">{{ tr('files.personalFilePane.shangChuanBenJiFile') }}</AppDropdownItem>
            <AppDropdownItem @click="copyFromAsset = true">{{ tr('files.personalFilePane.congAssetCopy') }}</AppDropdownItem>
          </AppDropdown>
          <FileIconButton v-else :label="tr('files.personalFilePane.shangChuanFile')" icon="upload" :disabled="blocked" @click="picker?.click()" />
          <FileIconButton :label="tr('files.personalFilePane.xinJianDirectory')" icon="folderPlus" :disabled="blocked" @click="mkdir" />
        </div>
        <FileClipboardActions :endpoint="!blocked && inputPath === currentPath ? { kind: 'personal', path: currentPath } : undefined" :files="selection.map(file => ({ name: file.name, directory: file.directory, path: join(currentPath, file.name) }))" />
        <div v-if="selection.length" class="file-selection" role="status">
          <span>{{ tr('files.personalFilePane.selectedXiang', { count: selection.length }) }}</span>
          <FileIconButton :label="tr('files.personalFilePane.deleteSuoXuan')" icon="trash" type="danger" text :disabled="blocked" @click="remove()" />
        </div>
        <input ref="picker" type="file" class="file-picker" :aria-label="tr('files.personalFilePane.chooseShangChuanFile')" @change="upload" />
      </div>
      <CollectionState
        v-reveal:content.change="{ key: currentPath }"
        class="space-list"
        :loading="(loading && !changingDirectory) || statusLoading"
        :inert="changingDirectory"
        :error="statusError || loadError"
        :count="tableEntries.length"
        :unavailable="status && !status.enabled ? tr('files.personalFilePane.geRenSpaceWeiEnable') : ''"
        :empty-text="tr('files.personalFilePane.directoryWeiKong')"
        @retry="statusError ? refresh() : load()"
      >
        <el-table
          v-responsive-table
          ref="personalTable"
          v-loading="loading && !changingDirectory"
          :data="tableEntries"
          :row-class-name="fileRowClass"
          class="file-manager-table"
          :class="{ 'split-file-table': split }"
          :data-file-selection="true"
          :empty-text="tr('files.personalFilePane.directoryWeiKong')"
          @selection-change="selection = $event"
        >
          <el-table-column type="selection" width="40" :selectable="selectable" />
          <el-table-column class-name="oc-mobile-primary" :label="tr('files.personalFilePane.name')" :min-width="split ? 120 : 240" show-overflow-tooltip>
            <template #default="{ row }">
              <div class="space-entry">
                <button
                  v-if="row.directory"
                  class="directory-link"
                  :title="row.name === '..' ? tr('files.personalFilePane.returnShangYiJi') : row.name"
                  :aria-label="row.name === '..' ? tr('files.personalFilePane.returnShangYiJi') : undefined"
                  :disabled="blocked"
                  @click="row.name === '..' ? parent() : load(join(currentPath, row.name))"
                >
                  <AppIcon name="folder" :size="16" />
                  <span>{{ row.name }}</span>
                </button>
                <template v-else>
                  <AppIcon name="file" :size="16" />
                  <span :title="row.name">{{ row.name }}</span>
                </template>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="tr('files.personalFilePane.daXiao')" class-name="space-size" :width="split ? 88 : 120">
            <template #default="{ row }">{{ row.name === '..' ? '' : row.directory ? '—' : bytes(row.size) }}</template>
          </el-table-column>
          <el-table-column v-if="!split" :label="tr('files.personalFilePane.editTime')" width="190">
            <template #default="{ row }">{{ row.name === '..' ? '' : modified(row.modified) }}</template>
          </el-table-column>
          <el-table-column :label="tr('files.personalFilePane.actions')" width="88" fixed="right" class-name="oc-actions">
            <template #default="{ row }">
              <div v-if="row.name !== '..'" class="file-row-actions">
                <FileIconButton v-if="!row.directory" :label="tr('files.personalFilePane.xiaZai', { name: row.name })" icon="download" text :disabled="blocked" @click="download(row)" />
                <AppDropdown :disabled="blocked">
                  <template #trigger="{ trigger }">
                    <FileIconButton v-bind="trigger" :label="tr('files.personalFilePane.gengDuoAction', { name: row.name })" icon="more" text :tooltip="false" :disabled="blocked" />
                  </template>
                  <AppDropdownItem
                    v-if="!split"
                    :disabled="!row.directory && Number(row.size) > maxFileSize"
                    @click="copySource = { path: join(currentPath, row.name), name: row.name }"
                  >{{ tr('files.personalFilePane.copyDaoAsset') }}</AppDropdownItem>
                  <AppDropdownItem :divided="!split" class="oc-action-danger" @click="remove(row)">{{ tr('files.personalFilePane.delete') }}</AppDropdownItem>
                </AppDropdown>
              </div>
            </template>
          </el-table-column>
        </el-table>
      </CollectionState>
      <div v-if="status?.enabled && !loadError" class="oc-count space-file-count">
        <template v-if="!loading && !loadError">
          {{ tr('files.personalFilePane.xiang', { count: entries.length }) }}
        </template>
      </div>
    </section>
    <FileCopyDialog v-if="copySource" direction="space_to_asset" :source="copySource" @close="copySource = undefined" />
    <FileCopyDialog v-if="copyFromAsset" direction="asset_to_space" :personal-directory="currentPath" @copied="refresh" @close="copyFromAsset = false" />

  </div>
</template>
<style scoped>
.personal-file-pane {
  min-width: 0;
  min-height: 0;
}

.space-path {
  flex: 1 1 340px;
  min-width: 0;
}
.space-path :deep(.el-input) {
  min-width: 0;
}
.space-actions {
  display: flex;
  gap: 6px;
}
.space-toolbar {
  margin-bottom: 8px;
}
.space-toolbar :deep(.file-clipboard-actions:empty) {
  display: none;
}

.file-picker {
  display: none;
}

.space-entry {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.space-entry svg {
  flex-shrink: 0;
  color: var(--oc-secondary);
}

.space-entry > span,
.directory-link > span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.directory-link {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  max-width: 100%;
  padding: 0;
  border: 0;
  color: var(--oc-action-ink);
  background: transparent;
  font: inherit;
  cursor: pointer;
}

.directory-link:disabled {
  cursor: default;
  opacity: 0.5;
}

.directory-link:hover:enabled {
  text-decoration: underline;
}

@media (max-width: 1023px) {
  .space-path {
    flex-basis: 100%;
  }
}

@media (max-width: 1024px) {
  .personal-file-pane :deep([data-responsive-table] tr:has(.directory-link) td.space-size) {
    display: none;
  }

  .directory-link {
    min-height: 44px;
  }

  .space-entry {
    align-items: flex-start;
  }

  .space-entry > svg {
    margin-top: 4px;
  }

  .space-entry > span,
  .directory-link > span {
    white-space: normal;
    overflow-wrap: anywhere;
    text-align: left;
  }
}

.oc-collection {
  min-width: 0;
}
.space-file-count {
  min-height: 20px;
  line-height: 20px;
}
</style>
