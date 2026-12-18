<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { settingsApi, type GitHubDownload } from '@/apis/settings'
import { tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { ghProxyPrefix } from '@/utils/agentDownload'
import { formError } from '@/utils/forms'
import { proxyDraft, proxyInput } from '@/utils/outboundProxy'
import AgentPackageCache from './AgentPackageCache.vue'
import AppIcon from './AppIcon.vue'
import OutboundProxyFields from './OutboundProxyFields.vue'

const saved = ref<GitHubDownload>()
const prefix = ref('')
const proxy = ref(proxyDraft())
const loading = ref(false)
const saving = ref(false)
const canTest = ref(false)
const testing = ref(false)
const connected = ref<boolean>()
const error = ref('')
const conflict = ref(false)
const confirmed = ref(false)
const failed = computed(() => !!error.value && !!saved.value)
const invalid = computed(() => ghProxyPrefix(prefix.value) === undefined)
const dirty = computed(() => !!saved.value && (
  prefix.value.trim() !== saved.value.gh_proxy ||
  JSON.stringify(proxyInput(proxy.value, saved.value.proxy)) !== JSON.stringify(proxyInput(proxyDraft(saved.value.proxy)))
))
useSettingsDraft(() => dirty.value, () => saving.value)

watch(confirmed, (value, _, onCleanup) => {
  if (!value) return
  const timer = setTimeout(() => { confirmed.value = false }, 1500)
  onCleanup(() => clearTimeout(timer))
})
watch([prefix, proxy], () => {
  connected.value = undefined
  if (!conflict.value) error.value = ''
  if (dirty.value) confirmed.value = false
}, { deep: true })

function show(settings: GitHubDownload) {
  saved.value = settings
  prefix.value = settings.gh_proxy
  proxy.value = proxyDraft(settings.proxy)
  conflict.value = false
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    show(await settingsApi.githubDownload())
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    loading.value = false
  }
}

async function submit(test = false) {
  if (!saved.value || invalid.value || loading.value || saving.value || testing.value || conflict.value) return
  if (test ? !canTest.value : !dirty.value) return
  testing.value = test
  saving.value = !test
  connected.value = undefined
  error.value = ''
  const input = {
    version: saved.value.version,
    gh_proxy: prefix.value.trim(),
    proxy: proxyInput(proxy.value, saved.value.proxy),
  }
  try {
    if (test) {
      connected.value = (await settingsApi.testGitHubDownload(input)).ok
    } else {
      show(await settingsApi.saveGitHubDownload(input))
      confirmed.value = true
    }
  } catch (cause) {
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = formError(cause)
  } finally {
    saving.value = false
    testing.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="github-download">
    <p>{{ tr('settings.githubDownload.scope') }}</p>
    <el-form label-position="top" :disabled="loading || saving || testing || !saved" @submit.prevent="submit()">
      <el-form-item
        :label="tr('settings.githubDownload.prefix')"
        :error="invalid ? tr('assets.agentEnrollment.invalidGHProxy') : ''"
      >
        <el-input v-model="prefix" placeholder="https://ghproxy.example.com/" maxlength="2048" autocomplete="off" clearable />
      </el-form-item>
      <OutboundProxyFields v-model="proxy" :saved="saved?.proxy" />
      <el-button
        native-type="submit"
        class="oc-save-feedback"
        :type="failed ? 'danger' : 'primary'"
        :plain="failed"
        :loading="saving"
        :aria-busy="saving"
        :aria-label="tr('settings.iconServiceSettings.save')"
        :disabled="!dirty || invalid || conflict"
      >
        <span :class="{ hidden: confirmed || failed }">{{ tr('settings.iconServiceSettings.save') }}</span>
        <AppIcon v-if="confirmed || failed" :name="confirmed ? 'check' : 'close'" :size="16" class="receipt"
          :class="{ 'oc-state-error': failed }" />
      </el-button>
      <el-button v-if="canTest" native-type="button" :loading="testing" :disabled="invalid || conflict" @click="submit(true)">
        {{ tr('settings.githubDownload.test') }}
      </el-button>
      <span class="oc-visually-hidden" role="status">{{ confirmed ? tr('common.feedback.saved') : '' }}</span>
    </el-form>
    <div v-if="connected !== undefined" role="status" class="test-result" :class="{ 'settings-error': !connected }">
      {{ tr(connected ? 'settings.githubDownload.connected' : 'settings.githubDownload.unreachable') }}
    </div>
    <div v-if="error" role="alert" class="settings-error">
      {{ error }}
      <el-button v-if="conflict || !saved" link type="primary" :loading="loading" @click="load">
        {{ tr('settings.iconServiceSettings.reload') }}
      </el-button>
    </div>
    <AgentPackageCache v-if="saved" :unsaved="dirty || saving" @available="canTest = $event" />
  </div>
</template>

<style scoped>
.github-download {
  max-width: 520px;
}

.github-download p {
  margin: 0 0 20px;
  color: var(--oc-muted);
}

.github-download :deep(.el-form-item__error) {
  position: static;
  line-height: 1.5;
}

.oc-save-feedback {
  position: relative;
}

.hidden {
  visibility: hidden;
}

.receipt {
  position: absolute;
  inset: 0;
  margin: auto;
}

.receipt:not(.oc-state-error) {
  color: var(--oc-success);
}

.test-result { margin-top: 8px; color: var(--oc-success); }

.settings-error {
  margin-top: 8px;
  color: var(--el-color-danger);
}
</style>
