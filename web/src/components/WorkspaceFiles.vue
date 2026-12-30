<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onMounted, onUnmounted, ref, nextTick, watch } from 'vue'
import type { TableInstance } from 'element-plus'
import { confirmDialog, promptDialog, useAlertDialog } from '@/utils/dialogs'
import {
  filesApi,
  maxFileSize,
  type FileEntry,
  type FileTarget,
  type FileAttributes,
  type TextFile,
  type UploadConfirmation,
} from '@/apis/files'
import { bytes } from '@/apis/monitoring'
import AppIcon from './AppIcon.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import FileIconButton from './FileIconButton.vue'
import FilePathInput from './FilePathInput.vue'
import FileClipboardActions from './FileClipboardActions.vue'
import { clipboardChange } from '@/stores/fileClipboard'
import { sameFileEndpoint } from '@/utils/fileCopySelection'
import FilePermissions from './FilePermissions.vue'
import FileTextEditor from './FileTextEditor.vue'
import FormDialog from './FormDialog.vue'
import FileUploadConfirmation from './FileUploadConfirmation.vue'
import FileCopyDialog from './FileCopyDialog.vue'
import { deleteFiles } from '@/utils/deleteFiles'
import { updateUploadProgress, useFileTransferProgress, type FileUploadProgress } from '@/composables/useFileTransferProgress'
import { canDiscard, formError, hasFormErrorDetail, isAgentUpdating } from '@/utils/forms'
import { useDirectoryHistory } from '@/composables/useDirectoryHistory'

const props = defineProps<{
  target: FileTarget
  label?: string
  connected?: boolean
  embedded?: boolean
}>()
const pendingUpload = ref<UploadConfirmation>()
const confirmationChanges = ref(0)
const alertDialog = useAlertDialog()
const copySource = ref<{ path: string; name: string }>()
const copyDestination = ref<{ path: string }>()
const permissionFile = ref<FileAttributes>()
const permissionOpen = ref(false)
const permissionError = ref('')
const operationBusy = ref(false)
const editorOpen = ref(false)
const editorSaved = ref(false)
const textFile = ref<TextFile>()
const draft = ref('')
const editorError = ref('')
const editorBlocked = ref(false)
const dirty = computed(() =>
  editorOpen.value && textFile.value !== undefined && draft.value !== textFile.value.content,
)
const unavailable = computed(() => props.connected === false)

async function requestClose() {
  if (operationBusy.value || controller.value || copySource.value || copyDestination.value) return false
  if (!await canDiscard(dirty.value || permissionOpen.value || Boolean(pendingUpload.value))) return false
  if (pendingUpload.value) await cancelPendingUpload()
  return true
}

async function confirmPendingUpload() {
  if (!pendingUpload.value || operationBusy.value) return
  operationBusy.value = true
  try {
    const result = await filesApi.confirmUpload(props.target, pendingUpload.value)
    if (result.confirmation) {
      pendingUpload.value = result.confirmation
      confirmationChanges.value++
      return
    }
    pendingUpload.value = undefined
    updateUploadProgress(transfer.value, 'completed', tr('files.workspaceFiles.completed'))
    await load()
  } catch (cause) {
    pendingUpload.value = undefined
    const fallback = tr('files.workspaceFiles.tiHuanWeiConfirmQingRefreshHeShi')
    const message = formError(cause, fallback)
    updateUploadProgress(transfer.value, !hasFormErrorDetail(cause) ? 'unconfirmed' : 'transferring', message)
    await load()
  } finally {
    operationBusy.value = false
  }
}

async function cancelPendingUpload() {
  if (!pendingUpload.value || operationBusy.value) return
  operationBusy.value = true
  const pending = pendingUpload.value
  try {
    await filesApi.cancelUpload(props.target, pending)
    updateUploadProgress(transfer.value, 'cancelled', tr('files.workspaceFiles.yiCancelYuanFileWeiTiHuan'))
  } catch (cause) {
    const fallback = tr('files.workspaceFiles.cancelResultWeiConfirmQingRefreshHeShi')
    const message = formError(cause, fallback)
    updateUploadProgress(transfer.value, !hasFormErrorDetail(cause) ? 'unconfirmed' : 'transferring', message)
  } finally {
    pendingUpload.value = undefined
    operationBusy.value = false
    if (!disposed) await load()
  }
}

