<script setup lang="ts">
import { isAxiosError } from 'axios'
import { computed, onActivated, onDeactivated, onScopeDispose, ref } from 'vue'
import { sshGatewayApi, type SSHBan, type SSHBanChange } from '@/apis/sshGateway'
import { locale, tr } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { sshFailureLabel, validManualBan } from '@/utils/sshServer'
import ActionVerificationDialog from './ActionVerificationDialog.vue'
import FormDialog from './FormDialog.vue'
import SegmentedControl from './SegmentedControl.vue'

const pageSize = 10
const rows = ref<SSHBan[]>([])
const page = ref(1)
const total = ref(0)
const history = ref(false)
const tabs = computed(() => [
  { value: false, label: tr('settings.sshProtection.current') },
  { value: true, label: tr('settings.sshProtection.history') },
])
const now = ref(Date.now())
const error = ref('')
const loading = ref(false)
const adding = ref(false)
const saving = ref('')
const addError = ref('')
const reload = ref(false)
const ip = ref('')
const minutes = ref(15)
const permanent = ref(false)
const reason = ref('')
const draft = computed(() => !!(ip.value || reason.value || permanent.value || minutes.value !== 15))
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const controller = new AbortController()
const { signal } = controller
let timer: ReturnType<typeof setInterval> | undefined
let pendingRead: AbortController | undefined

useSettingsDraft(() => adding.value && draft.value, () => !!saving.value)

function details(row: SSHBan) {
  if (row.kind === 'manual') return [row.actor, row.reason].filter(Boolean).join(' · ')
  const label = sshFailureLabel(row.reason)
  if (label) return tr(label)
}

function end(row: SSHBan) {
  switch (row.end_reason) {
    case 'policy': return tr('settings.sshProtection.policyEnd')
    case 'released': return tr('settings.sshProtection.released')
    case 'expired': return tr('settings.sshGateway.expired')
  }
  if (!row.expires_at) return tr('settings.sshProtection.permanent')
  const minutesLeft = Math.max(0, Math.ceil((Date.parse(row.expires_at) - now.value) / 60000))
  return tr('settings.sshProtection.remaining', { count: minutesLeft })
}

async function readPage(past: boolean, index: number, silent = false) {
  if (signal.aborted || saving.value || adding.value || (silent && (pendingRead || error.value))) return
  // A tab switch or a completed write takes precedence over an older poll.
  pendingRead?.abort()
  pendingRead = new AbortController()
  const request = pendingRead.signal
  loading.value = !silent
  try {
    let result = await sshGatewayApi.bans(request, past, index, pageSize)
    if (index > 1 && !result.items?.length && !request.aborted) {
      index = 1
      result = await sshGatewayApi.bans(request, past, index, pageSize)
    }
    if (request.aborted || adding.value || saving.value) return
    history.value = past
    page.value = index
    total.value = result.total
    rows.value = result.items ?? []
    now.value = Date.now()
    error.value = ''
    reload.value = false
  } catch {
    if (!request.aborted && !adding.value && !saving.value) error.value = tr('common.forms.requestFailed')
  } finally {
    if (!request.aborted) {
      loading.value = false
      pendingRead = undefined
    }
  }
}
function refresh() {
  return readPage(history.value, page.value)
}

function startBan(address = '') {
  ip.value = address
  reason.value = ''
  minutes.value = 15
  permanent.value = false
  addError.value = ''
  adding.value = true
}

