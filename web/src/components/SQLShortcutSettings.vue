<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref, watch } from 'vue'
import { loadSQLShortcut, recordedSQLShortcut, saveSQLShortcut, sqlShortcutLoadError, useSQLShortcut } from '@/sqlShortcut'
import { formError } from '@/utils/forms'
import { useAlertDialog } from '@/utils/dialogs'

const current = useSQLShortcut()
const draft = ref({ ...current.value.format_shortcut })
const version = ref(current.value.version)
const saving = ref(false)
const alertDialog = useAlertDialog()
const reloading = ref(false)
const conflict = ref(false)
const platforms = [
  { key: 'windows_linux', label: 'Windows / Linux' },
  { key: 'mac', label: 'macOS' },
] as const
type Platform = typeof platforms[number]['key']
const recording = ref<Platform>()
const captureError = ref('')
let altGraphHeld = false
const dirty = computed(() => JSON.stringify(draft.value) !== JSON.stringify(current.value.format_shortcut))
watch(current, (value, previous) => {
  if (!previous || JSON.stringify(draft.value) === JSON.stringify(previous.format_shortcut)) {
    draft.value = { ...value.format_shortcut }
    version.value = value.version
  }
}, { immediate: true })

function cancelRecording(platform = recording.value) {
  if (recording.value !== platform) return
  recording.value = undefined
  captureError.value = ''
  altGraphHeld = false
}

function toggleRecording(platform: Platform, event: MouseEvent) {
  if (recording.value === platform) {
    cancelRecording(platform)
    return
  }
  const button = event.currentTarget as HTMLButtonElement
  button.focus({ preventScroll: true })
  captureError.value = ''
  recording.value = platform
}

function recordShortcut(platform: Platform, event: KeyboardEvent) {
  if (recording.value !== platform || event.key === 'Tab' || event.isComposing) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    cancelRecording(platform)
    return
  }
  // AltGraph's modifier flag can also mean an ordinary Ctrl+Alt or Option.
  if (event.key === 'AltGraph') altGraphHeld = true
  if (['Control', 'Shift', 'Alt', 'AltGraph', 'Meta', 'OS'].includes(event.key)) return

  const binding = altGraphHeld ? undefined : recordedSQLShortcut(event, platform === 'mac')
  if (!binding) {
    // Prevent the recorder button's own keyboard activation without taking
    // over reserved browser combinations or focus navigation.
    if ((event.key === 'Enter' || event.key === ' ') && !event.ctrlKey && !event.altKey && !event.metaKey) {
      event.preventDefault()
    }
    captureError.value = platform === 'windows_linux' && (event.metaKey || event.getModifierState('OS'))
      ? tr('database.sqlShortcutSettings.windowsLinuxKuaiJieJianBuSuperHuoCmd')
      : tr('database.sqlShortcutSettings.qingAnZhiChiDeXiuZuHeUnavailable')
    return
  }
  event.preventDefault()
  event.stopPropagation()
  if (event.repeat) return
  draft.value[platform] = binding
  cancelRecording(platform)
}

function releaseShortcutModifier(event: KeyboardEvent) {
  if (event.key === 'AltGraph' || event.code === 'AltRight') altGraphHeld = false
}

async function reload() {
  if (reloading.value) return
  cancelRecording()
  reloading.value = true
  try {
    const value = await loadSQLShortcut()
    draft.value = { ...value.format_shortcut }
    version.value = value.version
    conflict.value = false
  } catch (cause) {
    void alertDialog(formError(cause, tr('database.sqlShortcutSettings.cannotReadKuaiJieJianSettings')), tr('database.sqlShortcutSettings.againJiaZaiSqlKuaiJieJian'))
  } finally {
    reloading.value = false
  }
}

const saveConfirmed = ref(false)

