<script setup lang="ts">
import { punctuation, tr } from '@/i18n'
import { computed } from 'vue'
import type { UploadConfirmation } from '@/apis/files'
import { formatPermissions, permissionSpecialLabels } from '@/filePermissions'
import FormDialog from './FormDialog.vue'

const props = defineProps<{
  confirmation: UploadConfirmation
  busy: boolean
  changes: number
}>()
const emit = defineEmits<{ confirm: []; cancel: [] }>()
const rows = computed(() => [
  { label: tr('files.fileUploadConfirmation.suoYouZheUid'), before: String(props.confirmation.original.uid), after: String(props.confirmation.replacement.uid) },
  { label: tr('files.fileUploadConfirmation.userZuGid'), before: String(props.confirmation.original.gid), after: String(props.confirmation.replacement.gid) },
  { label: tr('files.fileUploadConfirmation.wanZhengPermission'), before: formatPermissions(props.confirmation.original.permissions), after: formatPermissions(props.confirmation.replacement.permissions) },
  { label: tr('files.fileUploadConfirmation.puTongPermission'), before: ordinary(props.confirmation.original.permissions), after: ordinary(props.confirmation.replacement.permissions) },
  { label: tr('files.fileUploadConfirmation.teShuWei'), before: special(props.confirmation.original.permissions), after: special(props.confirmation.replacement.permissions) },
])

const hasChanges = computed(() => rows.value.some(row => row.before !== row.after))

function ordinary(mode: number) {
  return [
    { label: tr('files.fileUploadConfirmation.suoYouZhe'), bits: [0o400, 0o200, 0o100] },
    { label: tr('files.fileUploadConfirmation.userZu'), bits: [0o040, 0o020, 0o010] },
    { label: tr('files.fileUploadConfirmation.qiTaUser'), bits: [0o004, 0o002, 0o001] },
  ].map(row => {
    const names = [tr('files.fileUploadConfirmation.du'), tr('files.fileUploadConfirmation.xie'), tr('files.fileUploadConfirmation.execute')].filter((_, index) => mode & row.bits[index]!)
    const permissions = names.join(punctuation.value.list) || tr('files.fileUploadConfirmation.wu')
    return `${row.label}${punctuation.value.colon}${permissions}`
  }).join('\n')
}

function special(mode: number) {
  const labels: Record<string, string> = { setuid: tr('files.fileUploadConfirmation.suidSettingsUserId'), setgid: tr('files.fileUploadConfirmation.sgidSettingsZuId'), sticky: tr('files.fileUploadConfirmation.stickyZhanZhiWei') }
  return permissionSpecialLabels(mode).map(value => labels[value] || value).join(punctuation.value.list) || tr('files.fileUploadConfirmation.wu')
}
</script>

<template>
  <FormDialog
    append-to-body
    :model-value="true"
    :title="tr('files.fileUploadConfirmation.confirmFileShuXingBianHua')"
    width="660px"
    :busy="busy"
    @update:model-value="!$event && emit('cancel')"
  >
    <div class="upload-target">{{ confirmation.path }}</div>
    <p class="upload-explanation" role="status" aria-atomic="true">
      <span v-if="changes" class="oc-visually-hidden">{{ tr('files.fileUploadConfirmation.diCiUpdate', { changes }) }}</span>
      {{ changes ? tr('files.fileUploadConfirmation.linShiFileShuXingZaiAgainHeDui') : tr('files.fileUploadConfirmation.fileNotYetTiHuan') }}{{ hasChanges ? tr('files.fileUploadConfirmation.cannotWanZhengRestoreYuanShuXingTiHuan') : tr('files.fileUploadConfirmation.qingHeDuiBenCiTiDeShuXing') }}
    </p>
    <table class="upload-properties">
      <thead>
        <tr>
          <th>{{ tr('files.fileUploadConfirmation.shuXing') }}</th>
          <th>{{ tr('files.fileUploadConfirmation.yuanMuBiao') }}</th>
          <th>{{ tr('files.fileUploadConfirmation.jiXuHouJiangBianCheng') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="row in rows" :key="row.label" :class="{ changed: row.before !== row.after }">
          <th>{{ row.label }}</th>
          <td>{{ row.before }}</td>
          <td>{{ row.after }}</td>
        </tr>
      </tbody>
    </table>
    <details class="upload-explanation">
      <summary>{{ tr('files.fileUploadConfirmation.cannotHeShiDeFileShuXing') }}</summary>
      <p>{{ tr('files.fileUploadConfirmation.sftpCannotHeShiAclKuoJieGuanXi') }}</p>
    </details>
    <p>{{ tr('files.fileUploadConfirmation.cancelJiangBaoLiuYuanFileLinShiFile') }}</p>
    <template #footer>
      <el-button :disabled="busy" @click="emit('cancel')">{{ tr('files.fileUploadConfirmation.cancelShangChuan') }}</el-button>
      <el-button type="danger" :loading="busy" @click="emit('confirm')">{{ tr('files.fileUploadConfirmation.anZheXieShuXingTiHuan') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.upload-target {
  overflow-wrap: anywhere;
  font-weight: 600;
}
.upload-explanation {
  margin: 16px 0;
  color: var(--oc-secondary);
  line-height: 1.6;
}
.upload-properties {
  width: 100%;
  border-collapse: collapse;
  table-layout: fixed;
}
.upload-properties th,
.upload-properties td {
  padding: 10px 8px;
  border-bottom: 1px solid var(--oc-border);
  text-align: left;
  vertical-align: top;
  white-space: pre-line;
  overflow-wrap: anywhere;
}
.upload-properties th:first-child {
  width: 25%;
}
.upload-properties thead {
  color: var(--oc-secondary);
}
.upload-properties .changed td {
  color: #e5b364;
}
</style>