function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value || operationBusy.value || pendingUpload.value || controller.value) {
    event.preventDefault()
    event.returnValue = ''
  }
}

async function edit(entry: FileEntry) {
  if (operationBusy.value || unavailable.value) return
  operationBusy.value = true
  try {
    const result = await filesApi.readText(props.target, join(currentPath.value, entry.name))
    // Monaco normalizes mixed EOLs. Reject these rather than silently rewriting bytes.
    if (/\r(?!\n)/.test(result.content) || result.content.includes('\r\n') && /(?<!\r)\n/.test(result.content)) {
      void alertDialog(tr('files.workspaceFiles.ciFileDeHuanXingFormatSunBaoLiu'), tr('files.workspaceFiles.open', { name: entry.name }))
      return
    }
    textFile.value = result
    draft.value = result.content
    editorSaved.value = false
    editorError.value = ''
    editorBlocked.value = false
    editorOpen.value = true
  } catch (cause) {
    void alertDialog(formError(cause, tr('files.workspaceFiles.cannotOpenFile')), tr('files.workspaceFiles.openName', { name: entry.name }))
  } finally {
    operationBusy.value = false
  }
}

async function saveText() {
  if (!textFile.value || !dirty.value || operationBusy.value || unavailable.value || editorBlocked.value) return
  if (new TextEncoder().encode(draft.value).length > 1024 ** 2) {
    editorError.value = tr('files.workspaceFiles.textBuNengChaoGuo1Mib')
    return
  }
  operationBusy.value = true
  try {
    if (props.target.connectionId) {
      const allowed = await confirmDialog(
        tr('files.workspaceFiles.sftpTiHuanHuiBaoLiuXieShuXing'),
        tr('files.workspaceFiles.saveSftpFile'),
        { confirmButtonText: tr('files.workspaceFiles.save'), cancelButtonText: tr('files.workspaceFiles.cancel'), type: 'warning' },
      ).then(() => true, () => false)
      if (!allowed) return
    }
    textFile.value = await filesApi.saveText(props.target, textFile.value, draft.value)
    editorSaved.value = true
    editorError.value = ''
    await load()
  } catch (error) {
    editorSaved.value = false
    editorError.value = formError(error, tr('files.workspaceFiles.saveResultUnknownQingBaoLiuHouHeDui'))
    // The upgrade gate rejected the request before dispatch. Allow the user
    // to retry it manually, but never replay a stale or unconfirmed save.
    editorBlocked.value = !isAgentUpdating(error)
  } finally {
    operationBusy.value = false
  }
}

async function changePermissions(entry: FileEntry) {
  if (operationBusy.value || unavailable.value) return
  operationBusy.value = true
  try {
    permissionFile.value = await filesApi.attributes(props.target, join(currentPath.value, entry.name))
    permissionError.value = ''
    permissionOpen.value = true
  } catch (cause) {
    void alertDialog(formError(cause, tr('files.workspaceFiles.cannotReadFilePermission')), tr('files.workspaceFiles.readPermission', { name: entry.name }))
  } finally {
    operationBusy.value = false
  }
}

async function savePermissions(mode: number) {
  if (!permissionFile.value || operationBusy.value || unavailable.value) return
  operationBusy.value = true
  try {
    await filesApi.chmod(props.target, permissionFile.value, mode)
    permissionOpen.value = false
    await load()
  } catch (error) {
    permissionError.value = formError(error, tr('files.workspaceFiles.resultWeiConfirmQingGuanBiAgainReadPermission'))
  } finally {
    operationBusy.value = false
  }
}

