<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { mcpApi, type CIMDProxySettings } from '@/apis/mcp'
import { tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { formError } from '@/utils/forms'
import { proxyDraft, proxyInput } from '@/utils/outboundProxy'
import OutboundProxyFields from './OutboundProxyFields.vue'
import AppIcon from './AppIcon.vue'

const saved = ref<CIMDProxySettings>()
const proxy = ref(proxyDraft())
const busy = ref(false)
const reloadRequired = ref(false)
const error = ref('')
const confirmed = ref(false)
const input = computed(() => proxyInput(proxy.value, saved.value?.proxy))
const dirty = computed(() => !!saved.value &&
  JSON.stringify(input.value) !== JSON.stringify(proxyInput(proxyDraft(saved.value.proxy))))
useSettingsDraft(() => dirty.value, () => busy.value)

watch(confirmed, (value, _, onCleanup) => {
  if (!value) return
  const timer = setTimeout(() => { confirmed.value = false }, 1500)
  onCleanup(() => clearTimeout(timer))
})

async function sync(save: boolean) {
  if (busy.value || (save && (!dirty.value || reloadRequired.value))) return
  busy.value = true
  error.value = ''
  confirmed.value = false
  try {
    const result = save && saved.value
      ? await mcpApi.saveCIMDProxy({ version: saved.value.version, proxy: input.value })
      : await mcpApi.cimdProxy()
    saved.value = result
    proxy.value = proxyDraft(result.proxy)
    reloadRequired.value = false
    confirmed.value = save
  } catch (cause) {
    const status = (cause as { response?: { status?: number } }).response?.status
    reloadRequired.value = !save || !status || status === 409 || status >= 500
    error.value = status === 409 ? tr('settings.mcp.conflict') : formError(cause)
  } finally {
    busy.value = false
  }
}

onMounted(() => sync(false))
</script>

<template>
  <section aria-labelledby="cimd-title">
    <h3 id="cimd-title">{{ tr('settings.mcp.cimdProxy') }}</h3>
    <el-form label-position="top" :disabled="busy || !saved || reloadRequired" @submit.prevent="sync(true)">
      <OutboundProxyFields v-model="proxy" :saved="saved?.proxy" />
      <el-button type="primary" native-type="submit" :disabled="!dirty" :loading="busy" :aria-busy="busy">
        {{ tr('settings.iconServiceSettings.save') }}
      </el-button>
      <span v-if="confirmed && !dirty" role="status">
        <AppIcon name="check" :size="15" /> {{ tr('common.feedback.saved') }}
      </span>
    </el-form>
    <p v-if="error" role="alert" class="oc-state-error">
      {{ error }}
      <el-button v-if="reloadRequired" type="primary" link :loading="busy" @click="sync(false)">
        {{ tr('settings.iconServiceSettings.reload') }}
      </el-button>
    </p>
  </section>
</template>

<style scoped>
section { margin-top: 24px; }
h3 { margin: 0 0 8px; font-size: 14px; }
.el-form { max-width: 520px; }
.el-form + p { margin: 12px 0 0; }
[role="status"] { display: inline-flex; align-items: center; gap: 4px; margin-left: 12px; color: var(--oc-success); }
</style>
