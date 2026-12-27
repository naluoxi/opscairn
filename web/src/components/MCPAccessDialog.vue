<script setup lang="ts">
import { computed, ref } from 'vue'
import { mcpApi, type AuthorizedApp, type MCPScope } from '@/apis/mcp'
import { useMCPAccess } from '@/composables/useMCPAccess'
import { tr } from '@/i18n'
import FormDialog from './FormDialog.vue'
import MCPAccessFields from './MCPAccessFields.vue'
import MCPGrantIdentity from './MCPGrantIdentity.vue'

const props = defineProps<{ app: AuthorizedApp; scopes: MCPScope[] }>()
const emit = defineEmits<{ close: []; saved: [app: AuthorizedApp] }>()
const open = ref(true)
const saving = ref(false)
const error = ref('')
const stale = ref(false)
const form = useMCPAccess(() => props.scopes, props.app)

function sameSet(a: string[], b: string[]) {
  const selected = new Set(a)
  return a.length === b.length && b.every(id => selected.has(id))
}

const dirty = computed(() => form.access.all_resources !== props.app.all_resources
  || !sameSet(form.access.host_ids, props.app.host_ids)
  || !sameSet(form.access.scopes, props.app.scopes)
  || !sameSet(form.access.database_ids, props.app.database_ids))
const restrictCertificates = computed(() => {
  if (!props.app.scopes.includes('ssh.certificates')) return false
  if (!form.access.scopes.includes('ssh.certificates')) return true
  if (form.access.all_resources) return false
  const hosts = new Set(form.access.host_ids)
  return props.app.all_resources || props.app.host_ids.some(id => !hosts.has(id))
})
const canSave = computed(() => open.value && !saving.value && !stale.value && form.valid && dirty.value)

async function save() {
  if (!canSave.value) return
  saving.value = true
  error.value = ''
  try {
    const updated = await mcpApi.updateAccess(props.app, form.access)
    if (restrictCertificates.value) window.dispatchEvent(new Event('opscairn:ssh-certificates-updated'))
    open.value = false
    emit('saved', updated)
  } catch (cause) {
    const response = (cause as { response?: { status: number; data?: { code?: string } } }).response
    const status = response?.status
    const conflict = status === 409 || response?.data?.code === 'invalid_grant'
    const unknown = !status || status >= 500
    stale.value = unknown || conflict
    error.value = conflict ? tr('settings.mcp.grantConflict')
      : unknown ? tr('common.forms.unknownOutcome') : tr('common.forms.requestFailed')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <FormDialog
    v-model="open" :title="tr('settings.mcp.editPermissions')" width="680px"
    :dirty="dirty && !stale" :busy="saving" @closed="emit('close')"
  >
    <MCPGrantIdentity :app="app" />
    <div class="access">
      <MCPAccessFields :form="form" :disabled="saving || stale" />
      <p v-if="restrictCertificates" class="warning">{{ tr('settings.mcp.restrictCertificates') }}</p>
      <p v-if="form.access.scopes.includes('ssh.certificates') && !app.scopes.includes('ssh.certificates')" class="warning">
        {{ tr('settings.mcp.sshCertificateHint') }}
      </p>
      <p v-if="form.access.scopes.includes('shell')" class="warning">{{ tr('settings.mcp.shellHint') }}</p>
      <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    </div>
    <template #footer="{ close }">
      <el-button :disabled="saving" @click="close">{{ tr('common.confirmDialog.cancel') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :disabled="!canSave" :loading="saving" :aria-busy="saving" @click="save">
        {{ tr('settings.mcp.saveNote') }}
      </el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.access { line-height: 1.55; overflow-wrap: anywhere; }
p { margin: 12px 0 0; font-size: 13px; }
.warning { color: var(--oc-danger-ink); }
</style>