async function rename(entry: FileEntry) {
  if (operationBusy.value || unavailable.value) return
  operationBusy.value = true
  let submitted = false
  try {
    const original = await filesApi.attributes(props.target, join(currentPath.value, entry.name))
    if (!original.rename_supported) {
      void alertDialog(tr('files.workspaceFiles.ciTongDaoCannotBaoZhengMingMingUnavailable'), tr('files.workspaceFiles.zhongMingMing', { name: entry.name }))
      return
    }
    let name: string
    try {
      name = (await promptDialog(original.path, tr('files.workspaceFiles.zhongMingMing2'), {
        inputValue: entry.name,
        confirmButtonText: tr('files.workspaceFiles.zhongMingMing2'),
        inputValidator: validName,
      })).value
    } catch {
      return
    }
    if (name === entry.name) return
    submitted = true
    await filesApi.rename(props.target, original, name)
    await load()
    await nextTick()
    table.value?.setCurrentRow(entries.value.find((item) => item.name === name))
  } catch (cause) {
    void alertDialog(formError(cause, submitted ? tr('files.workspaceFiles.zhongMingMingResultWeiConfirmDirectoryHeShi') : tr('files.workspaceFiles.cannotReadFileShuXing')), tr('files.workspaceFiles.zhongMingMing', { name: entry.name }))
  } finally {
    operationBusy.value = false
  }
}

function validName(value: string) {
  return value.trim() !== '' && value !== '.' && value !== '..'
    && !/[\\/\u0000-\u001f\u007f]/.test(value) && new TextEncoder().encode(value).length <= 255
    || tr('files.workspaceFiles.enterDanGeNameBuNengZhiZiFu')
}

const currentPath = ref('')
const inputPath = ref('')
const entries = ref<FileEntry[]>([])
const history = useDirectoryHistory()
const loading = ref(false)
const loadError = ref('')
const openDirectory = computed(() =>
  loading.value || loadError.value || unavailable.value || controller.value || operationBusy.value || inputPath.value !== currentPath.value
    ? ''
    : currentPath.value,
)

function uploadFromSpace() {
  if (openDirectory.value) copyDestination.value = { path: openDirectory.value }
}

const truncated = ref(false)
const showHidden = ref(false)
const search = ref('')
const moveSupported = ref(false)
const picker = ref<HTMLInputElement>()
const table = ref<TableInstance>()
const selection = ref<FileEntry[]>([])
const selectedFiles = computed(() => openDirectory.value
  ? selection.value.map(({ name, directory, symlink }) => ({ name, directory, symlink, path: join(openDirectory.value, name) }))
  : [])

function selectable(entry: FileEntry) {
  return entry.name !== '..'
}
const transfer = ref<FileUploadProgress>()
const visible = computed(() =>
  entries.value.filter(
    (entry) =>
      (showHidden.value || !entry.name.startsWith('.')) &&
      entry.name.toLowerCase().includes(search.value.toLowerCase()),
  ),
)
const fileCount = computed(() => loading.value || loadError.value || unavailable.value
  ? ''
  : tr('files.workspaceFiles.xiang', { count: visible.value.length }))

watch(clipboardChange, change => {
  if (!change || loading.value || operationBusy.value || controller.value || dirty.value || inputPath.value !== currentPath.value) return
  const endpoint = { kind: 'asset' as const, target: props.target, path: currentPath.value }
  if ([change.source, change.destination].some(item => sameFileEndpoint(item, endpoint) && item.path === currentPath.value)) void load()
})
defineExpose({ requestClose, openDirectory, selectedFiles, fileCount, refreshDirectory: () => load() })
const parentEntry: FileEntry = { name: '..', directory: true, symlink: false, size: '0', modified: '', mode: '' }
const hasParent = computed(() => !!currentPath.value && currentPath.value !== '/')
const tableEntries = computed(() => hasParent.value ? [parentEntry, ...visible.value] : visible.value)
watch(currentPath, () => table.value?.setScrollTop(0), { flush: 'post' })

function fileRowClass({ row }: { row: FileEntry }) {
  return row.name === '..' ? 'file-parent-row' : ''
}

let listing: AbortController | undefined
const controller = ref<AbortController>()
let disposed = false
useFileTransferProgress(transfer, controller, () => !!pendingUpload.value)

function join(directory: string, name: string) {
  return `${directory.replace(/\/$/, '')}/${name}`
}

async function load(path = currentPath.value, historyIndex?: number, resetHistory = false) {
  if (unavailable.value) return
  table.value?.clearSelection()
  listing?.abort()
  const request = new AbortController()
  listing = request
  loading.value = true
  loadError.value = ''
  try {
    const result = await filesApi.list(props.target, path, request.signal)
    if (disposed || request !== listing) return
    entries.value = result.entries
    moveSupported.value = result.move_supported === true
    currentPath.value = result.path
    inputPath.value = result.path
    if (resetHistory) history.reset()
    history.commit(result.path, historyIndex)
    truncated.value = result.truncated
  } catch (cause) {
    if (!request.signal.aborted) loadError.value = formError(cause, tr('files.workspaceFiles.directoryReadFailed'))
  } finally {
    if (request === listing) loading.value = false
  }
}

