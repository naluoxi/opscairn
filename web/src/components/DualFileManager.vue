<script setup lang="ts">
import { punctuation, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { type FileEndpoint } from '@/apis/files'
import { runFileCopyBatch } from '@/utils/fileCopyBatch'
import { confirmDialog } from '@/utils/dialogs'
import OnlineAssetFiles from './OnlineAssetFiles.vue'
import { useFileChoices } from '@/composables/useFileChoices'
import FileIconButton from './FileIconButton.vue'
import FileDestinationPicker from './FileDestinationPicker.vue'
import FormDialog from './FormDialog.vue'
import { copyDestinationProblem, sameFileEndpoint, type SelectedCopyFile } from '@/utils/fileCopySelection'

const props = defineProps<{ personalDirectory?: string; compact?: boolean }>()
const emit = defineEmits<{ copied: [] }>()
const choices = useFileChoices()
const left = ref<InstanceType<typeof OnlineAssetFiles>>()
const right = ref<InstanceType<typeof OnlineAssetFiles>>()
const ready = computed(() => {
  const from = left.value?.destination
  const to = right.value?.destination
  return from && to && (from.kind === 'asset' || to.kind === 'asset')
})
const controller = ref<AbortController>()
const targetOpen = ref(false)
const confirming = ref(false)
const picker = ref<InstanceType<typeof FileDestinationPicker>>()
const pending = ref<{ source: FileEndpoint & { label?: string }; files: SelectedCopyFile[] }>()
const copyError = ref('')
const destinationProblem = computed(() => {
  if (!pending.value || !picker.value?.destination) return ''
  return copyDestinationProblem(pending.value.source, picker.value.destination, pending.value.files)
})
function copyLabel(toRight: boolean) {
  const count = (toRight ? left.value : right.value)?.selectedFiles.length ?? 0
  return tr('files.dualFileManager.copyDao', { description: toRight ? tr('files.dualFileManager.youCe') : tr('files.dualFileManager.zuoCe'), description2: count ? tr('files.dualFileManager.xiang', { count }) : '' })
}
async function chooseTarget() {
  if (controller.value || !left.value?.destination || !left.value.selectedFiles.length || !await left.value.requestClose()) return
  pending.value = {
    source: { ...left.value.destination, target: left.value.destination.target ? { ...left.value.destination.target } : undefined },
    files: left.value.selectedFiles.map(file => ({ ...file })),
  }
  copyError.value = ''
  targetOpen.value = true
}
async function copySelection() {
  const selection = pending.value
  const target = picker.value?.destination
  if (!selection || !target || destinationProblem.value || confirming.value || controller.value) return
  const destination = { ...target, target: target.target ? { ...target.target } : undefined }
  confirming.value = true
  try {
    const confirmed = await confirmDialog(
      tr('files.dualFileManager.yuanSelectedXiangMuBiaoDirectoryJueFuGai', { name: selection.source.label ?? tr('files.dualFileManager.personalSpace'), path: selection.source.path, count: selection.files.length, label: destination.label, path2: destination.path }),
      tr('files.dualFileManager.confirmCopy'), { confirmButtonText: tr('files.dualFileManager.copy'), cancelButtonText: tr('files.dualFileManager.returnChoose') },
    ).then(() => true, () => false)
    if (!confirmed) return
    const sourceNow = left.value?.destination
    const targetNow = picker.value?.destination
    if (!sourceNow || !targetNow || !sameFileEndpoint(sourceNow, selection.source) || sourceNow.path !== selection.source.path ||
      !sameFileEndpoint(targetNow, destination) || targetNow.path !== destination.path) {
      copyError.value = tr('files.dualFileManager.yuanHuoMuBiaoYiUnavailableReturnAgainChoose')
      return
    }
    const request = new AbortController()
    controller.value = request
    targetOpen.value = false
    try {
      await runFileCopyBatch(selection.source, destination, selection.files, request.signal, () => request.abort())
    } finally {
      controller.value = undefined
      emit('copied')
    }
  } finally {
    confirming.value = false
  }
}
async function copy(toRight: boolean) {
  const source = toRight ? left.value : right.value
  const destination = toRight ? right.value : left.value
  if (!ready.value || controller.value || !source?.destination || !destination?.destination || !source.selectedFiles.length) return
  const from: FileEndpoint = { ...source.destination }
  const to: FileEndpoint = { ...destination.destination }
  const queue = [...source.selectedFiles]
  const confirmed = await confirmDialog(tr('files.dualFileManager.copyXuanZhongDeXiangDaoJueFuGai', { count: queue.length, path: to.path }), tr('files.dualFileManager.copyFile'), {
    confirmButtonText: tr('files.dualFileManager.copy'), cancelButtonText: tr('files.dualFileManager.cancel'),
  }).then(() => true, () => false)
  if (!confirmed || controller.value) return
  const request = new AbortController()
  controller.value = request
  try {
    await runFileCopyBatch(from, to, queue, request.signal, () => request.abort())
  } finally {
    controller.value = undefined
    await destination.refreshDirectory()
    emit('copied')
  }
}
async function requestClose() {
  if (controller.value || targetOpen.value || confirming.value) return false
  if (!await left.value?.requestClose()) return false
  return props.compact || await right.value?.requestClose()
}
onBeforeRouteLeave(requestClose)
function beforeUnload(event: BeforeUnloadEvent) {
  if (controller.value) {
    event.preventDefault()
    event.returnValue = ''
  }
}
onMounted(() => {
  window.addEventListener('beforeunload', beforeUnload)
})
onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', beforeUnload)
  controller.value?.abort()
})
defineExpose({ requestClose, whenReady: () => left.value?.whenReady() })
</script>

