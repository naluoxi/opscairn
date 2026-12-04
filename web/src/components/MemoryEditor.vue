<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { reactive, ref, watch } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import type { FormInstance, FormRules } from 'element-plus'
import type { Host } from '@/apis/types'
import { memoryApi, type MemoryEntry, type MemoryInput, type MemoryKind } from '@/apis/memory'
import { useAlertDialog } from '@/utils/dialogs'
import { canDiscard, formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'
import FormDialog from './FormDialog.vue'
import ResourceSelect from './ResourceSelect.vue'

const props = defineProps<{
  modelValue: boolean
  kind: MemoryKind
  hostId?: string
  entry?: MemoryEntry
  hosts: Host[]
}>()
const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  saved: [entry: MemoryEntry]
  uncertain: []
  invalidated: []
}>()
const saving = ref(false)
const alertDialog = useAlertDialog()
const saveError = ref('')
const conflict = ref(false)
const formRef = ref<FormInstance>()
const form = reactive<MemoryInput>({
  kind: props.kind,
  summary: '',
  body: '',
  fact_type: 'fact',
  related_host_ids: [],
})
const draft = useDraft(() => form)
const pending = ref<{ key: string; input: MemoryInput }>()
const unknownResult = ref(false)
const rules: FormRules = {
  summary: [
    requiredText(() => tr('memory.memoryEditor.summary')),
    {
      validator: (_rule, value: string, done) => {
        done(new TextEncoder().encode(value ?? '').length > 1024 ? new Error(tr('memory.memoryEditor.zhaiYaoBuNengChaoGuo1024ZiJie')) : undefined)
      },
      trigger: 'blur',
    },
  ],
  body: [{
    validator: (_rule, value: string, done) => {
      done(new TextEncoder().encode(value ?? '').length > 16 * 1024 ? new Error(tr('memory.memoryEditor.zhengWenBuNengChaoGuo16Kib')) : undefined)
    },
    trigger: 'blur',
  }],
}

function load(entry?: MemoryEntry) {
  Object.assign(form, {
    kind: entry?.kind ?? props.kind,
    host_id: entry?.host_id ?? props.hostId,
    related_host_ids: [...(entry?.related_host_ids ?? [])],
    summary: entry?.summary ?? '',
    body: entry?.body ?? '',
    fact_type: entry?.fact_type ?? 'fact',
    version: entry?.version,
  })
  saveError.value = ''
  conflict.value = false
  pending.value = undefined
  unknownResult.value = false
  draft.capture()
}

watch(() => props.modelValue, (open) => {
  if (open) load(props.entry)
})

onBeforeRouteLeave(() => canDiscard(props.modelValue && draft.dirty.value, saving.value))

async function reloadLatest() {
  if (!props.entry || saving.value || !(await canDiscard(draft.dirty.value))) return
  saving.value = true
  try {
    load(await memoryApi.read(props.entry.id))
  } catch (error) {
    saveError.value = formError(error, tr('memory.memoryEditor.memoryLoadFailed'))
    invalidate(error)
  } finally {
    saving.value = false
  }
}

function invalidate(error: unknown) {
  const status = (error as { response?: { status?: number } }).response?.status
  if (status === 401 || status === 403 || status === 404) {
    load()
    emit('update:modelValue', false)
    emit('invalidated')
  }
}

async function save() {
  if (saving.value || !(await validateAndFocus(formRef.value))) return
  saveError.value = ''
  conflict.value = false
  if (!unknownResult.value) {
    pending.value = {
      key: crypto.randomUUID(),
      input: { ...form, related_host_ids: [...(form.related_host_ids ?? [])] },
    }
  }
  const attempt = pending.value
  if (!attempt) return
  saving.value = true
  try {
    const result = await memoryApi.save(props.entry?.id, attempt.input, attempt.key)
    pending.value = undefined
    unknownResult.value = false
    draft.capture()
    emit('update:modelValue', false)
    emit('saved', result.entry)
  } catch (error) {
    const status = (error as { response?: { status?: number } }).response?.status
    conflict.value = status === 409
    unknownResult.value = !status || status >= 500
    if (unknownResult.value) {
      void alertDialog(tr('memory.memoryEditor.qingDianJiHeShiSaveBenCiEdit'), tr('memory.memoryEditor.memorySaveResultUnknown'))
      emit('uncertain')
    } else {
      pending.value = undefined
      saveError.value = formError(error)
    }
    invalidate(error)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <FormDialog
    :model-value="modelValue"
    :title="entry ? tr('memory.memoryEditor.editMemory') : tr('memory.memoryEditor.xinJianMemory')"
    width="680px"
    :dirty="draft.dirty.value"
    :busy="saving"
    @update:model-value="emit('update:modelValue', $event)"
    @closed="load()"
  >
    <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
    <el-form
      ref="formRef"
      :model="form"
      :rules="rules"
      label-position="top"
      :disabled="saving || unknownResult"
    >
      <el-form-item :label="tr('memory.memoryEditor.summary')" prop="summary">
        <el-input v-model="form.summary" type="textarea" :rows="2" />
      </el-form-item>
      <el-form-item :label="tr('memory.memoryEditor.zhengWenKeXuan')" prop="body">
        <el-input v-model="form.body" type="textarea" :rows="8" />
      </el-form-item>
      <el-form-item :label="tr('memory.memoryEditor.contentXingZhi')">
        <SegmentedControl
          v-model="form.fact_type"
          class="memory-fact-options"
          :options="[
            { value: 'fact', label: tr('memory.memoryEditor.shiShi') },
            { value: 'historical', label: tr('memory.memoryEditor.liShiJieLun') },
            { value: 'hypothesis', label: tr('memory.memoryEditor.daiVerifyTuiCe') },
          ]"
        />
      </el-form-item>
      <el-form-item v-if="kind !== 'machine'" :label="tr('memory.memoryEditor.guanLianAssetKeXuan')">
        <ResourceSelect v-model="form.related_host_ids" multiple filterable clearable :placeholder="tr('memory.memoryEditor.chooseAsset')">
          <el-option
            v-for="host in hosts"
            :key="host.host_id"
            :value="host.host_id"
            :label="host.name"
          />
        </ResourceSelect>
      </el-form-item>
    </el-form>
    <template #footer="{ close }">
      <el-button :disabled="saving" @click="close">{{ tr('memory.memoryEditor.cancel') }}</el-button>
      <el-button v-if="conflict && entry" :disabled="saving" @click="reloadLatest">{{ tr('memory.memoryEditor.zaiRuZuiXinVersion') }}</el-button>
      <el-button class="memory-save oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" @click="save">
        {{ unknownResult ? tr('memory.memoryEditor.heShiSaveResult') : tr('memory.memoryEditor.save') }}
      </el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.memory-save {
  min-inline-size: calc(6em + 32px);
}

@media (max-width: 600px) {
  .memory-fact-options {
    --segment-inline-padding: 6px;
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    width: 100%;
  }
}
</style>