async function save() {
  if (saving.value || !dirty.value || conflict.value || sqlShortcutLoadError.value) return
  cancelRecording()
  saving.value = true
  saveConfirmed.value = false
  try {
    const value = await saveSQLShortcut({ format_shortcut: draft.value, version: version.value })
    draft.value = { ...value.format_shortcut }
    version.value = value.version
    saveConfirmed.value = true
  } catch (cause) {
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    void alertDialog(formError(cause), tr('database.sqlShortcutSettings.saveSqlKuaiJieJian'))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="sql-shortcut-settings" aria-labelledby="sql-shortcut-title">
    <h3 id="sql-shortcut-title">{{ tr('database.sqlShortcutSettings.sqlEditQi') }}</h3>
    <el-form label-position="top" :disabled="saving" @submit.prevent="save">
      <el-form-item v-for="platform in platforms" :key="platform.key" :label="tr('database.sqlShortcutSettings.formatHuaKuaiJieJian', { label: platform.label })">
        <div class="shortcut-recorder">
          <button
            type="button"
            class="shortcut-key"
            :aria-label="tr('database.sqlShortcutSettings.formatHuaKuaiJieJianLabelKey', { label: platform.label, key: draft[platform.key] })"
            :aria-pressed="recording === platform.key"
            :disabled="saving"
            @click="toggleRecording(platform.key, $event)"
            @keydown="recordShortcut(platform.key, $event)"
            @keyup="releaseShortcutModifier"
            @blur="cancelRecording(platform.key)"
          >
            {{ recording === platform.key ? tr('database.sqlShortcutSettings.anXiaXinDeZuHeJian') : draft[platform.key] }}
          </button>
          <p v-if="recording === platform.key" class="shortcut-hint" role="status">
            <span v-if="captureError" class="shortcut-capture-error">{{ captureError }} </span>
            <template v-else-if="platform.key === 'mac'">{{ tr('database.sqlShortcutSettings.shiYongWindowsLinuxJianPanLuWeiCmd') }} </template>
            <span>{{ tr('database.sqlShortcutSettings.escCancel') }}</span>
          </p>
        </div>
      </el-form-item>
      <el-button v-if="conflict || sqlShortcutLoadError" :title="sqlShortcutLoadError || tr('database.sqlShortcutSettings.settingsYiUpdate')" :loading="reloading" :aria-busy="reloading" class="shortcut-action oc-stable-loading" @click="reload">{{ tr('database.sqlShortcutSettings.reload') }}</el-button>
      <el-button v-else native-type="submit" type="primary" class="shortcut-action oc-save-feedback" :loading="saving" :aria-busy="saving" :disabled="!dirty">{{ saveConfirmed && !dirty ? tr('database.sqlShortcutSettings.saved') : tr('database.sqlShortcutSettings.save') }}</el-button>
      <span class="oc-visually-hidden" role="status">{{ sqlShortcutLoadError }}</span>
      <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('database.sqlShortcutSettings.sqlKuaiJieJianSaved') : '' }}</span>
    </el-form>
  </section>
</template>

<style scoped>
.sql-shortcut-settings {
  max-width: 520px;
  margin-top: 32px;
}

h3 {
  margin: 0 0 20px;
  color: var(--oc-text);
  font-size: 14px;
  font-weight: 600;
}

.el-button.shortcut-action {
  min-width: 7em;
}

.shortcut-recorder {
  display: grid;
  justify-items: start;
  gap: 6px;
}

.shortcut-key {
  min-height: 32px;
  padding: 4px 12px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  background: var(--oc-button-bg);
  color: var(--oc-text);
  font: inherit;
  line-height: 1.4;
  cursor: pointer;
}

.shortcut-key:not(:disabled):hover {
  background: var(--oc-button-hover-bg);
}

.shortcut-key[aria-pressed='true'] {
  border-color: var(--oc-primary);
}

.shortcut-key:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 2px;
}

.shortcut-key:disabled {
  background: var(--oc-button-disabled-bg);
  color: var(--oc-button-disabled-ink);
  cursor: default;
}

.shortcut-hint {
  margin: 0;
  color: var(--oc-secondary);
  font-size: 12px;
  line-height: 1.5;
}

.shortcut-capture-error {
  color: var(--oc-danger-ink);
}
</style>
