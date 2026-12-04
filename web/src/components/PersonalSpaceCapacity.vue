<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { personalSpaceApi, type PersonalSpaceStatus } from '@/apis/personalSpace'
import { bytes } from '@/apis/monitoring'
import { capacityDraft, parseCapacity, type CapacityDraft } from '@/capacity'
import { useAuth } from '@/stores/auth'
import { formError, useDraft, validateAndFocus } from '@/utils/forms'
import FormDialog from './FormDialog.vue'
import CollectionState from './CollectionState.vue'
import CapacityInput from './CapacityInput.vue'

const props = defineProps<{ modelValue: boolean; userId?: string; username?: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean]; saved: [] }>()
const status = ref<PersonalSpaceStatus>()
const loading = ref(false)
const saving = ref(false)
const loadError = ref('')
const saveError = ref('')
const formRef = ref<FormInstance>()
const form = reactive<CapacityDraft & { source: 'default' | 'override' }>({ amount: '', unit: 'GiB', source: 'default' })
const draft = useDraft(() => form.source === 'default' ? { source: 'default' } : form)
const { user } = useAuth()
const canManage = computed(() => user.value?.role === 'admin' && user.value.id !== '0' && status.value?.can_manage_capacity)
const title = computed(() => props.username ? tr('personal-space.personalSpaceCapacity.rongLiangEDu', { username: props.username }) : tr('personal-space.personalSpaceCapacity.rongLiangEDu2'))
let request: AbortController | undefined
let loadVersion = 0
const rules: FormRules = {
  amount: [{ validator: (_rule, _value, callback) => {
    callback(form.source === 'default' || parseCapacity(form.amount, form.unit) ? undefined : new Error(tr('personal-space.personalSpaceCapacity.enterZhengShuZuiDuo6GeZiJie')))
  }, trigger: 'blur' }],
}

async function load() {
  request?.abort()
  const activeRequest = new AbortController()
  request = activeRequest
  const version = ++loadVersion
  loading.value = true
  loadError.value = ''
  saveError.value = ''
  status.value = undefined
  try {
    const result = await personalSpaceApi.status(props.userId, activeRequest.signal)
    if (!props.modelValue || version !== loadVersion) return
    status.value = result
    Object.assign(form, capacityDraft(result.capacity_override_bytes ?? result.configured_capacity_bytes), { source: result.capacity_source })
    draft.capture()
  } catch (error) {
    if (!activeRequest.signal.aborted && version === loadVersion) loadError.value = formError(error, tr('personal-space.personalSpaceCapacity.eDuLoadFailed'))
  } finally {
    if (version === loadVersion) loading.value = false
  }
}

async function save() {
  if (saving.value || !draft.dirty.value || !canManage.value || !await validateAndFocus(formRef.value)) return
  const source = form.source
  const capacity = parseCapacity(form.amount, form.unit)
  const userId = props.userId
  if (source === 'override' && !capacity) return
  saving.value = true
  saveError.value = ''
  try {
    if (source === 'default') await personalSpaceApi.resetCapacity(userId)
    else await personalSpaceApi.setCapacity(capacity!, userId)
    emit('update:modelValue', false)
    emit('saved')
  } catch (error) {
    saveError.value = formError(error, tr('personal-space.personalSpaceCapacity.eDuEditResultWeiConfirmReadHeShi'))
  } finally {
    saving.value = false
  }
}

watch(() => props.modelValue, (open) => {
  if (open) void load()
  else {
    request?.abort()
    loadVersion++
  }
}, { immediate: true })
onUnmounted(() => request?.abort())
</script>

<template>
  <FormDialog :model-value="modelValue" :title="title" width="460px" :dirty="!!status && draft.dirty.value" :busy="saving" @update:model-value="emit('update:modelValue', $event)">
    <CollectionState :loading="loading" :error="loadError" :unavailable="status && !status.enabled ? tr('personal-space.personalSpaceCapacity.geRenSpaceWeiEnable') : ''" :count="1" @retry="load">
      <div v-loading="loading" class="capacity-form">
        <template v-if="status">
          <p class="capacity-used">{{ tr('personal-space.personalSpaceCapacity.quanJuDefaultYiYong', { bytes: bytes(status.default_capacity_bytes), bytes2: bytes(status.used_bytes) }) }}</p>
          <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
          <el-form ref="formRef" :model="form" :rules="rules" label-position="top" :disabled="saving || !canManage" @submit.prevent="save">
            <el-form-item :label="tr('personal-space.personalSpaceCapacity.eDuSettings')">
              <SegmentedControl
                v-model="form.source"
                :aria-label="tr('personal-space.personalSpaceCapacity.eDuSettings')"
                :options="[
                  { value: 'default', label: tr('personal-space.personalSpaceCapacity.shiYongDefaultEDu') },
                  { value: 'override', label: tr('personal-space.personalSpaceCapacity.danDuSettings') },
                ]"
              />
            </el-form-item>
            <el-form-item v-if="form.source === 'override'" :label="tr('personal-space.personalSpaceCapacity.rongLiangEDu2')" prop="amount">
              <CapacityInput v-model:amount="form.amount" v-model:unit="form.unit" />
            </el-form-item>
          </el-form>
        </template>
      </div>
    </CollectionState>
    <template #footer="{ close }">
      <el-button :disabled="saving" @click="close">{{ tr('personal-space.personalSpaceCapacity.close') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :disabled="loading || !canManage || !draft.dirty.value" :loading="saving" :aria-busy="saving" @click="save">{{ tr('personal-space.personalSpaceCapacity.save') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.capacity-form {
  min-height: 120px;
}

.capacity-used {
  margin: 0 0 20px;
  color: var(--oc-secondary);
  font-variant-numeric: tabular-nums;
}
</style>
