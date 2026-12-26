<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref } from 'vue'
import type { AssetFileChoice, FileChoices } from '@/composables/useFileChoices'
import FileIconButton from './FileIconButton.vue'
import ResourceSelect from './ResourceSelect.vue'
import WorkspaceFiles from './WorkspaceFiles.vue'
import PersonalFilePane from './PersonalFilePane.vue'

const props = defineProps<{
  choices: FileChoices
  initial: 'personal' | 'asset'
  side: string
  busy: boolean
  personalDirectory?: string
}>()
const files = ref<InstanceType<typeof WorkspaceFiles>>()
const personal = ref<InstanceType<typeof PersonalFilePane>>()
const selectedID = ref(props.initial === 'personal' ? 'personal' : '')
const selectedAsset = ref<AssetFileChoice>()
const isPersonal = computed(() => selectedID.value === 'personal')
const online = computed(() => props.choices.choices.value.some((choice) => choice.id === selectedID.value))
const destination = computed(() => {
  if (isPersonal.value) return personal.value?.destination ? { ...personal.value.destination, label: tr('files.onlineAssetFiles.personalSpace') } : undefined
  const path = files.value?.openDirectory
  if (!online.value || !selectedAsset.value || !path) return undefined
  return { kind: 'asset' as const, target: selectedAsset.value.target, path, label: selectedAsset.value.label }
})

async function select(id: string) {
  if (props.busy || id === selectedID.value) return
  const choice = props.choices.choices.value.find((item) => item.id === id)
  if (id !== 'personal' && !choice) return
  if (!await requestClose()) return
  if (id !== 'personal' && !props.choices.choices.value.includes(choice!)) return
  selectedID.value = id
  selectedAsset.value = choice
}

async function requestClose() {
  return await (isPersonal.value ? personal.value?.requestClose() : files.value?.requestClose()) ?? true
}

defineExpose({
  whenReady: () => personal.value?.whenReady(),
  destination,
  selectedFiles: computed(() => (isPersonal.value ? personal.value?.selectedFiles : files.value?.selectedFiles) ?? []),
  requestClose,
  refreshDirectory: () => isPersonal.value ? personal.value?.refreshDirectory() : files.value?.refreshDirectory(),
})
</script>

<template>
  <section class="oc-collection endpoint-pane" :inert="busy" :aria-label="tr('files.onlineAssetFiles.fileDuanDian', { side })">
    <div class="asset-files-toolbar">
      <ResourceSelect
        :model-value="selectedID || undefined"
        filterable
        :aria-label="tr('files.onlineAssetFiles.fileWeiZhi', { side })"
        :placeholder="tr('files.onlineAssetFiles.chooseGeRenSpaceHuoAssetConnection')"
        :disabled="busy"
        @update:model-value="select"
      >
        <el-option value="personal" :label="tr('files.onlineAssetFiles.personalSpace')" />
        <el-option
          v-if="selectedAsset && !online"
          :value="selectedAsset.id"
          :label="tr('files.onlineAssetFiles.unavailable', { label: selectedAsset.label })"
          disabled
        />
        <el-option v-for="choice in choices.choices.value" :key="choice.id" :value="choice.id" :label="choice.label" />
      </ResourceSelect>
      <FileIconButton :label="tr('files.onlineAssetFiles.againTanCeAssetConnection')" icon="scan" :loading="choices.loading.value" :disabled="busy" @click="choices.refresh" />
    </div>
    <p v-if="choices.loadError.value" class="asset-files-notice" role="alert">{{ tr('files.onlineAssetFiles.cannotReadAssetListQingAgainTanCe') }}</p>
    <PersonalFilePane v-if="isPersonal" ref="personal" selection-enabled :initial-path="personalDirectory" />
    <template v-else-if="selectedAsset">
      <p v-if="!online && !choices.loading.value && !choices.loadError.value" class="asset-files-notice" role="status">{{ tr('files.onlineAssetFiles.currentConnectionUnavailableChooseQiTaAgainTanCe') }}</p>
      <WorkspaceFiles
        :key="selectedAsset.id"
        ref="files"
        :target="selectedAsset.target"
        :label="selectedAsset.label"
        :connected="online"
        embedded
      />
      <div class="oc-count space-file-count">{{ files?.fileCount }}</div>
    </template>
  </section>
</template>

<style scoped>
.endpoint-pane {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}
.asset-files-toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 8px;
}
.asset-files-toolbar :deep(.oc-resource-select) {
  min-width: 0;
}
.asset-files-notice {
  margin: 12px 0;
  color: var(--oc-muted);
}
.endpoint-pane :deep(.personal-file-pane),
.endpoint-pane :deep(.oc-collection),
.endpoint-pane :deep(.space-list) {
  display: flex;
  flex-direction: column;
  flex: 0 1 auto;
  min-height: 0;
}
.endpoint-pane :deep(.space-file-count) {
  flex: 0 0 20px;
  min-height: 20px;
  line-height: 20px;
}
.endpoint-pane :deep(.split-file-table),
.endpoint-pane :deep(.workspace-files.embedded) {
  flex: 0 1 auto;
  min-height: 0;
}
@media (max-width: 1024px) {
  .endpoint-pane :deep(.split-file-table) {
    overflow: hidden;
  }
  .endpoint-pane :deep(.split-file-table .el-table__body-wrapper),
  .endpoint-pane :deep(.split-file-table .el-scrollbar__wrap) {
    height: 100% !important;
    min-height: 0;
  }
  .endpoint-pane :deep(.split-file-table .el-scrollbar__wrap) {
    max-height: 100%;
    overflow: auto;
  }
}
</style>
