<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, reactive, ref } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { settingsApi, type Setting } from '@/apis/settings'
import { bytes } from '@/apis/monitoring'
import { capacityDraft, capacitySettingDirty, parseCapacity, type CapacityDraft } from '@/capacity'
import { formError, validateAndFocus } from '@/utils/forms'
import CapacityInput from './CapacityInput.vue'
import CollectionState from './CollectionState.vue'

const settingKey = 'personal_space.default_capacity_bytes'
const setting = ref<Setting<string>>()
const form = reactive<CapacityDraft>({ amount: '', unit: 'GiB' })
const formRef = ref<FormInstance>()
const loading = ref(false)
const loadFailed = ref(false)
const saving = ref(false)
const saveError = ref('')
const conflict = ref(false)
const reloaded = ref(false)
const dirty = computed(() => capacitySettingDirty(setting.value, form))
const rules: FormRules = {
  amount: [{ validator: (_rule, _value, callback) => {
    callback(parseCapacity(form.amount, form.unit) ? undefined : new Error(tr('personal-space.personalSpaceSettings.enterZhengShuZuiDuo6GeZiJie')))
  }, trigger: 'blur' }],
}

async function load(keepDraft = false) {
  if (loading.value || saving.value) return
  loading.value = true
  loadFailed.value = false
  try {
    const current = (await settingsApi.list()).find((item) => item.key === settingKey)
    if (!current || typeof current.value !== 'string' || !/^[1-9]\d*$/.test(current.value)) throw new Error('invalid capacity setting')
    setting.value = { ...current, value: current.value }
    if (!keepDraft) Object.assign(form, capacityDraft(current.value))
    conflict.value = false
    reloaded.value = keepDraft
    saveError.value = ''
  } catch (error) {
    loadFailed.value = true
    if (setting.value) saveError.value = formError(error, tr('personal-space.personalSpaceSettings.againLoadFailedCurrentInputYiBaoLiu'))
  } finally {
    loading.value = false
  }
}

const saveConfirmed = ref(false)

async function save() {
  if (saving.value || loading.value || !setting.value || !dirty.value || conflict.value || !await validateAndFocus(formRef.value)) return
  const capacity = parseCapacity(form.amount, form.unit)
  if (!capacity) return
  saving.value = true
  saveError.value = ''
  saveConfirmed.value = false
  try {
    const saved = await settingsApi.update(settingKey, { value: capacity, version: setting.value.version })
    setting.value = saved
    Object.assign(form, capacityDraft(saved.value))
    reloaded.value = false
    saveConfirmed.value = true
  } catch (error) {
    conflict.value = (error as { response?: { status?: number } }).response?.status === 409
    saveError.value = conflict.value ? tr('personal-space.personalSpaceSettings.defaultEDuYiGengGaiYiBaoLiu') : formError(error)
  } finally {
    saving.value = false
  }
}

onMounted(() => load())
</script>

<template>
  <section class="personal-space-settings" :aria-label="tr('personal-space.personalSpaceSettings.personalSpace')">
    <CollectionState :loading="loading" :error="loadFailed && !setting ? tr('personal-space.personalSpaceSettings.defaultEDuLoadFailed') : ''" :count="1" @retry="load()">
      <el-form ref="formRef" v-loading="loading" :model="form" :rules="rules" label-position="top" :disabled="saving || loading || !setting" @submit.prevent="save">
        <el-form-item :label="tr('personal-space.personalSpaceSettings.defaultRongLiangEDu')" prop="amount">
          <CapacityInput v-model:amount="form.amount" v-model:unit="form.unit" :label="tr('personal-space.personalSpaceSettings.defaultRongLiangEDu')" />
        </el-form-item>
        <div v-if="saveError" class="setting-error" role="alert">
          <span>{{ saveError }}</span>
          <el-button v-if="conflict" link type="primary" :loading="loading" @click="load(true)">{{ tr('personal-space.personalSpaceSettings.reload') }}</el-button>
        </div>
        <p v-if="reloaded && dirty && setting" class="latest-setting" role="status">{{ tr('personal-space.personalSpaceSettings.currentDefaultEDu', { bytes: bytes(setting.value) }) }}</p>
        <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="saving" :aria-busy="saving" :disabled="!dirty || conflict || loading">{{ saveConfirmed && !dirty ? tr('personal-space.personalSpaceSettings.saved') : tr('personal-space.personalSpaceSettings.save') }}</el-button>
        <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('personal-space.personalSpaceSettings.defaultEDuSaved') : '' }}</span>
      </el-form>
    </CollectionState>
  </section>
</template>

<style scoped>
.personal-space-settings {
  max-width: 520px;
}


.setting-error {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 16px;
  color: var(--el-color-danger);
}

.latest-setting {
  margin: 0 0 16px;
  color: var(--oc-secondary);
}
</style>
