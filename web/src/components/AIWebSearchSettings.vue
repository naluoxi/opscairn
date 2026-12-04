<script setup lang="ts">
import { tr } from '@/i18n'
import { onMounted, ref } from 'vue'
import request from '@/utils/request'
import { formError } from '@/utils/forms'

interface Settings {
  configured: boolean
  max_results: number
  version: string
}

const endpoint = '/api/settings/web-search'
const current = ref<Settings>()
const maxResults = ref<number>(10)
const apiKey = ref('')
const clearKey = ref(false)
const saving = ref(false)
const failed = ref('')
const saved = ref(false)

async function load() {
  failed.value = ''
  try {
    current.value = await request<Settings>({ url: endpoint })
    maxResults.value = current.value.max_results
  } catch (cause) {
    failed.value = formError(cause, tr('ai.aiWebSearchSettings.cannotJiaZaiWangYeSearchSettings'))
  }
}

async function save() {
  if (!current.value || saving.value) return
  saving.value = true
  failed.value = ''
  saved.value = false
  try {
    current.value = await request<Settings>({
      url: endpoint, method: 'PUT', data: {
        version: current.value.version, max_results: maxResults.value,
        api_key: clearKey.value ? '' : apiKey.value.trim() || undefined,
      },
    })
    apiKey.value = ''
    clearKey.value = false
    saved.value = true
  } catch (cause) {
    failed.value = formError(cause, tr('ai.aiWebSearchSettings.wangYeSearchSettingsSaveFailed'))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="web-settings" aria-labelledby="ai-web-settings">
    <h3 id="ai-web-settings">{{ tr('ai.aiWebSearchSettings.aiWangYeSearchTavily') }}</h3>
    <p v-if="failed" class="oc-state-error" role="alert">{{ failed }}</p>
    <el-button v-if="failed && !current" @click="load">{{ tr('ai.aiWebSearchSettings.retry') }}</el-button>
    <el-form v-if="current" label-position="top" @submit.prevent="save">
      <el-form-item label="Tavily API Key">
        <el-input
          v-model="apiKey"
          type="password"
          autocomplete="new-password"
          maxlength="512"
          :disabled="clearKey"
          :placeholder="current.configured ? tr('ai.aiWebSearchSettings.yiConfigLiuKongBaoLiuYouMiYao') : tr('ai.aiWebSearchSettings.weiConfigWangYeSearchUnavailable')"
        />
        <el-checkbox v-if="current.configured" v-model="clearKey">{{ tr('ai.aiWebSearchSettings.qingChuMiYaoBingTingYong') }}</el-checkbox>
      </el-form-item>
      <el-form-item :label="tr('ai.aiWebSearchSettings.meiCiZuiDuoReturn')">
        <el-input-number v-model="maxResults" :min="1" :max="20" :step="1" step-strictly />
      </el-form-item>
      <el-button type="primary" native-type="submit" :loading="saving">{{ tr('ai.aiWebSearchSettings.save') }}</el-button>
      <span v-if="saved" class="oc-muted save-note" role="status">{{ tr('ai.aiWebSearchSettings.saved') }}</span>
    </el-form>
  </section>
</template>

<style scoped>
.web-settings { max-width: 520px; margin-top: 32px; }
.web-settings h3 { margin: 0 0 20px; font-size: 14px; color: var(--oc-text); }
.save-note { margin-left: 10px; font-size: 13px; }
</style>
