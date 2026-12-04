<script setup lang="ts">
import { punctuation, tr } from '@/i18n'
import { computed } from 'vue'
import type { FileEndpoint } from '@/apis/files'
import { sameFileEndpoint, type SelectedCopyFile } from '@/utils/fileCopySelection'
import { captureFiles, clearFileClipboard, clipboardBusy, fileClipboard, pasteFiles, pasteProblem } from '@/stores/fileClipboard'
import { confirmDialog } from '@/utils/dialogs'
const props = defineProps<{ endpoint?: FileEndpoint; files: SelectedCopyFile[]; moveSupported?: boolean }>()
const emit = defineEmits<{ pasted: [] }>()
const problem = computed(() => props.endpoint ? pasteProblem(props.endpoint, !!props.moveSupported) : tr('files.fileClipboardActions.qingXianReadYouXiaoDirectory'))
const pasteLabel = computed(() => {
  const label = tr('files.fileClipboardActions.zhanTie')
  return fileClipboard.value ? punctuation.value.withParentheses(label, fileClipboard.value.files.length) : label
})
async function paste() {
  const clip = fileClipboard.value
  if (!clip || !props.endpoint || problem.value || clipboardBusy.value) return
  clipboardBusy.value = true
  try {
    const target = { ...props.endpoint, target: props.endpoint.target ? { ...props.endpoint.target } : undefined }
    const label = (endpoint: FileEndpoint) => endpoint.label ?? (endpoint.kind === 'personal' ? tr('files.fileClipboardActions.personalSpace') : tr('files.fileClipboardActions.asset', { hostId: endpoint.target?.hostId }))
    const message = [
      tr('files.fileClipboardActions.yuan', { label: label(clip.source) }), clip.source.path, tr('files.fileClipboardActions.selectedXiang', { count: clip.files.length }),
      tr('files.fileClipboardActions.muBiao', { label: label(target) }), target.path,
      clip.mode === 'cut' ? tr('files.fileClipboardActions.yiDongSuccessHouYuanWeiExecuteYiDong') : tr('files.fileClipboardActions.directoryDiGuiCopyTiaoGuoTeShuFile'),
      tr('files.fileClipboardActions.tongMingTiaoMuJuJueFuGai'),
    ].join('\n')
    const confirmed = await confirmDialog(message, clip.mode === 'cut' ? tr('files.fileClipboardActions.confirmYiDong') : tr('files.fileClipboardActions.confirmZhanTie'), {
      confirmButtonText: clip.mode === 'cut' ? tr('files.fileClipboardActions.yiDong') : tr('files.fileClipboardActions.zhanTie'),
    }).then(() => true, () => false)
    if (!confirmed || fileClipboard.value !== clip || !props.endpoint ||
      !sameFileEndpoint(props.endpoint, target) || props.endpoint.path !== target.path) return
    clipboardBusy.value = false
    await pasteFiles(target, !!props.moveSupported)
    emit('pasted')
  } finally {
    clipboardBusy.value = false
  }
}
</script>
<template>
  <div class="file-clipboard-actions" role="group" :aria-label="tr('files.fileClipboardActions.fileJianTieBan')">
    <template v-if="files.length">
      <el-button size="small" :disabled="!endpoint || clipboardBusy" @click="endpoint && captureFiles('copy', endpoint, files)">{{ tr('files.fileClipboardActions.copy') }}</el-button>
      <span :tabindex="moveSupported ? undefined : 0" :title="moveSupported ? tr('files.fileClipboardActions.jinZaiZhanTieShiYiDong') : tr('files.fileClipboardActions.ciTongDaoUnsupportedAnQuanDeLinuxAgent')">
        <el-button size="small" :disabled="!endpoint || !moveSupported || clipboardBusy" @click="endpoint && captureFiles('cut', endpoint, files)">{{ tr('files.fileClipboardActions.jianQie') }}</el-button>
        <small v-if="!moveSupported" class="clipboard-note">{{ tr('files.fileClipboardActions.ciChuJinZhiChiCopy') }}</small>
      </span>
    </template>
    <span v-if="fileClipboard" :title="problem || tr('files.fileClipboardActions.xiang', { mode: fileClipboard?.mode === 'cut' ? tr('files.fileClipboardActions.daiYiDong') : tr('files.fileClipboardActions.daiCopy'), count: fileClipboard?.files.length, path: fileClipboard?.source.path })">
      <el-button size="small" :disabled="!!problem || clipboardBusy" @click="paste">{{ pasteLabel }}</el-button>
    </span>
    <el-button v-if="fileClipboard" size="small" text :disabled="clipboardBusy" @click="clearFileClipboard">{{ tr('files.fileClipboardActions.qingKong') }}</el-button>
    <span v-if="fileClipboard?.unknown" class="clipboard-warning" role="status">{{ tr('files.fileClipboardActions.resultDaiConfirmQingXianHeShi') }}</span>
  </div>
</template>
<style scoped>
.file-clipboard-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.file-clipboard-actions :deep(.el-button) {
  height: var(--oc-file-control-size, 32px);
  margin-left: 0;
}
.clipboard-note {
  color: var(--oc-secondary);
  font-size: 12px;
}
.clipboard-warning {
  color: var(--el-color-warning);
  font-size: 12px;
}
</style>
