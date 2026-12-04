<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onScopeDispose, ref } from 'vue'
import { securityApi } from '@/apis/security'
import { announceProfileChange } from '@/stores/appearance'
import { useAuth } from '@/stores/auth'
import { useAlertDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import AppIcon from './AppIcon.vue'
import FormDialog from './FormDialog.vue'

const props = defineProps<{ totp: boolean }>()
const { user } = useAuth()
const showAlert = useAlertDialog()
const fields = [{ key: 'username', get label() { return tr('account.accountProfile.loginName') } }, { key: 'nickname', get label() { return tr('account.accountProfile.nickname') } }] as const
type Field = typeof fields[number]
const editing = ref<Field>()
const draft = ref('')
const password = ref('')
const otp = ref('')
const feedback = ref<'idle' | 'loading' | 'success' | 'failure'>('idle')
const icons = { loading: 'processing', success: 'check', failure: 'close' } as const
const message = ref('')
const unconfirmed = ref(false)
const busy = computed(() => feedback.value === 'loading' || feedback.value === 'success')
const isUsername = computed(() => editing.value?.key === 'username')
const current = computed(() => editing.value ? user.value?.[editing.value.key] ?? '' : '')
const dirty = computed(() => draft.value.trim() !== current.value || Boolean(password.value || otp.value))
const canSave = computed(() => !busy.value && !unconfirmed.value && draft.value.trim() !== current.value &&
  (!isUsername.value || (props.totp ? /^\d{6}$/.test(otp.value) : Boolean(password.value))))
let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false

function reset() {
  password.value = ''
  otp.value = ''
  feedback.value = 'idle'
  message.value = ''
  unconfirmed.value = false
}

function open(field: Field) {
  reset()
  editing.value = field
  draft.value = current.value
}

async function save() {
  const field = editing.value
  if (!field || !canSave.value) return
  const value = draft.value.trim()
  feedback.value = 'loading'
  message.value = tr('account.accountProfile.savingField', { field: field.label })
  try {
    const saved = await securityApi.updateProfile(field.key === 'username'
      ? { username: value, ...(props.totp ? { otp: otp.value } : { password: password.value }) }
      : { nickname: value })
    if (user.value?.id === saved.id) {
      user.value = saved
      announceProfileChange()
    }
    if (disposed) return
    draft.value = saved[field.key] ?? ''
    feedback.value = 'success'
    message.value = tr('account.accountProfile.savedField', { field: field.label })
    timer = setTimeout(() => { editing.value = undefined }, 1500)
  } catch (cause) {
    if (disposed) return
    const response = (cause as { response?: { status: number; data?: { code?: string } } }).response
    unconfirmed.value = !response || (response.status >= 500 && response.data?.code !== 'audit_unavailable')
    feedback.value = 'failure'
    message.value = unconfirmed.value ? tr('account.accountProfile.saveResultWeiConfirmQingRefreshMianHeShi') : formError(cause, tr('account.accountProfile.qingJianChaInputHouZhongShi'))
    void showAlert(message.value, tr('account.accountProfile.saveFieldFailed', { field: field.label }))
  } finally {
    password.value = ''
    otp.value = ''
  }
}

onScopeDispose(() => {
  disposed = true
  clearTimeout(timer)
  reset()
})
</script>

<template>
  <div v-if="user">
    <section v-for="field in fields" :key="field.key" class="profile-row">
      <h3>{{ field.label }} <span>{{ user[field.key] || tr('account.accountProfile.weiSettings') }}</span></h3>
      <el-button :aria-label="tr('account.accountProfile.editField', { field: field.label })" @click="open(field)">{{ tr('account.accountProfile.edit') }}</el-button>
    </section>
    <FormDialog
      :model-value="Boolean(editing)" :title="editing ? tr('account.accountProfile.editField', { field: editing.label }) : ''" width="440px"
      :busy="busy" :dirty="dirty" @update:model-value="!$event && (editing = undefined)" @closed="reset"
    >
      <el-form v-if="editing" label-position="top" :disabled="busy || unconfirmed" @submit.prevent="save">
        <el-form-item :label="editing.label">
          <el-input
            v-model="draft" :aria-label="editing.label" :autocomplete="isUsername ? 'username' : 'nickname'"
            :maxlength="isUsername ? 64 : undefined" :placeholder="isUsername ? tr('account.accountProfile.value264WeiZiMuDuanHengXian') : tr('account.accountProfile.keLiuKong')"
            @keyup.enter="save"
          />
        </el-form-item>
        <el-form-item v-if="isUsername" :label="totp ? tr('account.accountProfile.totpVerifyMa') : tr('account.accountProfile.currentMiMa')">
          <el-input
            v-if="totp" v-model="otp" :aria-label="tr('account.accountProfile.totpVerifyMa')" inputmode="numeric"
            autocomplete="one-time-code" maxlength="6" @keyup.enter="save"
          />
          <el-input
            v-else v-model="password" :aria-label="tr('account.accountProfile.currentMiMa')" type="password" autocomplete="current-password" @keyup.enter="save"
          />
        </el-form-item>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="busy" @click="close">{{ tr('account.accountProfile.cancel') }}</el-button>
        <el-button
          :type="feedback === 'failure' ? 'danger' : 'primary'" :disabled="!canSave"
          :aria-label="tr('account.accountProfile.saveField', { field: editing?.label ?? '' })" :aria-busy="feedback === 'loading'"
          aria-describedby="account-profile-save-status" :title="message || undefined" @click="save"
        >
          <span class="save-feedback" :data-feedback="feedback" aria-hidden="true">
            <span>{{ tr('account.accountProfile.save') }}</span>
            <AppIcon v-if="feedback !== 'idle'" :name="icons[feedback]" :size="16" />
          </span>
        </el-button>
        <span id="account-profile-save-status" class="oc-visually-hidden" role="status">{{ message }}</span>
      </template>
    </FormDialog>
  </div>
</template>

<style scoped>
.profile-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 24px 0;
  border-bottom: 1px solid var(--oc-border);
}
.profile-row h3 {
  margin: 0;
  color: var(--oc-text);
  font-size: 15px;
  font-weight: 600;
  overflow-wrap: anywhere;
}
.profile-row h3 span {
  margin-left: 12px;
  color: var(--oc-secondary);
  font-size: 13px;
  font-weight: 400;
}
.profile-row > .el-button { flex-shrink: 0; }
.save-feedback {
  display: inline-grid;
  place-items: center;
}
.save-feedback > * { grid-area: 1 / 1; }
.save-feedback:not([data-feedback='idle']) > span { visibility: hidden; }
.save-feedback[data-feedback='success'] > svg { color: var(--oc-success); }
.save-feedback[data-feedback='failure'] > svg { color: var(--oc-danger-ink); }
.save-feedback[data-feedback='loading'] > svg { animation: profile-save-spin 1s linear infinite; }
@keyframes profile-save-spin {
  to { transform: rotate(360deg); }
}
@media (prefers-reduced-motion: reduce) {
  .save-feedback[data-feedback='loading'] > svg { animation: none; }
}
</style>
