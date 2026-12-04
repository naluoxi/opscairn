<script setup lang="ts">
import { punctuation, tr } from '@/i18n'
import { computed, ref, watch } from 'vue'
import FormDialog from './FormDialog.vue'
import { formatPermissions, parsePermissions, permissionSpecialLabels } from '@/filePermissions'

const props = defineProps<{
  modelValue: boolean
  path: string
  permissions: number
  busy?: boolean
  error?: string
  unavailable?: string
}>()
const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  save: [permissions: number]
}>()
const original = ref(props.permissions)
const mode = ref(props.permissions)
const octal = ref(formatPermissions(props.permissions))
const parsed = computed(() => parsePermissions(octal.value, original.value))
const dirty = computed(() => parsed.value === undefined || parsed.value !== original.value)
const special = computed(() => permissionSpecialLabels(original.value))
const rows = [
  { get label() { return tr('files.filePermissions.suoYouZhe') }, bits: [0o400, 0o200, 0o100] },
  { get label() { return tr('files.filePermissions.userZu') }, bits: [0o040, 0o020, 0o010] },
  { get label() { return tr('files.filePermissions.qiTaUser') }, bits: [0o004, 0o002, 0o001] },
]
const columns = computed(() => [tr('files.filePermissions.du'), tr('files.filePermissions.xie'), tr('files.filePermissions.execute')])

watch(() => props.modelValue, (open) => {
  if (!open) return
  original.value = props.permissions
  mode.value = props.permissions
  octal.value = formatPermissions(props.permissions)
})

function toggle(bit: number, checked: boolean) {
  if (props.busy || props.unavailable) return
  mode.value = checked ? mode.value | bit : mode.value & ~bit
  octal.value = formatPermissions(mode.value)
}

function updateOctal(value: string) {
  octal.value = value
  const next = parsePermissions(value, original.value)
  if (next !== undefined) mode.value = next
}

function save() {
  if (props.busy || props.unavailable || !dirty.value || parsed.value === undefined) return
  emit('save', parsed.value)
}
</script>

<template>
  <FormDialog
    append-to-body
    :model-value="modelValue"
    :title="tr('files.filePermissions.editPermission')"
    width="460px"
    :dirty="dirty"
    :busy="busy"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="permission-path">{{ path }}</div>
    <el-alert v-if="unavailable" :title="unavailable" type="warning" :closable="false" />
    <div class="permission-grid" role="group" :aria-label="tr('files.filePermissions.filePermissionJiuGongGe')">
      <span />
      <span v-for="column in columns" :key="column" class="permission-column">{{ column }}</span>
      <template v-for="row in rows" :key="row.label">
        <span class="permission-row">{{ row.label }}</span>
        <el-checkbox
          v-for="(bit, index) in row.bits"
          :key="bit"
          :aria-label="`${row.label}${columns[index]}`"
          :model-value="Boolean(mode & bit)"
          :disabled="busy || Boolean(unavailable)"
          @change="toggle(bit, Boolean($event))"
        />
      </template>
    </div>
    <div v-if="special.length" class="permission-special">{{ tr('files.filePermissions.teShuWeiBaoLiu', { items: special.join(punctuation.list) }) }}</div>
    <el-form label-position="top" @submit.prevent="save">
      <el-form-item :label="tr('files.filePermissions.baJinZhiPermission')" :error="parsed === undefined ? tr('files.filePermissions.enterSanWeiPermissionHuoBaoSiWeiPermission') : ''">
        <el-input
          :model-value="octal"
          :aria-label="tr('files.filePermissions.baJinZhiPermission')"
          maxlength="4"
          :disabled="busy || Boolean(unavailable)"
          @update:model-value="updateOctal"
          @blur="parsed !== undefined && (octal = formatPermissions(parsed))"
        />
      </el-form-item>
    </el-form>
    <div class="permission-change">
      <span>{{ tr('files.filePermissions.yuanPermission') }} <code>{{ formatPermissions(original) }}</code></span>
      <span>{{ tr('files.filePermissions.xinPermission') }} <code>{{ parsed === undefined ? '—' : formatPermissions(parsed) }}</code></span>
    </div>
    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <template #footer="{ close }">
      <el-button :disabled="busy" @click="close">{{ tr('files.filePermissions.cancel') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :loading="busy" :aria-busy="busy" :disabled="!dirty || parsed === undefined || Boolean(unavailable)" @click="save">{{ tr('files.filePermissions.savePermission') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.permission-path {
  margin-bottom: 20px;
  overflow-wrap: anywhere;
  color: var(--oc-text);
}

.permission-grid {
  display: grid;
  grid-template-columns: minmax(88px, 1fr) repeat(3, minmax(40px, 64px));
  align-items: center;
  gap: 8px;
  margin-bottom: 20px;
}

.permission-column,
.permission-grid :deep(.el-checkbox) {
  justify-self: center;
}

.permission-row {
  color: var(--oc-text);
}

.permission-special {
  margin-bottom: 16px;
  color: var(--oc-secondary);
}

.permission-change {
  display: flex;
  flex-wrap: wrap;
  gap: 24px;
  margin: 16px 0;
}

.permission-change code {
  margin-left: 8px;
}
</style>
