<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { settingsApi, type AgentPackage, type AgentCacheStatus } from '@/apis/settings'
import AppIcon from './AppIcon.vue'
import { tr, type MessageKey } from '@/i18n'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'

defineProps<{ unsaved: boolean }>()
const emit = defineEmits<{ available: [value: boolean] }>()
const platform = { linux: 'Linux', darwin: 'macOS', windows: 'Windows' }
const labels: Record<AgentPackage['state'], MessageKey> = {
  cached: 'settings.githubDownload.cached',
  pending: 'settings.githubDownload.filling',
  missing: 'settings.githubDownload.missing',
  download: 'settings.githubDownload.downloadError',
  timeout: 'settings.githubDownload.timeout',
  integrity: 'settings.githubDownload.integrity',
  storage: 'settings.githubDownload.storage',
}
function megabytes(bytes: number) {
  return (bytes / 1_000_000).toFixed(1) + ' MB'
}
const status = ref<AgentCacheStatus>()
const busy = ref<'POST' | 'DELETE'>()
const error = ref('')
let timer: ReturnType<typeof setTimeout> | undefined
let generation = 0

async function refresh(method: 'GET' | 'POST' | 'DELETE' = 'GET') {
  if (busy.value) return
  clearTimeout(timer)
  const id = ++generation
  if (method !== 'GET') busy.value = method
  error.value = ''
  try {
    const result = await settingsApi.agentCache(method)
    if (generation !== id) return
    status.value = result
    emit('available', result.total > 0)
    if (result.pending) timer = setTimeout(() => refresh(), 1500)
  } catch (cause) {
    if (generation === id) error.value = formError(cause)
  } finally {
    if (generation === id) busy.value = undefined
  }
}

async function clearCache() {
  const label = tr('settings.githubDownload.clear')
  try {
    await confirmDialog(tr('settings.githubDownload.confirm'), label, {
      confirmButtonText: label, type: 'warning', tone: 'danger',
    })
  } catch {
    return
  }
  await refresh('DELETE')
}

function onFocus() { void refresh() }
onMounted(() => {
  void refresh()
  window.addEventListener('focus', onFocus)
})
onBeforeUnmount(() => {
  generation++
  clearTimeout(timer)
  window.removeEventListener('focus', onFocus)
})
</script>

<template>
  <div v-if="status?.total || error" class="agent-cache">
    <div class="row">
      <strong>{{ tr('settings.githubDownload.cache') }}</strong>
      <span class="version">{{ status?.version }}
        <el-button text circle size="small" :disabled="!!busy" :title="tr('settings.githubDownload.refresh')"
          :aria-label="tr('settings.githubDownload.refresh')" @click="refresh()">
          <AppIcon name="refresh" :size="14" />
        </el-button>
      </span>
    </div>
    <template v-if="status?.total">
      <div class="row count" role="status">
        <span>{{ tr(status.pending ? 'settings.githubDownload.filling' : 'settings.githubDownload.cached') }}</span>
        <b>{{ status.cached }} / {{ status.total }} · {{ megabytes(status.bytes) }}</b>
      </div>
      <el-progress :percentage="Math.round(100 * status.cached / status.total)" :show-text="false"
        :aria-label="tr('settings.githubDownload.cache')" />
      <details>
        <summary>{{ tr('settings.githubDownload.details') }}</summary>
        <ul>
          <li v-for="item in status.packages" :key="item.os + item.arch">
            <span>{{ platform[item.os] }} {{ item.arch }}</span>
            <span>{{ megabytes(item.size) }}</span>
            <span :class="item.state">{{ tr(labels[item.state]) }}</span>
          </li>
        </ul>
      </details>
      <div class="row actions">
        <el-button type="primary" :loading="!!status.pending || busy === 'POST'"
          :disabled="unsaved || !!busy || status.cached === status.total" @click="refresh('POST')">
          {{ tr('settings.githubDownload.fill') }}
        </el-button>
        <el-button :loading="busy === 'DELETE'" :disabled="!!busy || !!status.pending || !(status.cached || status.failed)"
          @click="clearCache">{{ tr('settings.githubDownload.clear') }}</el-button>
      </div>
      <div v-if="status.retained" role="status">{{ tr('settings.githubDownload.retained', { count: status.retained }) }}</div>
      <div v-if="status.failed" role="alert">{{ tr('settings.githubDownload.failed', { count: status.failed }) }}</div>
    </template>
    <div v-if="error" role="alert">
      {{ error }}
      <el-button link type="primary" @click="refresh()">{{ tr('settings.iconServiceSettings.reload') }}</el-button>
    </div>
  </div>
</template>

<style scoped>
.agent-cache {
  margin-top: 24px;
  padding-top: 20px;
  border-top: 1px solid var(--el-border-color-lighter);
  font-size: 14px;
  color: var(--oc-muted);
}

.row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}

strong, b {
  color: var(--el-text-color-primary);
  font-variant-numeric: tabular-nums;
}

strong { font-size: 16px; }
.version { display: inline-flex; align-items: center; gap: 4px; }
details { margin-top: 12px; }
summary { cursor: pointer; width: fit-content; color: var(--el-color-primary); }
ul { list-style: none; padding: 0; margin: 6px 0 0; }
li {
  display: grid;
  grid-template-columns: 1.35fr auto 1fr;
  align-items: center;
  gap: 10px;
  padding: 8px 0;
  border-bottom: 1px solid var(--el-border-color-lighter);
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}
li span:first-child { color: var(--el-text-color-primary); }
li span:last-child { text-align: right; overflow-wrap: anywhere; }
.cached { color: var(--oc-success); }
.pending { color: var(--el-color-primary); }
.download, .timeout, .integrity, .storage { color: var(--el-color-danger); }
.count { margin: 12px 0 8px; }
.actions { justify-content: flex-start; margin-top: 16px; }
.actions .el-button { margin: 0; }
.actions ~ div { margin-top: 10px; }
[role="alert"] { color: var(--el-color-danger); }
</style>