async function submit(change: SSHBanChange) {
  if (loading.value || saving.value || signal.aborted || reload.value) return
  const releasing = 'release_id' in change
  saving.value = releasing ? change.release_id : 'create'
  addError.value = ''
  error.value = ''
  try {
    if (releasing) {
      const observed = rows.value.find(row => row.id === change.release_id)?.kind === 'observed'
      const label = tr(observed ? 'settings.sshProtection.endObservation' : 'settings.sshProtection.release')
      const title = observed ? `${label} · ${change.ip}` : tr('settings.sshProtection.releaseTitle', { ip: change.ip })
      try {
        await confirmDialog(tr('settings.sshProtection.releaseHint'), title, { confirmButtonText: label })
      } catch { return }
    }
    if (signal.aborted) return
    const done = await verification.value?.run(async proof => {
      await sshGatewayApi.changeBan(change, proof.ticket)
      return true
    })
    if (!done || signal.aborted) return
    adding.value = false
  } catch (cause) {
    const status = isAxiosError(cause) ? cause.response?.status : undefined
    reload.value = !status || status >= 500 || status === 409
    const message = status === 409 ? tr('settings.sshProtection.conflict')
      : formError(cause, tr(reload.value ? 'common.forms.unknownOutcome' : 'common.forms.requestFailed'))
    if (releasing || reload.value) error.value = message
    if (!releasing) addError.value = message
    return
  } finally {
    saving.value = ''
  }
  await readPage(false, releasing ? page.value : 1)
}

function add() {
  const input = { ip: ip.value.trim(), minutes: permanent.value ? 0 : minutes.value, reason: reason.value.trim() }
  if ((!permanent.value && !input.minutes) || !validManualBan(input.ip, input.minutes, input.reason)) {
    addError.value = tr('settings.sshProtection.invalidBan')
    return
  }
  return submit(input)
}

// Settings pages are kept alive. Poll only while this tab is visible, never the policy draft.
onActivated(() => {
  void refresh()
  clearInterval(timer)
  timer = setInterval(() => {
    if (document.hidden) return
    now.value = Date.now()
    if (!history.value) void readPage(false, page.value, true)
  }, 15000)
})
onDeactivated(() => clearInterval(timer))
onScopeDispose(() => {
  controller.abort()
  pendingRead?.abort()
  clearInterval(timer)
})
defineExpose({ refresh, busy: computed(() => !!saving.value || adding.value) })
</script>

