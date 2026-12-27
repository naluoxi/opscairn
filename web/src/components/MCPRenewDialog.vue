<script setup lang="ts">
import { ref } from 'vue'
import { mcpApi, type AuthorizedApp } from '@/apis/mcp'
import { locale, tr } from '@/i18n'
import { expiryOptions, validExpiry } from '@/utils/mcpExpiry'
import FormDialog from './FormDialog.vue'
import MCPExpiry from './MCPExpiry.vue'
import MCPGrantIdentity from './MCPGrantIdentity.vue'

const props = defineProps<{ app: AuthorizedApp; limit: string }>()
const emit = defineEmits<{ close: []; saved: [app: AuthorizedApp] }>()
const open = ref(true)
const saving = ref(false)
const error = ref('')
const stale = ref(false)
const expiry = ref(expiryOptions(props.limit, props.app.expires_at).find(option => !option.disabled)?.date)

async function renew() {
  if (stale.value || saving.value || !expiry.value || !validExpiry(expiry.value, props.limit, props.app.expires_at)) return
  saving.value = true
  error.value = ''
  try {
    const app = await mcpApi.renew(props.app, expiry.value.toISOString())
    emit('saved', app)
    open.value = false
  } catch (cause) {
    const status = (cause as { response?: { status: number } }).response?.status
    stale.value = !status || status >= 500 || status === 409
    error.value = status === 409 ? tr('settings.mcp.grantConflict')
      : status && status < 500 ? tr('common.forms.requestFailed') : tr('common.forms.unknownOutcome')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <FormDialog v-model="open" :title="tr('settings.mcp.renewTitle')" :busy="saving" @closed="emit('close')">
    <MCPGrantIdentity :app="app" />
    <div class="current">
      <span>{{ tr('settings.mcp.currentExpiry') }}</span>
      <time :datetime="app.expires_at">{{ new Date(app.expires_at).toLocaleString(locale, { hour12: false }) }}</time>
    </div>
    <MCPExpiry v-if="expiry" v-model="expiry" :limit="limit" :after="app.expires_at" :disabled="saving || stale" />
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <template #footer="{ close }">
      <el-button :disabled="saving" @click="close">{{ tr('common.confirmDialog.cancel') }}</el-button>
      <el-button
        class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving"
        :disabled="stale || !expiry" @click="renew"
      >{{ tr('settings.mcp.confirmRenew') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.current { display: flex; flex-wrap: wrap; gap: 4px 16px; margin-top: 18px; color: var(--oc-muted); }
time { color: var(--oc-text); font-variant-numeric: tabular-nums; }
</style>