function parent() {
  if (!hasParent.value || loading.value || unavailable.value || controller.value || operationBusy.value) return
  const next =
    currentPath.value.replace(/\/+$/, '').replace(/\/[^/]*$/, '') || '/'
  void load(next)
}

async function mkdir() {
  if (controller.value || loading.value || loadError.value || operationBusy.value || unavailable.value) return
  const directory = currentPath.value
  let name: string
  try {
    const result = await promptDialog(tr('files.workspaceFiles.zaiZhongXinJianDirectory', { directory }), tr('files.workspaceFiles.xinJianDirectory'), {
      confirmButtonText: tr('files.workspaceFiles.chuangJian'),
      inputValidator: validName,
    })
    name = result.value
  } catch {
    return
  }
  if (disposed || controller.value || currentPath.value !== directory) return
  const request = new AbortController()
  controller.value = request
  transfer.value = undefined
  let created = false
  try {
    await filesApi.mkdir(props.target, directory, name, request.signal)
    created = true
  } catch (cause) {
    void alertDialog(formError(cause, tr('files.workspaceFiles.chuangJianResultWeiConfirmQingDirectoryHeShi')), tr('files.workspaceFiles.chuangJianDirectory', { name }))
  } finally {
    controller.value = undefined
    if (!disposed && currentPath.value === directory) {
      await load(directory)
      if (created) {
        await nextTick()
        table.value?.setCurrentRow(entries.value.find((entry) => entry.name === name))
      }
    }
  }
}

async function removeSelected(entry?: FileEntry) {
  if (!openDirectory.value) return
  const endpoint = { kind: 'asset' as const, path: currentPath.value, target: { ...props.target } }
  const queue = entry ? [{ name: entry.name, directory: entry.directory, symlink: entry.symlink, path: join(currentPath.value, entry.name) }] : [...selectedFiles.value]
  if (!queue.length) return
  operationBusy.value = true
  let attempted = false
  try {
    attempted = await deleteFiles(endpoint, queue)
  } finally {
    operationBusy.value = false
    if (attempted && !disposed) await load()
  }
}

function download(entry: FileEntry) {
  if (controller.value || unavailable.value) return
  const anchor = document.createElement('a')
  anchor.href = filesApi.downloadURL(props.target, join(currentPath.value, entry.name))
  anchor.download = entry.name
  anchor.target = '_blank'
  anchor.rel = 'noopener'
  anchor.click()
}

