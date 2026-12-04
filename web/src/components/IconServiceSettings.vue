<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, ref } from 'vue'
import { settingsApi, type IconService } from '@/apis/settings'
import { proxyDraft, proxyInput } from '@/utils/outboundProxy'
import { formError } from '@/utils/forms'
import OutboundProxyFields from './OutboundProxyFields.vue'

const saved = ref<IconService>()
const proxy = ref(proxyDraft())
const busy = ref(false)
const error = ref('')
const conflict = ref(false)
const saveConfirmed = ref(false)
const dirty = computed(() => saved.value &&
  JSON.stringify(proxyInput(proxy.value, saved.value.proxy)) !== JSON.stringify(proxyInput(proxyDraft(saved.value.proxy))),
)

async function load() {
  busy.value = true
  error.value = ''
  saveConfirmed.value = false
  try {
    saved.value = await settingsApi.iconService()
    proxy.value = proxyDraft(saved.value.proxy)
    conflict.value = false
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    busy.value = false
  }
}

async function save() {
  if (!saved.value || !dirty.value || busy.value || conflict.value) return
  busy.value = true
  error.value = ''
  saveConfirmed.value = false
  try {
    saved.value = await settingsApi.saveIconService({ version: saved.value.version, proxy: proxyInput(proxy.value, saved.value.proxy) })
    proxy.value = proxyDraft(saved.value.proxy)
    saveConfirmed.value = true
  } catch (cause) {
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = formError(cause)
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="icon-service">
    <p>{{ tr('settings.iconServiceSettings.wangYeYinYongTuBiaoJingDaiLi') }}</p>
    <el-form label-position="top" :disabled="busy || !saved" @submit.prevent="save">
      <OutboundProxyFields v-model="proxy" :saved="saved?.proxy" />
      <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="busy" :aria-busy="busy" :disabled="!dirty || conflict">{{ saveConfirmed && !dirty ? tr('settings.iconServiceSettings.saved') : tr('settings.iconServiceSettings.save') }}</el-button>
      <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('settings.iconServiceSettings.tuBiaoFuWuSettingsSaved') : '' }}</span>
    </el-form>
    <div v-if="error" role="alert" class="settings-error">
      {{ error }}
      <el-button v-if="conflict || !saved" link type="primary" @click="load">{{ tr('settings.iconServiceSettings.reload') }}</el-button>
    </div>
  </div>
</template>

<style scoped>
.icon-service { max-width: 520px; }
.icon-service p { margin: 0 0 20px; color: var(--oc-muted); }
.settings-error { margin-top: 8px; color: var(--el-color-danger); }
</style>