<template>
  <div class="dual-manager" :class="{ 'compact-manager': compact }">
    <div class="dual-columns">
      <OnlineAssetFiles ref="left" initial="personal" :choices="choices" :personal-directory="personalDirectory" :side="compact ? tr('files.dualFileManager.yuan') : tr('files.dualFileManager.zuoCe')" :busy="!!controller || targetOpen" />
      <div v-if="!compact" class="dual-arrows" role="group" :aria-label="tr('files.dualFileManager.shuangDuanFileCopy')">
        <FileIconButton :label="copyLabel(true)" icon="arrowRight" :disabled="!!controller || !ready || !left?.selectedFiles.length" @click="copy(true)" />
        <FileIconButton :label="copyLabel(false)" icon="arrowLeft" :disabled="!!controller || !ready || !right?.selectedFiles.length" @click="copy(false)" />
      </div>
      <OnlineAssetFiles v-if="!compact" ref="right" initial="asset" :choices="choices" :side="tr('files.dualFileManager.youCe')" :busy="!!controller" />
    </div>
    <div v-if="compact && left?.selectedFiles.length" class="mobile-copy-bar">
      <span role="status">{{ tr('files.dualFileManager.selectedXiang', { count: left.selectedFiles.length }) }}</span>
      <el-button type="primary" :disabled="!!controller || !left.destination" @click="chooseTarget">{{ tr('files.dualFileManager.copyDao2') }}</el-button>
    </div>
    <FormDialog class="mobile-copy-dialog" v-model="targetOpen" :title="tr('files.dualFileManager.chooseCopyMuBiao')" width="680px" :busy="!!controller || confirming">
      <template v-if="pending">
        <div class="copy-selection-summary">
          <span>{{ tr('files.dualFileManager.yuan') }}</span>
          <strong>{{ pending.source.label }}</strong>
          <p>{{ pending.source.path }}</p>
          <span>{{ tr('files.dualFileManager.selectedXiang', { count: pending.files.length }) }}</span>
          <p class="selected-copy-names">{{ pending.files.map(file => file.name).join(punctuation.list) }}</p>
        </div>
        <FileDestinationPicker ref="picker" :choices="choices" :source="pending.source" :busy="confirming" />
        <div v-if="picker?.destination" class="copy-selection-summary" :aria-label="tr('files.dualFileManager.copyMuBiao')">
          <span>{{ tr('files.dualFileManager.muBiao') }}</span>
          <strong>{{ picker.destination.label }}</strong>
          <p>{{ picker.destination.path }}</p>
        </div>
        <p v-if="destinationProblem || copyError" class="copy-selection-error" role="alert">{{ destinationProblem || copyError }}</p>
      </template>
      <template #footer="{ close }">
        <el-button :disabled="confirming || !!controller" @click="close">{{ tr('files.dualFileManager.returnYuanWeiZhi') }}</el-button>
        <el-button type="primary" :disabled="!picker?.destination || !!destinationProblem || confirming || !!controller" @click="copySelection">{{ tr('files.dualFileManager.confirmMuBiao') }}</el-button>
      </template>
    </FormDialog>
  </div>
</template>

<style scoped>
.dual-manager {
  display: flex;
  flex: 1;
  flex-direction: column;
  min-height: 0;
}
.dual-columns {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 36px minmax(0, 1fr);
  flex: 1;
  min-height: 0;
  gap: 12px;
}
.dual-arrows {
  display: flex;
  flex-direction: column;
  align-self: start;
  padding-top: 100px;
  gap: 8px;
}
.dual-arrows :deep(.el-button) {
  width: 36px;
  height: 36px;
  padding: 0;
  margin: 0;
}
.compact-manager :deep(.file-selection > span:first-child) {
  display: none;
}
.compact-manager .dual-columns {
  display: flex;
  flex: 0 1 auto;
  flex-direction: column;
}
.mobile-copy-bar {
  display: flex;
  flex: none;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-top: 8px;
  padding: 8px;
  border-radius: var(--oc-radius-control);
  background: var(--space-reading-surface, var(--oc-bg));
}
.mobile-copy-bar span,
.copy-selection-summary > span {
  color: var(--oc-secondary);
  font-size: 12px;
}
.copy-selection-summary {
  margin-bottom: 12px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--oc-border);
}
.copy-selection-summary strong {
  margin-left: 8px;
  font-weight: 500;
}
.copy-selection-summary p {
  margin: 5px 0;
  overflow-wrap: anywhere;
}
.selected-copy-names {
  max-height: 72px;
  overflow: auto;
  font-size: 12px;
  color: var(--oc-secondary);
}
.copy-selection-error {
  color: var(--el-color-danger);
}
@media (pointer: coarse) {
  .dual-columns {
    grid-template-columns: minmax(0, 1fr) 44px minmax(0, 1fr);
  }
  .dual-arrows :deep(.el-button) {
    width: 44px;
    height: 44px;
  }
}
@media (max-width: 1023px) {
  .compact-manager :deep(.endpoint-pane) {
    flex: 0 1 auto;
  }
  .compact-manager :deep(.split-file-table) {
    overflow: auto;
    overscroll-behavior-y: contain;
  }
  .compact-manager :deep(.split-file-table :is(.el-table__inner-wrapper, .el-table__body-wrapper, .el-scrollbar__wrap)) {
    height: auto !important;
    max-height: none;
    overflow: visible;
  }
  .mobile-copy-bar > .el-button {
    min-height: 44px;
    flex-shrink: 0;
  }
}
</style>