<template>
  <section class="records" :aria-busy="loading || !!saving">
    <div class="ssh-heading">
      <div class="switcher">
        <h3>{{ tr('settings.sshProtection.records') }} · {{ total }}</h3>
        <SegmentedControl
          :model-value="history" :options="tabs" :disabled="loading || !!saving" size="small"
          :aria-label="tr('settings.sshProtection.records')" @update:model-value="readPage($event, 1)"
        />
      </div>
      <div class="actions">
        <el-button link type="primary" :loading="loading" :disabled="!!saving" @click="refresh">{{ tr('account.usersView.refresh') }}</el-button>
        <el-button :disabled="loading || !!saving || reload" @click="startBan()">{{ tr('settings.sshProtection.manual') }}</el-button>
      </div>
    </div>
    <p v-if="error" class="oc-state-error" role="alert">{{ error }}</p>
    <p v-else-if="!rows.length && !loading" class="empty">
      {{ tr(history ? 'settings.sshProtection.noHistory' : 'settings.sshProtection.noActive') }}
    </p>
    <div v-for="row in rows" :key="row.id" class="ssh-row">
      <div>
        <div class="summary">
          <strong dir="ltr">{{ row.ip }}</strong>
          <span :class="row.kind">
            {{ tr(row.kind === 'observed' ? 'settings.sshProtection.observe' :
              row.kind === 'manual' ? 'settings.sshProtection.manual' : 'settings.sshProtection.enforce') }}
          </span>
          <bdi v-if="details(row)">{{ details(row) }}</bdi>
        </div>
        <div class="ssh-meta">
          <span v-if="row.peer_ip && row.peer_ip !== row.ip">{{ tr('settings.sshProtection.tcpPeer') }} · <bdi dir="ltr">{{ row.peer_ip }}</bdi></span>
          <time :datetime="row.started_at">{{ new Date(row.started_at).toLocaleString(locale) }}</time>
          <time v-if="row.ended_at" :datetime="row.ended_at">→ {{ new Date(row.ended_at).toLocaleString(locale) }}</time>
          <span :title="row.expires_at ? new Date(row.expires_at).toLocaleString(locale) : undefined">{{ end(row) }}</span>
          <span>{{ tr(row.kind === 'observed' ? 'settings.sshProtection.wouldBlock' : 'settings.sshProtection.hits', { count: row.hits }) }}</span>
        </div>
      </div>
      <div v-if="!history" class="actions">
        <el-button v-if="row.kind === 'observed'" type="danger" link :disabled="loading || !!saving || !!error" @click="startBan(row.ip)">
          {{ tr('settings.sshProtection.manual') }}
        </el-button>
        <el-button
          link type="primary" :loading="saving === row.id" :disabled="loading || !!saving || !!error"
          @click="submit({ ip: row.ip, release_id: row.id })"
        >{{ tr(row.kind === 'observed' ? 'settings.sshProtection.endObservation' : 'settings.sshProtection.release') }}</el-button>
      </div>
    </div>
    <el-pagination
      v-if="total > pageSize" :page-size="pageSize" :current-page="page" :total="total"
      :disabled="loading || !!saving" :pager-count="5" layout="prev, pager, next"
      @update:current-page="readPage(history, $event)"
    />
    <FormDialog
      v-model="adding" :title="tr('settings.sshProtection.manual')" :busy="!!saving" :dirty="draft"
      @closed="addError = ''"
    >
      <el-form label-position="top" :disabled="!!saving || reload" autocomplete="off" @submit.prevent="add">
        <el-form-item label="IP" required>
          <el-input v-model="ip" placeholder="192.0.2.1" spellcheck="false" @input="addError = ''" />
        </el-form-item>
        <el-form-item :label="tr('settings.sshProtection.duration')">
          <div class="duration">
            <el-input-number
              v-model="minutes" :disabled="permanent || !!saving || reload" :min="1" :max="525600" :controls="false"
              :aria-label="tr('settings.sshProtection.duration')" @change="addError = ''"
            />
            <el-checkbox v-model="permanent" @change="addError = ''">{{ tr('settings.sshProtection.permanent') }}</el-checkbox>
          </div>
        </el-form-item>
        <el-form-item :label="tr('settings.sshProtection.reason')">
          <el-input v-model="reason" maxlength="160" show-word-limit @input="addError = ''" />
        </el-form-item>
        <p class="hint">{{ tr('settings.sshProtection.banHint') }}</p>
        <p v-if="addError" class="oc-state-error" role="alert">{{ addError }}</p>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="!!saving" @click="close">{{ tr('common.confirmDialog.cancel') }}</el-button>
        <el-button v-if="reload" :loading="loading" @click="adding = false; refresh()">{{ tr('settings.iconServiceSettings.reload') }}</el-button>
        <el-button v-else type="danger" :loading="!!saving" @click="add">{{ tr('settings.sshProtection.manual') }}</el-button>
      </template>
    </FormDialog>
    <ActionVerificationDialog ref="verification" />
  </section>
</template>

<style scoped>
.records { border-top: 1px solid var(--oc-border); padding-top: 20px; margin-top: 22px; }
.switcher, .summary, .duration, .actions { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 12px; }
.records .ssh-row > .actions { flex: 0 1 auto; }
.actions .el-button { margin: 0; }
.summary { font-size: 13px; line-height: 1.6; margin-bottom: 3px; }
.summary strong { font: 600 14px/1.6 var(--oc-mono); }
.summary .manual, .summary .automatic { color: var(--oc-danger); }
.summary .observed { color: var(--oc-primary); }
.hint { margin: 0; font-size: 13px; line-height: 1.6; color: var(--oc-secondary); }
.el-pagination { margin-top: 20px; justify-content: flex-end; }
@container (max-width: 380px) {
  .el-pagination { justify-content: center; }
  .el-pagination :deep(.el-pager li) { min-width: min(32px, 10cqi); }
  .el-pagination :deep(.btn-prev), .el-pagination :deep(.btn-next) { margin: 0; }
}
</style>