async function upload(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || controller.value || operationBusy.value || unavailable.value) return
  if (file.size > maxFileSize) {
    void alertDialog(tr('files.workspaceFiles.chaoGuoDanGeFile1ChuanShangXian'), tr('files.workspaceFiles.shangChuan', { name: file.name }))
    return
  }
  const destination = join(currentPath.value, file.name)
  const existing = entries.value.find((entry) => entry.name === file.name)
  let overwrite = false
  let version: string | undefined
  if (existing) {
    if (existing.directory || existing.symlink) {
      void alertDialog(tr('files.workspaceFiles.yuXianYouDirectoryHuoFuGaiFileMing'), tr('files.workspaceFiles.shangChuan', { name: file.name }))
      return
    }
    if (props.target.agentId) {
      operationBusy.value = true
      try {
        version = (await filesApi.attributes(props.target, destination)).version
        if (disposed) return
      } catch (cause) {
        void alertDialog(formError(cause, tr('files.workspaceFiles.cannotReadMuBiaoFileShuYetShangChuan')), tr('files.workspaceFiles.shangChuan', { name: file.name }))
        return
      } finally {
        operationBusy.value = false
      }
    }
    overwrite = await confirmDialog(
      tr('files.workspaceFiles.yiCunZaiWhetherFuGai', { name: file.name, description: props.target.connectionId ? tr('files.workspaceFiles.sftpCannotHeShiAclKuoJieGuanXi') : '' }),
      tr('files.workspaceFiles.confirmFuGaiFile'),
      {
        type: 'warning',
        tone: 'danger',
        confirmButtonText: tr('files.workspaceFiles.fuGai'),
        cancelButtonText: tr('files.workspaceFiles.cancel'),
        closeOnClickModal: false,
      },
    ).then(
      () => true,
      () => false,
    )
    if (!overwrite || disposed) return
  }
  controller.value = new AbortController()
  const signal = controller.value.signal
  transfer.value = {
    name: file.name,
    phase: 'transferring',
    loaded: 0,
    total: file.size,
    state: tr('files.workspaceFiles.chuanShuZhong'),
  }
  try {
    const result = await filesApi.upload(
      props.target,
      destination,
      file,
      overwrite,
      signal,
      (loaded) => {
        if (transfer.value) {
          transfer.value.loaded = loaded
          if (loaded === file.size) updateUploadProgress(transfer.value, 'saving', tr('files.workspaceFiles.dengDaiYuanDuanSave'))
        }
      },
      version,
    )
    confirmationChanges.value = 0
    pendingUpload.value = result.confirmation
    updateUploadProgress(transfer.value, result.confirmation ? 'confirming' : 'completed',
      result.confirmation ? tr('files.workspaceFiles.dengDaiShuXingConfirmNotYetTiHuan') : tr('files.workspaceFiles.completed'))
  } catch (cause) {
    const fallback = tr('files.workspaceFiles.shangChuanWeiConfirmQingRefreshHeShi')
    const message = formError(cause, fallback)
    updateUploadProgress(transfer.value, signal.aborted || !hasFormErrorDetail(cause) ? 'unconfirmed' : 'transferring',
      signal.aborted ? tr('files.workspaceFiles.yiCancelQingRefreshHeShi') : message)
  } finally {
    controller.value = undefined
    if (!disposed) await load()
  }
}

onMounted(() => {
  void load()
  window.addEventListener('beforeunload', beforeUnload)
})
onUnmounted(() => {
  disposed = true
  window.removeEventListener('beforeunload', beforeUnload)
  if (pendingUpload.value) {
    const base = import.meta.env.VITE_API_BASE_URL ?? ''
    void fetch(`${base}/api/hosts/${props.target.hostId}/files/uploads/${pendingUpload.value.id}`, {
      method: 'DELETE', credentials: 'same-origin', keepalive: true,
    }).catch(() => {})
  }
  listing?.abort()
  controller.value?.abort()
})
</script>

