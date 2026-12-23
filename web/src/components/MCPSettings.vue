<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { mcpApi, type MCPSettings } from '@/apis/mcp'
import { tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog } from '@/utils/dialogs'
import { mcpOrigin } from '@/utils/mcp'
import AppIcon from './AppIcon.vue'
import MCPCIMDProxy from './MCPCIMDProxy.vue'
import MCPSetup from './MCPSetup.vue'

const saved = ref<MCPSettings>()
const origin = ref('')
const enabled = ref(false)
const loading = ref(false)
const saving = ref(false)
const confirmed = ref(false)
const reloadRequired = ref(false)
const error = ref('')
const normalized = computed(() => mcpOrigin(origin.value))
const invalid = computed(() => !normalized.value && (enabled.value || Boolean(origin.value.trim())))
const dirty = computed(() => !!saved.value && (enabled.value !== saved.value.enabled
  || (normalized.value || origin.value.trim()) !== saved.value.origin))
useSettingsDraft(() => dirty.value, () => saving.value)

watch([origin, enabled], () => {
  confirmed.value = false
  if (!reloadRequired.value) error.value = ''
}, { flush: 'sync' })
watch(confirmed, (value, _, onCleanup) => {
  if (!value) return
  const timer = setTimeout(() => { confirmed.value = false }, 1500)
  onCleanup(() => clearTimeout(timer))
})

function apply(settings: MCPSettings) {
  const changed = saved.value && settings.version !== saved.value.version
  saved.value = settings
  origin.value = settings.origin
  enabled.value = settings.enabled
  reloadRequired.value = false
  if (changed) window.dispatchEvent(new Event('opscairn:mcp-updated'))
}

async function load() {
  if (loading.value || saving.value) return
  loading.value = true
  error.value = ''
  try {
    apply(await mcpApi.settings())
  } catch {
    error.value = tr('common.forms.requestFailed')
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!saved.value || !dirty.value || invalid.value || reloadRequired.value || loading.value || saving.value) return
  const input = { version: saved.value.version, origin: normalized.value, enabled: enabled.value }
  if (saved.value.enabled) {
    try {
      await confirmDialog(tr('settings.mcp.revokeAll'), tr('settings.mcp.confirmChange'), {
        type: 'warning', tone: 'danger', confirmButtonText: tr('settings.iconServiceSettings.save'),
      })
    } catch { return }
  }
  saving.value = true
  error.value = ''
  try {
    apply(await mcpApi.save(input))
    confirmed.value = true
  } catch (cause) {
    const response = (cause as { response?: { status: number; data?: { code?: string } } }).response
    reloadRequired.value = !response || response.status === 409 || response.status >= 500
    if (response?.status === 409) error.value = tr('settings.mcp.conflict')
    else if (response?.data?.code === 'invalid_origin') error.value = tr('settings.mcp.invalidOrigin')
    else error.value = reloadRequired.value ? tr('common.forms.unknownOutcome') : tr('common.forms.requestFailed')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="mcp-settings">
    <p>{{ tr('settings.mcp.about') }}</p>
    <el-form label-position="top" :disabled="loading || saving || reloadRequired || !saved" @submit.prevent="save">
      <el-form-item>
        <el-switch v-model="enabled" :active-text="tr('settings.mcp.enable')" :aria-label="tr('settings.mcp.enable')" />
      </el-form-item>
      <el-form-item :label="tr('settings.mcp.origin')" :error="invalid ? tr('settings.mcp.invalidOrigin') : ''">
        <el-input v-model="origin" placeholder="https://ops.example.com" autocomplete="off" maxlength="2048" clearable />
      </el-form-item>
      <el-button type="primary" native-type="submit" :loading="saving" :disabled="!dirty || invalid || reloadRequired" :aria-busy="saving">
        {{ tr('settings.iconServiceSettings.save') }}
      </el-button>
      <span v-if="confirmed" role="status" class="saved">
        <AppIcon name="check" :size="15" /> {{ tr('common.feedback.saved') }}
      </span>
    </el-form>
    <p v-if="error" role="alert" class="oc-state-error">
      {{ error }}
      <el-button v-if="!saved || reloadRequired" type="primary" link :loading="loading" @click="load">
        {{ tr('settings.iconServiceSettings.reload') }}
      </el-button>
    </p>
    <template v-if="saved?.enabled && !dirty && !reloadRequired">
      <MCPSetup v-if="saved.ready" :origin="saved.origin" />
      <p v-else>{{ tr('settings.mcp.pending') }}</p>
    </template>
    <MCPCIMDProxy v-if="saved" />
  </div>
</template>

<style scoped>
.mcp-settings { max-width: 620px; }
.el-form { max-width: 520px; }
p { margin: 0 0 14px; line-height: 1.55; }
p:not(.oc-state-error) { color: var(--oc-muted); }
.el-form + p { margin: 12px 0 0; }
.el-form-item:first-child { margin-bottom: 12px; }
.el-form-item :deep(.el-form-item__error) { position: static; line-height: 1.5; }
.saved { display: inline-flex; align-items: center; gap: 4px; margin-left: 12px; color: var(--oc-success); vertical-align: middle; }
</style>
