<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, ref } from 'vue'
import { settingsApi, type JDBCDownload } from '@/apis/settings'
import { proxyDraft, proxyInput } from '@/utils/outboundProxy'
import { formError } from '@/utils/forms'
import OutboundProxyFields from './OutboundProxyFields.vue'

const central = 'https://repo.maven.apache.org/maven2'
const saved = ref<JDBCDownload>()
const repository = ref(central)
const proxy = ref(proxyDraft())
const busy = ref(false)
const error = ref('')
const conflict = ref(false)
const dirty = computed(() => saved.value && (
  repository.value !== saved.value.repository ||
  JSON.stringify(proxyInput(proxy.value, saved.value.proxy)) !== JSON.stringify(proxyInput(proxyDraft(saved.value.proxy)))
))

function show(config: JDBCDownload) {
  saved.value = config
  repository.value = config.repository
  proxy.value = proxyDraft(config.proxy)
  conflict.value = false
}

async function load() {
  busy.value = true
  error.value = ''
  try {
    show(await settingsApi.jdbcDownload())
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    busy.value = false
  }
}

const saveConfirmed = ref(false)

async function save() {
  if (!saved.value || !dirty.value || busy.value || conflict.value) return
  busy.value = true
  error.value = ''
  saveConfirmed.value = false
  try {
    show(await settingsApi.saveJDBCDownload({
      version: saved.value.version, repository: repository.value.trim(), proxy: proxyInput(proxy.value, saved.value.proxy),
    }))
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
  <section class="jdbc-download" aria-labelledby="jdbc-download-title">
    <h3 id="jdbc-download-title">{{ tr('database.jdbcDownloadSettings.jdbcQuDongXiaZai') }}</h3>
    <el-form label-position="top" :disabled="busy || !saved" @submit.prevent="save">
      <OutboundProxyFields v-model="proxy" :saved="saved?.proxy" />
      <details class="repository">
        <summary>{{ tr('database.jdbcDownloadSettings.gaoJiSettings') }}</summary>
        <el-form-item :label="tr('database.jdbcDownloadSettings.mavenCangKuAddress')">
          <el-input v-model="repository" :placeholder="central" maxlength="2048" autocomplete="off" />
        </el-form-item>
      </details>
      <el-button native-type="submit" type="primary" class="oc-save-feedback" :loading="busy" :aria-busy="busy" :disabled="!dirty || conflict">{{ saveConfirmed && !dirty ? tr('database.jdbcDownloadSettings.saved') : tr('database.jdbcDownloadSettings.save') }}</el-button>
      <span class="oc-visually-hidden" role="status">{{ saveConfirmed && !dirty ? tr('database.jdbcDownloadSettings.quDongXiaZaiSettingsSaved') : '' }}</span>
    </el-form>
    <div v-if="error" role="alert" class="settings-error">
      {{ error }}
      <el-button v-if="conflict || !saved" link type="primary" @click="load">{{ tr('database.jdbcDownloadSettings.reload') }}</el-button>
    </div>
  </section>
</template>

<style scoped>
.jdbc-download { max-width: 520px; margin-top: 32px; }
.jdbc-download h3 { margin: 0 0 20px; font-size: 14px; color: var(--oc-text); }
.repository { margin: 0 0 16px; }
.repository summary { cursor: pointer; color: var(--oc-text); }
.repository[open] summary { margin-bottom: 12px; }
.settings-error { margin-top: 8px; color: var(--el-color-danger); }
</style>
