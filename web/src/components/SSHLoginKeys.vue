<script setup lang="ts">
import { onMounted, onScopeDispose, ref } from 'vue'
import { sshGatewayApi, type SSHLoginKey } from '@/apis/sshGateway'
import { locale, tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog } from '@/utils/dialogs'
import { gatewayFailure, loginPublicKey } from '@/utils/sshGateway'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import AppIcon from './AppIcon.vue'
import FormDialog from './FormDialog.vue'

const keys = ref<SSHLoginKey[]>([])
const loading = ref(false)
const error = ref('')
const busy = ref(false)
const needsReload = ref(false)
const adding = ref(false)
const name = ref('')
const publicKey = ref('')
const addError = ref('')
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const controller = new AbortController()
const { signal } = controller
useSettingsDraft(() => adding.value && !!(name.value || publicKey.value), () => busy.value)

async function load() {
  if (loading.value || busy.value) return
  error.value = ''
  loading.value = true
  try {
    const response = await sshGatewayApi.keys(signal)
    if (signal.aborted) return
    keys.value = response.items ?? []
    needsReload.value = false
    adding.value = false
  } catch {
    if (signal.aborted) return
    needsReload.value = true
    const message = tr('common.forms.requestFailed')
    if (adding.value) addError.value = message
    else error.value = message
  } finally {
    loading.value = false
  }
}

function clear() {
  name.value = ''
  publicKey.value = ''
  addError.value = ''
}

function checkPaste(event: ClipboardEvent) {
  if (/PRIVATE KEY/i.test(event.clipboardData?.getData('text') ?? '')) {
    event.preventDefault()
    publicKey.value = ''
    addError.value = tr('settings.sshGateway.invalidKey')
  }
}

async function add() {
  if (busy.value || loading.value || needsReload.value) return
  const label = name.value.trim()
  const key = loginPublicKey(publicKey.value)
  if (!label || [...label].length > 64 || !key) {
    addError.value = tr('settings.sshGateway.invalidKey')
    return
  }
  busy.value = true
  addError.value = ''
  try {
    const saved = await verification.value?.run(proof => sshGatewayApi.addKey(label, key, proof.ticket))
    if (!saved || signal.aborted) return
    keys.value.unshift(saved)
    adding.value = false
    error.value = ''
  } catch (cause) {
    const failure = gatewayFailure(cause, 'key')
    addError.value = failure.message
    needsReload.value = failure.reload
  } finally {
    busy.value = false
  }
}

async function revoke(key: SSHLoginKey) {
  if (busy.value || loading.value || needsReload.value) return
  try {
    await confirmDialog(tr('settings.sshGateway.revokeHint'), tr('settings.sshGateway.revokeTitle', { name: key.name }), {
      tone: 'danger', confirmButtonText: tr('account.accountSecurityView.diaoXiao'),
    })
  } catch { return }
  if (signal.aborted) return
  busy.value = true
  error.value = ''
  try {
    const done = await verification.value?.run(async proof => {
      await sshGatewayApi.revokeKey(key.id, proof.ticket)
      return true
    })
    if (done) keys.value = keys.value.filter(item => item.id !== key.id)
  } catch (cause) {
    const failure = gatewayFailure(cause, 'revoke')
    error.value = failure.message
    needsReload.value = failure.reload
  } finally {
    busy.value = false
  }
}

onMounted(load)
onScopeDispose(() => {
  controller.abort()
  clear()
})
</script>

<template>
  <div class="login-keys" :aria-busy="busy || loading">
    <div class="actions">
      <el-button :loading="loading" :disabled="busy" :aria-label="tr('account.usersView.refresh')" @click="load">
        <template #icon><AppIcon name="refresh" :size="15" /></template>
      </el-button>
      <el-button :disabled="busy || loading || needsReload" @click="adding = true">{{ tr('settings.sshGateway.addKey') }}</el-button>
    </div>
    <p v-if="error" class="oc-state-error" role="alert">{{ error }}</p>
    <p v-else-if="!loading && !keys.length" class="empty">{{ tr('settings.sshGateway.noKeys') }}</p>
    <div v-for="key in keys" :key="key.id" class="key-row">
      <div>
        <strong><bdi>{{ key.name }}</bdi></strong>
        <span dir="ltr">{{ key.algorithm }}</span>
        <code dir="ltr">{{ key.fingerprint }}</code>
        <div class="dates">
          <span>{{ tr('settings.sshGateway.created') }} {{ new Date(key.created_at).toLocaleString(locale) }}</span>
          <span>{{ tr('account.accountSecurityView.lastUsed') }} {{ key.last_used_at ? new Date(key.last_used_at).toLocaleString(locale) : tr('account.accountSecurityView.notYetShiYong') }}</span>
        </div>
      </div>
      <el-button type="danger" link :disabled="busy || loading || needsReload" @click="revoke(key)">{{ tr('account.accountSecurityView.diaoXiao') }}</el-button>
    </div>
    <FormDialog
      v-model="adding" :title="tr('settings.sshGateway.addKey')" :dirty="!!(name || publicKey)" :busy="busy"
      @closed="clear"
    >
      <el-form label-position="top" :disabled="busy || needsReload" autocomplete="off" @submit.prevent="add">
        <el-form-item :label="tr('account.accountSecurityView.name')" required>
          <el-input v-model="name" @input="addError = ''" />
        </el-form-item>
        <el-form-item :label="tr('settings.sshGateway.publicKey')" required>
          <el-input
            v-model="publicKey" type="textarea" :rows="5" spellcheck="false" autocapitalize="off"
            placeholder="ssh-ed25519 AAAA…" @input="addError = ''" @paste="checkPaste"
          />
        </el-form-item>
        <p class="key-hint">{{ tr('settings.sshGateway.keyHint') }}</p>
        <p v-if="addError" class="oc-state-error" role="alert">{{ addError }}</p>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="busy" @click="close">{{ tr('account.usersView.cancel') }}</el-button>
        <el-button v-if="needsReload" :loading="loading" @click="load">{{ tr('settings.iconServiceSettings.reload') }}</el-button>
        <el-button v-else type="primary" :loading="busy" @click="add">{{ tr('settings.sshGateway.addKey') }}</el-button>
      </template>
    </FormDialog>
    <ActionVerificationDialog ref="verification" />
  </div>
</template>

<style scoped>
.login-keys { max-width: 780px; }
.key-row, .actions, .dates { display: flex; align-items: center; }
.key-row { justify-content: space-between; gap: 16px; }
.key-hint, .empty, .key-row span { color: var(--oc-muted); }
.key-hint { line-height: 1.6; margin: 0; }
.empty, .oc-state-error { margin: 12px 0 0; }
.key-row { margin-top: 16px; overflow-wrap: anywhere; line-height: 1.6; }
.key-row + .key-row { padding-top: 16px; border-top: 1px solid var(--oc-border); }
.key-row strong { margin-right: 12px; }
.key-row span, .key-hint { font-size: 13px; }
.key-row code { display: block; margin: 4px 0; font: 13px/1.5 var(--oc-font-mono, monospace); }
.dates { flex-wrap: wrap; gap: 0 16px; }
@media (max-width: 640px) {
  .key-row { flex-wrap: wrap; gap: 6px; }
}
</style>
