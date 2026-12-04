<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, onMounted, ref } from 'vue'
import type { AIModel } from '@/apis/ai'
import { settingsApi, type Setting } from '@/apis/settings'
import CollectionState from '@/components/CollectionState.vue'
import ResourceSelect from '@/components/ResourceSelect.vue'
import { formError } from '@/utils/forms'
import { useAlertDialog } from '@/utils/dialogs'

const reviewModelKey = 'ai.approval_review_model_id'
const setting = ref<Setting>()
const props = defineProps<{ models: AIModel[]; modelsReady: boolean }>()
const selectedModelID = ref('')
const loading = ref(false)
const loadFailed = ref(false)
const saving = ref(false)
const showAlert = useAlertDialog()
const saveConfirmed = ref(false)
const conflict = ref(false)
const reloaded = ref(false)
const enabledModels = computed(() => props.models.filter((model) => model.enabled))
const dirty = computed(() => Boolean(setting.value) && selectedModelID.value !== (setting.value?.value ?? ''))
const selectable = computed(() => !selectedModelID.value || enabledModels.value.some((model) => model.id === selectedModelID.value))
const savedModelLabel = computed(() => modelLabel(setting.value?.value ?? ''))

function modelLabel(id: string): string {
  if (!id) return tr('ai.reviewModelSettings.weiConfig')
  const model = props.models.find((item) => item.id === id)
  return model ? `${model.name}${model.enabled ? '' : tr('ai.reviewModelSettings.yiTingYong')}` : tr('ai.reviewModelSettings.modelUnavailable')
}

function selectModel(value: unknown) {
  saveConfirmed.value = false
  selectedModelID.value = typeof value === 'string' ? value : ''
}

async function reportFailure(message: string, title: string, trigger: Element | null) {
  await nextTick()
  if (trigger instanceof HTMLElement && trigger.isConnected && document.activeElement === document.body) {
    trigger.focus({ preventScroll: true })
  }
  void showAlert(message, title)
}

async function load(keepDraft = false) {
  if (loading.value || saving.value) return
  const trigger = document.activeElement
  loading.value = true
  loadFailed.value = false
  try {
    const settings = await settingsApi.list()
    const current = settings.find((item) => item.key === reviewModelKey)
    if (!current) throw new Error('missing setting')
    setting.value = current
    if (!keepDraft) selectedModelID.value = current.value ?? ''
    conflict.value = false
    reloaded.value = keepDraft
    saveConfirmed.value = false
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
  if (loadFailed.value && setting.value) {
    await reportFailure(tr('ai.reviewModelSettings.currentChooseYiBaoLiuQingAgainJiaZai'), tr('ai.reviewModelSettings.shenChaModelAgainLoadFailed'), trigger)
  }
}

async function save() {
  if (saving.value || loading.value || !props.modelsReady || !setting.value || !dirty.value || !selectable.value || conflict.value) return
  const trigger = document.activeElement
  let failure = ''
  saving.value = true
  saveConfirmed.value = false
  try {
    const saved = await settingsApi.update(reviewModelKey, {
      value: selectedModelID.value || null,
      version: setting.value.version,
    })
    setting.value = saved
    selectedModelID.value = saved.value ?? ''
    reloaded.value = false
    saveConfirmed.value = true
  } catch (error) {
    if ((error as { response?: { status?: number } }).response?.status === 409) {
      conflict.value = true
      failure = tr('ai.reviewModelSettings.settingsYiGengGaiQingAgainHuiBaoLiu')
    } else {
      failure = formError(error)
    }
  } finally {
    saving.value = false
  }
  if (failure) await reportFailure(failure, tr('ai.reviewModelSettings.shenChaModelSaveFailed'), trigger)
}

onMounted(() => load())
</script>

<template>
  <CollectionState
    :loading="loading"
    :error="loadFailed && !setting ? tr('ai.reviewModelSettings.shenChaModelLoadFailed') : ''"
    :count="1"
    @retry="load()"
  >
    <section v-loading="loading && !setting" class="settings-section" aria-labelledby="ai-settings-title" :aria-busy="loading">
      <h3 id="ai-settings-title">{{ tr('ai.reviewModelSettings.shenPi') }}</h3>
      <el-form label-position="top" :disabled="saving || loading || !modelsReady || !setting" @submit.prevent="conflict ? load(true) : save()">
        <el-form-item :label="tr('ai.reviewModelSettings.shenChaModel')">
          <ResourceSelect
            :model-value="selectedModelID"
            clearable
            filterable
            :placeholder="tr('ai.reviewModelSettings.weiConfig')"
            :no-data-text="tr('ai.reviewModelSettings.zanWuEnableModel')"
            :aria-label="tr('ai.reviewModelSettings.shenChaModel')"
            @update:model-value="selectModel"
          >
            <el-option v-if="!selectable" :value="selectedModelID" :label="modelLabel(selectedModelID)" disabled />
            <el-option v-for="model in enabledModels" :key="model.id" :value="model.id" :label="model.name" />
          </ResourceSelect>
          <p v-if="setting && !selectedModelID" class="settings-hint">{{ tr('ai.reviewModelSettings.weiConfigShiXuRenGongPiZhun') }}</p>
        </el-form-item>
        <div class="review-actions">
          <el-button
            native-type="submit"
            type="primary"
            class="oc-stable-loading"
            :loading="saving || (conflict && loading)"
            :aria-busy="saving || (conflict && loading)"
            :disabled="!conflict && (!dirty || !selectable)"
          >
            <span class="review-action-label">{{ conflict ? tr('ai.reviewModelSettings.reload') : saveConfirmed && !dirty ? tr('ai.reviewModelSettings.saved') : tr('ai.reviewModelSettings.save') }}</span>
          </el-button>
          <span v-if="reloaded && dirty" class="settings-hint latest-setting" role="status" :title="savedModelLabel">
            {{ tr('ai.reviewModelSettings.savedCurrentChooseWeiSave', { savedModelLabel }) }}
          </span>
          <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('ai.reviewModelSettings.shenChaModelSaved') : '' }}</span>
        </div>
      </el-form>
    </section>
  </CollectionState>
</template>

<style scoped>
.settings-section {
  max-width: 520px;
  margin-top: 32px;
}

@media (min-width: 901px) {
  /* The filter input occupies 24px plus the picker's vertical padding. */
  .settings-section :deep(.el-select__wrapper) {
    min-height: 36px;
  }
}

.settings-section h3 {
  margin: 0 0 20px;
  color: var(--oc-text);
  font-size: 14px;
  font-weight: 600;
}

.settings-hint {
  margin: 8px 0 0;
  color: var(--oc-muted);
  font-size: 12px;
  line-height: 1.6;
}

.review-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.review-action-label {
  min-inline-size: 4em;
}

.latest-setting {
  margin: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