<template>
  <div class="workspace-files" :class="{ embedded }">
    <div class="file-navigation">
      <FileIconButton class="nav-back" :label="tr('files.workspaceFiles.houTui')" icon="arrowLeft" :disabled="!history.previous.value || loading || unavailable || !!controller || operationBusy" @click="load(history.previous.value!.path, history.previous.value!.index)" />
      <FileIconButton class="nav-forward" :label="tr('files.workspaceFiles.qianJin')" icon="arrowRight" :disabled="!history.next.value || loading || unavailable || !!controller || operationBusy" @click="load(history.next.value!.path, history.next.value!.index)" />
      <FileIconButton :label="tr('files.workspaceFiles.shangJiDirectory')" icon="arrowUp" :disabled="!hasParent || loading || unavailable || !!controller || operationBusy" @click="parent" />
      <FilePathInput v-model="inputPath" :disabled="loading || unavailable || !!controller || operationBusy" @submit="load(inputPath)" />
      <FileIconButton :label="tr('files.workspaceFiles.refreshDirectory')" icon="refresh" :loading="loading" :disabled="unavailable || !!controller || operationBusy" @click="load(currentPath, undefined, true)" />
    </div>
    <div class="file-options file-toolbar">
      <AppDropdown v-if="!embedded" :disabled="!openDirectory">
        <template #trigger="{ trigger }">
          <FileIconButton v-bind="trigger" :label="tr('files.workspaceFiles.shangChuanHuoCongGeRenSpaceCopy')" icon="upload" :tooltip="false" :disabled="!openDirectory" />
        </template>
        <AppDropdownItem @click="picker?.click()">{{ tr('files.workspaceFiles.shangChuanBenJiFile') }}</AppDropdownItem>
        <AppDropdownItem @click="uploadFromSpace">{{ tr('files.workspaceFiles.congGeRenSpaceShangChuan') }}</AppDropdownItem>
      </AppDropdown>
      <FileIconButton v-else :label="tr('files.workspaceFiles.shangChuanFile')" icon="upload" :disabled="!openDirectory" @click="picker?.click()" />
      <FileIconButton :label="tr('files.workspaceFiles.xinJianDirectory')" icon="folderPlus" :disabled="!openDirectory" @click="mkdir" />
      <el-input v-if="!selection.length" v-model="search" size="small" :placeholder="tr('files.workspaceFiles.shaiXuanFile')" :aria-label="tr('files.workspaceFiles.shaiXuanFile')" clearable />
      <FileClipboardActions :endpoint="openDirectory ? { kind: 'asset', target, path: openDirectory, label } : undefined" :files="selectedFiles" :move-supported="moveSupported" />
      <el-checkbox v-model="showHidden" size="small">{{ tr('files.workspaceFiles.yinCangFile') }}</el-checkbox>
      <div v-if="selection.length" class="file-selection" role="status">
        <span>{{ tr('files.workspaceFiles.selectedXiang', { count: selection.length }) }}</span>
        <FileIconButton :label="tr('files.workspaceFiles.deleteSuoXuan')" icon="trash" type="danger" text :disabled="!openDirectory" @click="removeSelected()" />
      </div>
      <input ref="picker" type="file" hidden @change="upload" />
    </div>
    <div v-if="loadError" class="file-notice file-load-error" role="alert">
      <span>{{ loadError }}{{ entries.length ? tr('files.workspaceFiles.xiaFangWeiShangCiReadDeContent') : '' }}</span>
      <el-button link :disabled="loading || unavailable" @click="load()">{{ tr('files.workspaceFiles.retry') }}</el-button>
    </div>
    <div v-else-if="!loading && search && !visible.length" class="file-notice file-search-empty" role="status">
      <span>{{ tr('files.workspaceFiles.meiYouPiPeiDeFile') }}</span>
      <el-button link @click="search = ''">{{ tr('files.workspaceFiles.qingChuShaiXuan') }}</el-button>
    </div>
    <div v-if="truncated" class="file-notice">
      {{ tr('files.workspaceFiles.directoryJinXianShiQian10DeLuJing') }}
    </div>
    <el-table
      v-responsive-table
      :data-file-selection="true"
      @selection-change="selection = $event"
      ref="table"
      row-key="name"
      v-loading="loading"
      :data="tableEntries"
      :row-class-name="fileRowClass"
      :show-header="tableEntries.length > 0"
      class="file-table file-manager-table"
      :class="{ 'split-file-table': embedded }"
      @row-dblclick="
        (entry: FileEntry) => {
          if (!loading && !operationBusy && !controller && !unavailable && entry.name !== '..' && (entry.directory || entry.symlink))
            load(join(currentPath, entry.name))
        }
      "
    >
      <template #empty>
        <span>{{ !loading && !loadError && !search ? tr('files.workspaceFiles.directoryWeiKong') : '' }}</span>
      </template>
      <el-table-column type="selection" width="40" :selectable="selectable" />
      <el-table-column class-name="oc-mobile-primary" :label="tr('files.workspaceFiles.name')" :min-width="embedded ? 120 : 180">
        <template #default="{ row }">
          <button
            v-if="row.name === '..'"
            class="file-name directory"
            :title="tr('files.workspaceFiles.returnShangYiJi')"
            :aria-label="tr('files.workspaceFiles.returnShangYiJi')"
            :disabled="loading || unavailable || !!controller || operationBusy"
            @click="parent"
          >
            <AppIcon name="folder" :size="16" />
            <span>..</span>
          </button>
          <button
            v-else
            class="file-name"
            :class="{ directory: row.directory || row.symlink }"
            :title="row.name"
            :disabled="loading || unavailable || !!controller || operationBusy"
            @click="
              row.directory || row.symlink
                ? load(join(currentPath, row.name))
                : undefined
            "
          >
            <AppIcon :name="row.directory ? 'folder' : 'file'" :size="16" />
            <span>{{ row.name }}{{ row.symlink ? ' ↗' : '' }}</span>
          </button>
        </template>
      </el-table-column>
      <el-table-column :label="tr('files.workspaceFiles.daXiao')" :width="embedded ? 88 : 94">
        <template #default="{ row }">{{
          row.name === '..' ? '' : row.directory ? '—' : bytes(row.size)
        }}</template>
      </el-table-column>
      <el-table-column class-name="oc-mobile-full" v-if="!embedded" :label="tr('files.workspaceFiles.editTime')" width="158">
        <template #default="{ row }">{{
          row.name === '..' ? '' : new Date(row.modified).toLocaleString(locale)
        }}</template>
      </el-table-column>
      <el-table-column v-if="!embedded" prop="mode" :label="tr('files.workspaceFiles.permission')" width="115" />
      <el-table-column :label="embedded ? tr('files.workspaceFiles.actions') : undefined" width="88" fixed="right" class-name="oc-actions">
        <template #default="{ row }">
          <div v-if="row.name !== '..'" class="file-row-actions">
            <FileIconButton
              v-if="!row.directory && !row.symlink"
              :label="tr('files.workspaceFiles.xiaZai', { name: row.name })"
              icon="download"
              text
              :disabled="!!controller || unavailable || loading || !!loadError"
              @click="download(row)"
            />
            <AppDropdown v-if="!row.symlink" :disabled="!!controller || operationBusy || unavailable || loading || !!loadError">
              <template #trigger="{ trigger }">
                <FileIconButton v-bind="trigger" :label="tr('files.workspaceFiles.gengDuoAction', { name: row.name })" icon="more" text :tooltip="false" :disabled="!!controller || operationBusy || unavailable || loading || !!loadError" />
              </template>
              <AppDropdownItem v-if="!row.directory" :disabled="Number(row.size) > 1024 ** 2" @click="edit(row)">{{ tr('files.workspaceFiles.editText') }}</AppDropdownItem>
              <AppDropdownItem
                v-if="!embedded"
                :disabled="(!row.directory && Number(row.size) > maxFileSize) || !openDirectory"
                @click="copySource = { path: join(currentPath, row.name), name: row.name }"
              >{{ tr('files.workspaceFiles.copyDaoGeRenSpace') }}</AppDropdownItem>
              <AppDropdownItem :disabled="!!target.connectionId" @click="rename(row)">{{ target.connectionId ? tr('files.workspaceFiles.zhongMingMingCiSftpTongDaoUnsupported') : tr('files.workspaceFiles.zhongMingMing2') }}</AppDropdownItem>
              <AppDropdownItem @click="changePermissions(row)">{{ tr('files.workspaceFiles.editPermission') }}</AppDropdownItem>
              <AppDropdownItem divided class="oc-action-danger" @click="removeSelected(row)">{{ tr('files.workspaceFiles.delete') }}</AppDropdownItem>
            </AppDropdown>
          </div>
        </template>
      </el-table-column>
    </el-table>
    <FileCopyDialog
      v-if="copySource"
      direction="asset_to_space"
      :source="copySource"
      :target="target"
      @close="copySource = undefined"
    />
    <FileCopyDialog
      v-if="copyDestination"
      direction="space_to_asset"
      :target="target"
      :destination="copyDestination"
      :unavailable="unavailable"
      @copied="load()"
      @close="copyDestination = undefined"
    />
    <FileUploadConfirmation
      v-if="pendingUpload"
      :confirmation="pendingUpload"
      :changes="confirmationChanges"
      :busy="operationBusy"
      @confirm="confirmPendingUpload"
      @cancel="cancelPendingUpload"
    />
    <FilePermissions
      v-if="permissionFile" v-model="permissionOpen" :path="permissionFile.path"
      :permissions="permissionFile.permissions" :busy="operationBusy" :error="permissionError"
      :unavailable="unavailable ? tr('files.workspaceFiles.connectionYiDuanKaiQingReconnectHouAction') : ''" @save="savePermissions"
    />
    <FormDialog
      append-to-body
      v-model="editorOpen"
      :title="textFile?.path || tr('files.workspaceFiles.editFile')"
      class="file-editor-dialog"
      width="80dvw"
      align-center
      :dirty="dirty"
      :busy="operationBusy"
    >
      <div v-if="textFile" class="manual-editor">
        <el-alert
          v-if="unavailable || editorError"
          :title="editorError
            ? tr('files.workspaceFiles.saveFailed')
            : dirty ? tr('files.workspaceFiles.connectionYiDuanKaiCaoGaoReconnectHouAction') : tr('files.workspaceFiles.connectionYiDuanKaiQingReconnectHouAction')"
          :description="editorError"
          type="warning"
          :closable="false"
        />
        <FileTextEditor v-model="draft" :path="textFile.path" :saving="operationBusy" @save="saveText" />
      </div>
      <template #footer="{ close }">
        <span class="editor-dirty" role="status">{{ dirty ? tr('files.workspaceFiles.weiSave') : editorSaved ? tr('files.workspaceFiles.saved') : '' }}</span>
        <el-button :disabled="operationBusy" @click="close">{{ tr('files.workspaceFiles.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :loading="operationBusy" :aria-busy="operationBusy" :disabled="!dirty || unavailable || editorBlocked" @click="saveText">{{ tr('files.workspaceFiles.save') }}</el-button>
      </template>
    </FormDialog>
    <div v-if="!embedded" class="file-footer">
      {{ !loading && !loadError ? tr('files.workspaceFiles.xiang', { count: visible.length }) : '' }}
    </div>
  </div>
</template>

<style scoped>
.manual-editor {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-height: 0;
  gap: 8px;
}
.editor-dirty {
  min-inline-size: 3em;
  margin-right: 12px;
  color: var(--oc-muted);
}
.file-options {
  flex-wrap: wrap;
}
.workspace-files {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  padding: 10px;
  gap: 8px;
}
.file-options,
.file-footer {
  display: flex;
  align-items: center;
  gap: 8px;
}
.file-navigation .el-button + .el-button {
  margin-left: 0;
}
.file-options .el-input {
  flex: 1;
  min-width: 100px;
}
.file-load-error,
.file-search-empty {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.file-table {
  flex: 1;
  min-height: 0;
}
.workspace-files:not(.embedded) .file-table {
  --el-table-bg-color: #111111;
  --el-table-tr-bg-color: #111111;
  --el-table-header-bg-color: #191919;
  --el-table-row-hover-bg-color: #252525;
}
.file-table :deep(.el-table__cell) {
  height: 32px;
  padding: 4px 0;
}
.workspace-files:not(.embedded) .file-table :deep(th.el-table__cell) {
  background: #191919;
}
.file-table :deep(.cell) {
  padding: 0 8px;
  line-height: 22px;
}
.file-name {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--oc-text);
  font: inherit;
  text-align: left;
  max-width: 100%;
}
.file-name span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.file-name svg {
  flex-shrink: 0;
}
.file-name.directory {
  cursor: pointer;
  color: #7faee8;
}
.file-name:disabled {
  cursor: default;
  opacity: 0.5;
}
.workspace-files.embedded {
  height: auto;
  padding: 0;
}
@media (min-width: 1025px) {
  .workspace-files.embedded .file-table :deep(.cell) {
    padding: 0 12px;
  }
}
.workspace-files.embedded .file-name.directory {
  color: var(--oc-action-ink);
}
.workspace-files.embedded .file-name svg {
  color: var(--oc-secondary);
}
.workspace-files.embedded .file-notice {
  color: var(--oc-secondary);
}
.file-notice {
  color: #d9ad68;
  font-size: 12px;
}
.file-footer {
  color: var(--oc-muted);
  font-size: 11px;
  justify-content: space-between;
}

@media (max-width: 1024px) {
  .workspace-files {
    overflow-y: auto;
    overscroll-behavior: contain;
  }

  .file-table {
    flex: none;
    min-height: 120px;
  }

  .file-name {
    min-height: 40px;
    align-items: flex-start;
  }

  .file-name > svg {
    flex-shrink: 0;
    margin-top: 5px;
  }

  .file-name span {
    white-space: normal;
    overflow-wrap: anywhere;
  }


  .file-options .el-button + .el-button {
    margin-left: 0;
  }

  .file-footer,
  .file-navigation,
  .file-options {
    flex-shrink: 0;
  }

  .file-footer {
    flex-wrap: wrap;
  }
}
</style>
