<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { isCancel } from 'axios'
import type { FormInstance, FormRules } from 'element-plus'
import { loadWatermark, saveWatermark } from '@/stores/appearance'
import { formError, validateAndFocus } from '@/utils/forms'

const draft = reactive({ enabled: false, text: '', gap_x: 160, gap_y: 120, angle: -22 })
const formRef = ref<FormInstance>()
const version = ref('0')
const saved = ref('')
const ready = ref(false)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const conflict = ref(false)
const dirty = computed(() => ready.value && JSON.stringify(draft) !== saved.value)
const rules: FormRules = {
  text: [{ validator: (_rule, value: string, done) => {
    const valid = Array.from(value).length <= 120 && new TextEncoder().encode(value).length <= 512
      && !/[\u0000-\u001f\u007f-\u009f\u2028\u2029]/.test(value)
    done(valid ? undefined : new Error(tr('appearance.watermarkSettings.wenZiXuWeiDanXing512ZiJie')))
  }, trigger: 'blur' }],
  gap_x: [{ type: 'integer', required: true, min: 0, max: 500, get message() { return tr('appearance.watermarkSettings.jianJuXuWei0500DeZhengShu') }, trigger: 'blur' }],
  gap_y: [{ type: 'integer', required: true, min: 0, max: 500, get message() { return tr('appearance.watermarkSettings.jianJuXuWei0500DeZhengShu') }, trigger: 'blur' }],
  angle: [{ type: 'integer', required: true, min: -90, max: 90, get message() { return tr('appearance.watermarkSettings.jiaoDuXuWei9090DeZhengShu') }, trigger: 'blur' }],
}
let disposed = false

async function reload() {
  if (loading.value || saving.value) return
  loading.value = true
  error.value = ''
  try {
    const current = await loadWatermark()
    if (disposed) return
    Object.assign(draft, current.value)
    version.value = current.version
    saved.value = JSON.stringify(draft)
    conflict.value = false
    ready.value = true
  } catch (cause) {
    if (!disposed && !isCancel(cause)) error.value = formError(cause, tr('appearance.watermarkSettings.shuiYinSettingsLoadFailedQingZhongShi'))
  } finally {
    if (!disposed) loading.value = false
  }
}

const saveConfirmed = ref(false)

async function save() {
  if (saving.value || loading.value || !ready.value || !dirty.value || conflict.value || !await validateAndFocus(formRef.value)) return
  if (disposed || saving.value) return
  saving.value = true
  error.value = ''
  saveConfirmed.value = false
  try {
    const current = await saveWatermark({ value: { ...draft }, version: version.value })
    if (disposed) return
    Object.assign(draft, current.value)
    version.value = current.version
    saved.value = JSON.stringify(draft)
    saveConfirmed.value = true
  } catch (cause) {
    if (disposed || isCancel(cause)) return
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = conflict.value ? tr('appearance.watermarkSettings.settingsYiGengGaiJiaZaiHuanCurrentInput') : formError(cause)
  } finally {
    if (!disposed) saving.value = false
  }
}

onMounted(reload)
onBeforeUnmount(() => { disposed = true })
</script>

<template>
  <section class="watermark-settings" :aria-label="tr('appearance.watermarkSettings.quanJuShuiYin')" :aria-busy="loading">
    <el-form
      ref="formRef"
      v-loading="loading"
      :model="draft"
      :rules="rules"
      label-position="top"
      :disabled="loading || saving || !ready"
      @submit.prevent="save"
    >
      <el-form-item :label="tr('appearance.watermarkSettings.enableShuiYin')">
        <el-switch v-model="draft.enabled" :aria-label="tr('appearance.watermarkSettings.enableShuiYin')" />
      </el-form-item>
      <el-form-item :label="tr('appearance.watermarkSettings.shuiYinWenZi')" prop="text">
        <el-input v-model="draft.text" :aria-label="tr('appearance.watermarkSettings.shuiYinWenZi')" maxlength="240" />
        <p class="watermark-content-hint">{{ tr('appearance.watermarkSettings.fuJiaWenZiXianShiChengXiaFang') }}</p>
      </el-form-item>
      <div class="watermark-spacing">
        <el-form-item :label="tr('appearance.watermarkSettings.shuiPingJianJuPx')" prop="gap_x">
          <el-input-number v-if="ready" v-model="draft.gap_x" :aria-label="tr('appearance.watermarkSettings.shuiPingJianJu')" :min="0" :max="500" :precision="0" :controls="false" />
        </el-form-item>
        <el-form-item :label="tr('appearance.watermarkSettings.chuiZhiJianJuPx')" prop="gap_y">
          <el-input-number v-if="ready" v-model="draft.gap_y" :aria-label="tr('appearance.watermarkSettings.chuiZhiJianJu')" :min="0" :max="500" :precision="0" :controls="false" />
        </el-form-item>
        <el-form-item :label="tr('appearance.watermarkSettings.xuanZhuanJiaoDu')" prop="angle">
          <el-input-number v-if="ready" v-model="draft.angle" :aria-label="tr('appearance.watermarkSettings.xuanZhuanJiaoDu2')" :min="-90" :max="90" :precision="0" :controls="false" />
        </el-form-item>
      </div>
      <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="saving" :aria-busy="saving" :disabled="!ready || loading || !dirty || conflict">{{ saveConfirmed && !dirty ? tr('appearance.watermarkSettings.saved') : tr('appearance.watermarkSettings.save') }}</el-button>
      <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('appearance.watermarkSettings.shuiYinSettingsSaved') : '' }}</span>
    </el-form>
    <div v-if="error" class="watermark-settings-error" role="alert">
      <span>{{ error }}</span>
      <el-button link type="primary" :disabled="loading || saving" @click="reload">{{ conflict ? tr('appearance.watermarkSettings.jiaZaiSavedSettings') : tr('appearance.watermarkSettings.reload') }}</el-button>
    </div>
  </section>
</template>

<style scoped>
.watermark-settings {
  max-width: 520px;
}


.watermark-content-hint {
  margin: 6px 0 0;
  color: var(--oc-muted);
  font-size: 12px;
}

.watermark-spacing {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
}

.watermark-settings-error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-top: 16px;
  color: var(--el-color-danger);
  font-size: 13px;
}

@media (max-width: 640px) {
  .watermark-spacing {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0 16px;
  }

  .watermark-spacing :deep(.el-input-number) {
    width: 100%;
  }
}
</style>
