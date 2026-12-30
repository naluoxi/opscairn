<script setup lang="ts">
import { computed, onMounted, onScopeDispose, ref } from 'vue'
import { aiLibraryApi, type LibraryLimits } from '@/apis/aiLibrary'
import { tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { libraryError } from '@/ai/library'
import { capacityDraft, parseCapacity } from '@/capacity'
import CapacityInput from './CapacityInput.vue'
import CollectionState from './CollectionState.vue'

const current = ref<LibraryLimits>()
const loading = ref(false)
const saving = ref(false)
const saved = ref(false)
const error = ref('')
const max = ref(capacityDraft('0'))
const quota = ref(capacityDraft('0'))
const days = ref<number>()
const maxBytes = computed(() => Number(parseCapacity(max.value.amount, max.value.unit)))
const quotaBytes = computed(() => Number(parseCapacity(quota.value.amount, quota.value.unit)))
const invalidMax = computed(() => !(maxBytes.value >= 1024 ** 2 && maxBytes.value <= 1024 ** 3))
const invalidQuota = computed(() => !(quotaBytes.value >= 1024 ** 2 && quotaBytes.value <= 1024 ** 4))
const dirty = computed(() => !!current.value && (maxBytes.value !== current.value.max_bytes ||
  quotaBytes.value !== current.value.quota_bytes || days.value !== current.value.retention_days))
useSettingsDraft(() => dirty.value, () => saving.value)
let feedback: ReturnType<typeof setTimeout> | undefined
onScopeDispose(() => clearTimeout(feedback))

function reset(value: LibraryLimits) {
  current.value = value
  max.value = capacityDraft(String(value.max_bytes))
  quota.value = capacityDraft(String(value.quota_bytes))
  days.value = value.retention_days
  error.value = ''
}
async function load() {
  loading.value = true
  try { reset(await aiLibraryApi.settings()) }
  catch (cause) { error.value = libraryError(cause) }
  finally { loading.value = false }
}
onMounted(load)

async function save() {
  if (invalidMax.value || invalidQuota.value || days.value == null || saving.value || !dirty.value) return
  saving.value = true
  saved.value = false
  clearTimeout(feedback)
  try {
    reset(await aiLibraryApi.save({ max_bytes: maxBytes.value, quota_bytes: quotaBytes.value, retention_days: days.value }))
    saved.value = true
    feedback = setTimeout(() => { saved.value = false }, 1500)
  } catch (cause) { error.value = libraryError(cause) }
  finally { saving.value = false }
}
</script>

<template>
  <CollectionState :loading="loading" :error="current ? '' : error" :count="current ? 1 : 0" @retry="load">
    <el-form v-if="current" label-position="top" class="limits" :disabled="saving" @submit.prevent="save">
      <el-form-item :label="tr('ai.library.max')">
        <CapacityInput v-model:amount="max.amount" v-model:unit="max.unit" :label="tr('ai.library.max')" />
        <p v-if="invalidMax" class="invalid" role="alert">1 MiB – 1 GiB</p>
      </el-form-item>
      <el-form-item :label="tr('ai.library.quota')">
        <CapacityInput v-model:amount="quota.amount" v-model:unit="quota.unit" :label="tr('ai.library.quota')" />
        <p v-if="invalidQuota" class="invalid" role="alert">1 MiB – 1 TiB</p>
        <p>{{ tr('ai.library.independent') }}</p>
      </el-form-item>
      <el-form-item :label="tr('ai.library.retention')">
        <el-input-number v-model="days" :precision="0" :min="0" :max="36500" :controls="false" />
        <p>{{ tr('ai.library.forever') }}</p>
      </el-form-item>
      <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
      <footer class="settings-form-actions">
        <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="saving" :disabled="!dirty || invalidMax || invalidQuota || days == null">
          {{ tr(saved && !dirty ? 'common.feedback.saved' : 'settings.iconServiceSettings.save') }}
        </el-button>
        <el-button v-if="dirty" @click="reset(current)">{{ tr('common.confirmDialog.cancel') }}</el-button>
      </footer>
    </el-form>
  </CollectionState>
</template>

<style scoped>
.limits { max-width: 560px; }
.capacity-input { max-width: 320px; }
.el-form-item p.invalid { color: var(--el-color-danger); }
.el-form-item p { width: 100%; margin: 7px 0 0; line-height: 1.6; font-size: 13px; color: var(--oc-secondary); }
</style>
