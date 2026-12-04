<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useSettingsDraft } from '@/settingsDrafts'
import { isCancel } from 'axios'
import type { FormInstance, FormRules } from 'element-plus'
import { useAuth } from '@/stores/auth'
import { loadPreferences, savePreferences } from '@/stores/appearance'
import { canDiscard, formError, validateAndFocus } from '@/utils/forms'
import { terminalFonts, type TerminalFontFamily } from '@/terminalFonts'

const { user } = useAuth()
const form = reactive<{ size: number | undefined; family: TerminalFontFamily }>({ size: 13, family: 'hack' })
const formRef = ref<FormInstance>()
const savedSize = ref(13)
const savedFamily = ref<TerminalFontFamily>('hack')
const version = ref('0')
const ready = ref(false)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const conflict = ref(false)
const dirty = computed(() => ready.value && (form.size !== savedSize.value || form.family !== savedFamily.value))
const rules: FormRules = {
  size: [{ validator: (_rule, value, done) => {
    done(Number.isInteger(value) && value >= 10 && value <= 32 ? undefined : new Error(tr('workspace.terminalSettings.ziHaoXuWei1032DeZhengShu')))
  }, trigger: 'blur' }],
}
let attempt = 0

async function reload() {
  const current = ++attempt
  loading.value = true
  ready.value = false
  error.value = ''
  try {
    const value = await loadPreferences()
    if (current !== attempt) return
    form.size = value.terminal_font_size
    form.family = value.terminal_font_family
    savedSize.value = value.terminal_font_size
    savedFamily.value = value.terminal_font_family
    version.value = value.version
    conflict.value = false
    ready.value = true
  } catch (cause) {
    if (current === attempt && !isCancel(cause)) error.value = formError(cause, tr('workspace.terminalSettings.terminalSettingsLoadFailedQingZhongShi'))
  } finally {
    if (current === attempt) loading.value = false
  }
}

async function save() {
  const current = attempt
  if (saving.value || loading.value || !ready.value || !dirty.value || conflict.value || !await validateAndFocus(formRef.value)) return
  if (current !== attempt || saving.value) return
  saving.value = true
  error.value = ''
  try {
    const saved = await savePreferences({ terminal_font_family: form.family, terminal_font_size: form.size!, version: version.value })
    if (current !== attempt) return
    form.size = savedSize.value = saved.terminal_font_size
    form.family = savedFamily.value = saved.terminal_font_family
    version.value = saved.version
  } catch (cause) {
    if (current !== attempt || isCancel(cause)) return
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = conflict.value ? tr('workspace.terminalSettings.settingsYiGengGaiJiaZaiHuanCurrentInput') : formError(cause)
  } finally {
    if (current === attempt) saving.value = false
  }
}

async function discardChanges() {
  if (!await canDiscard(dirty.value, saving.value)) return
  form.size = savedSize.value
  form.family = savedFamily.value
  formRef.value?.clearValidate()
}

useSettingsDraft(() => dirty.value, () => saving.value)
watch(() => user.value?.id, (owner) => {
  attempt++
  saving.value = false
  ready.value = false
  if (owner && owner !== '0') void reload()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { attempt++ })
</script>

<template>
  <section class="terminal-settings" :aria-label="tr('workspace.terminalSettings.terminalSettings')">
    <el-form
      ref="formRef"
      v-loading="loading"
      :model="form"
      :rules="rules"
      label-position="top"
      :disabled="!ready || loading || saving"
      @submit.prevent="save"
    >
      <el-form-item :label="tr('workspace.terminalSettings.ziTi')">
        <el-select v-model="form.family" :aria-label="tr('workspace.terminalSettings.terminalZiTi')">
          <el-option v-for="(font, key) in terminalFonts" :key="key" :value="key" :label="font.name" />
        </el-select>
      </el-form-item>
      <el-form-item :label="tr('workspace.terminalSettings.ziHaoPx')" prop="size">
        <el-input-number v-if="ready" v-model="form.size" :aria-label="tr('workspace.terminalSettings.terminalZiHao')" :min="10" :max="32" :precision="0" :controls="false" />
      </el-form-item>
    </el-form>
    <div v-if="error" class="terminal-settings-error" role="alert">
      <span>{{ error }}</span>
      <el-button link type="primary" :disabled="saving || loading" @click="reload">{{ conflict ? tr('workspace.terminalSettings.jiaZaiSavedSettings') : tr('workspace.terminalSettings.reload') }}</el-button>
    </div>
    <footer class="settings-form-actions">
      <el-button :disabled="!ready || loading || saving" @click="Object.assign(form, { size: 13, family: 'hack' })">{{ tr('workspace.terminalSettings.restoreDefaults') }}</el-button>
      <el-button :disabled="!dirty || saving" @click="discardChanges">{{ tr('workspace.terminalSettings.cancel') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" :disabled="!ready || loading || !dirty || conflict" @click="save">{{ tr('workspace.terminalSettings.save') }}</el-button>
    </footer>
  </section>
</template>

<style scoped>
.terminal-settings {
  max-width: 420px;
}


.terminal-settings-error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  color: var(--el-color-danger);
  font-size: 13px;
}
</style>
