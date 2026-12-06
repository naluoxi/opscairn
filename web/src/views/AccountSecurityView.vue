<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useAuth } from '@/stores/auth'
import { passkeyError, registerPasskey, securityApi, type SecurityStatus } from '@/apis/security'
import { formError } from '@/utils/forms'
import CollectionState from '@/components/CollectionState.vue'
import ActionVerificationDialog from '@/components/ActionVerificationDialog.vue'
import AccountProfile from '@/components/AccountProfile.vue'
import FormDialog from '@/components/FormDialog.vue'
import PasswordChange from '@/components/PasswordChange.vue'

const auth = useAuth()
const verification = ref<InstanceType<typeof ActionVerificationDialog>>()
const status = ref<SecurityStatus>()
const loading = ref(false)
const failed = ref(false)
const busy = ref(false)
const passwordOpen = ref(false)
const mode = ref('')
const selected = ref('')
const name = ref('')
const originalName = ref('')
const password = ref('')
const otp = ref('')
const error = ref('')
const uncertain = ref(false)
const setup = ref<{ secret: string; qr: string }>()
const controller = new AbortController()
const titles: Record<string, string> = {
  get enable() { return tr('account.accountSecurityView.enableTotp') },
  get disable() { return tr('account.accountSecurityView.guanBiTotp') },
  get register() { return tr('account.accountSecurityView.tianJiaPasskey') },
  get rename() { return tr('account.accountSecurityView.zhongMingMingPasskey') },
  get delete() { return tr('account.accountSecurityView.diaoXiaoPasskey') },
  get bind() { return tr('account.accountSecurityView.bangDingGithub') },
  get unbind() { return tr('account.accountSecurityView.jieBangGithub') },
}
const title = computed(() => titles[mode.value] ?? '')
const totpFlow = computed(() => mode.value === 'enable' || mode.value === 'disable')
const needsOTP = computed(() => mode.value === 'disable' || Boolean(setup.value))
const dirty = computed(() => Boolean(password.value || otp.value || name.value !== originalName.value || setup.value))
let disposed = false

async function load() {
  loading.value = true
  failed.value = false
  try {
    status.value = await securityApi.status()
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}
function clear() {
  password.value = ''
  otp.value = ''
  setup.value = undefined
  name.value = ''
  originalName.value = ''
  error.value = ''
  uncertain.value = false
}
function open(action: string, id = '', label = '') {
  clear()
  selected.value = id
  name.value = label
  originalName.value = label
  mode.value = action
}
function relogin() {
  const notice = uncertain.value ? tr('account.accountSecurityView.zhangHaoAnQuanSettingsDeInHeShi') : tr('account.accountSecurityView.anQuanSettingsYiUpdateQingAgainSignIn')
  const confirmed = !uncertain.value
  clear()
  mode.value = ''
  auth.clearSession(notice, confirmed)
}
async function save() {
  if (busy.value || uncertain.value || !status.value) return
  if (needsOTP.value && !/^\d{6}$/.test(otp.value)) {
    error.value = tr('account.accountSecurityView.enter6WeiTotpVerifyMa')
    return
  }
  if (totpFlow.value && !needsOTP.value && !password.value) {
    error.value = tr('account.accountSecurityView.enterCurrentMiMa')
    return
  }
  if (['register', 'rename'].includes(mode.value) && !name.value.trim()) {
    error.value = tr('account.accountSecurityView.enterName')
    return
  }
  busy.value = true
  error.value = ''
  try {
    if (mode.value === 'enable' && !setup.value) {
      setup.value = await securityApi.action('totp/begin', { password: password.value })
      password.value = ''
      return
    }
    if (totpFlow.value) {
      await securityApi.action(mode.value === 'enable' ? 'totp/finish' : 'totp/disable', { otp: otp.value })
    } else {
      if (!verification.value) return
      const label = name.value.trim()
      if (mode.value === 'register') {
        const options = await verification.value.run(proof => securityApi.beginRegistration(label, proof))
        if (!options || disposed) return
        await registerPasskey(options, controller.signal)
      } else if (mode.value === 'bind') {
        const result = await verification.value.run(proof => securityApi.action<{ url: string }>('github/bind', proof))
        if (result && !disposed) window.location.assign(result.url)
        return
      } else {
        const path = mode.value === 'unbind' ? 'github/unbind' : `passkeys/${encodeURIComponent(selected.value)}/${mode.value}`
        const data = mode.value === 'rename' ? { name: label } : {}
        const result = await verification.value.run(proof => securityApi.action(path, { ...data, ...proof }))
        if (!result) return
      }
    }
    if (disposed) return
    if (mode.value === 'rename') {
      mode.value = ''
      clear()
      await load()
    } else relogin()
  } catch (cause) {
    if (disposed) return
    error.value = mode.value === 'register' ? passkeyError(cause) : formError(cause)
    const response = (cause as { response?: { status?: number; data?: { code?: string } } })
      .response
    if (
      (!response && !(cause instanceof DOMException)) ||
      ((response?.status ?? 0) >= 500 && response?.data?.code !== 'audit_unavailable')
    ) {
      uncertain.value = true
      error.value = tr('account.accountSecurityView.resultWeiConfirmQingAgainSignInHeShi')
    }
    if (mode.value === 'enable' && setup.value) setup.value = undefined
  } finally {
    busy.value = false
    otp.value = ''
    password.value = ''
  }
}
onMounted(load)
onBeforeUnmount(() => {
  disposed = true
  controller.abort()
  clear()
})
</script>

<template>
  <section class="account-security">
    <CollectionState
      :loading="loading"
      :error="failed ? tr('account.accountSecurityView.zhangHaoAnQuanSettingsLoadFailed') : ''"
      :count="status ? 1 : 0"
      @retry="load"
    >
      <template v-if="status">
        <AccountProfile />
        <section class="security-section security-section--divided">
          <div class="section-heading">
            <h3>{{ tr('account.accountSecurityView.password') }}</h3>
            <el-button @click="passwordOpen = true">{{ tr('account.accountSecurityView.editMiMa') }}</el-button>
          </div>
        </section>
        <section class="security-section security-section--divided">
          <div class="section-heading">
            <h3>
              TOTP <span class="state">{{ status.totp ? tr('account.accountSecurityView.enabled') : tr('account.accountSecurityView.disabled') }}</span>
            </h3>
            <el-button
              v-if="!status.totp"
              :disabled="!status.totp_available"
              @click="open('enable')"
              >{{ tr('account.accountSecurityView.enable') }}</el-button
            >
            <el-button v-else type="danger" :disabled="status.passkeys.length > 0" @click="open('disable')"
              >{{ tr('account.accountSecurityView.close') }}</el-button
            >
          </div>
          <p v-if="status.passkeys.length" class="necessary-note">
            {{ tr('account.accountSecurityView.guanBiTotpQianXuZhuQuanBuPasskey') }}
          </p>
          <p v-if="!status.totp_available" class="necessary-note">{{ tr('account.accountSecurityView.fuWuDuanWeiConfigPingZhuMiYao') }}</p>
        </section>
        <section class="security-section">
          <div class="section-heading">
            <h3>Passkey</h3>
            <el-button
              :disabled="!status.totp || !status.passkey_available"
              @click="open('register')"
              >{{ tr('account.accountSecurityView.tianJiaPasskey') }}</el-button
            >
          </div>
          <p v-if="!status.totp" class="necessary-note">{{ tr('account.accountSecurityView.enableTotpHouKeTianJiaPasskey') }} <el-button v-if="status.totp_available" link type="primary" @click="open('enable')">{{ tr('account.accountSecurityView.settingsTotp') }}</el-button></p>
          <p v-else-if="!status.passkey_available" class="necessary-note">{{ tr('account.accountSecurityView.fuWuDuanWeiConfigPasskey') }}</p>
          <el-table v-if="status.passkeys.length" v-responsive-table :data="status.passkeys" class="passkeys-table oc-list-surface">
            <el-table-column class-name="oc-mobile-primary" prop="name" :label="tr('account.accountSecurityView.name')" min-width="140" />
            <el-table-column class-name="oc-mobile-full" prop="rp_id" label="RP ID" min-width="160" />
            <el-table-column class-name="oc-mobile-full" :label="tr('account.accountSecurityView.lastUsed')" min-width="160"
              ><template #default="{ row }">{{
                row.last_used_at ? new Date(row.last_used_at).toLocaleString(locale) : tr('account.accountSecurityView.notYetShiYong')
              }}</template></el-table-column
            >
            <el-table-column :label="tr('account.accountSecurityView.actions')" width="150" fixed="right" class-name="passkey-actions oc-mobile-actions">
              <template #default="{ row }">
                <el-button link @click="open('rename', row.id, row.name)">{{ tr('account.accountSecurityView.zhongMingMing') }}</el-button>
                <el-button link type="danger" @click="open('delete', row.id, row.name)">{{ tr('account.accountSecurityView.diaoXiao') }}</el-button>
              </template>
            </el-table-column>
          </el-table>
        </section>
        <section class="security-section">
          <div class="section-heading">
            <h3>
              GitHub <span class="state">{{ status.github_login || tr('account.accountSecurityView.weiBangDing') }}</span>
            </h3>
            <el-button
              v-if="!status.github_login"
              :disabled="!status.github_available"
              @click="open('bind')"
              >{{ tr('account.accountSecurityView.bangDing') }}</el-button
            ><el-button v-else type="danger" @click="open('unbind')">{{ tr('account.accountSecurityView.jieBang') }}</el-button>
          </div>
        </section>
      </template>
    </CollectionState>
    <PasswordChange v-model="passwordOpen" />
    <ActionVerificationDialog ref="verification" />
    <FormDialog
      :model-value="Boolean(mode)"
      :title="title"
      width="440px"
      :busy="busy"
      :dirty="dirty"
      @update:model-value="!$event && (mode = '')"
      @closed="clear"
    >
      <p v-if="mode === 'delete'" class="risk">{{ tr('account.accountSecurityView.diaoXiaoHouJiangCannotSignIn', { name }) }}</p>
      <p v-if="mode !== 'rename'" class="necessary-note">{{ tr('account.accountSecurityView.wanChengHouSuoYouDeviceAgainSignIn') }}</p>
      <el-form label-position="top" @submit.prevent="save">
        <el-form-item v-if="['register', 'rename'].includes(mode)" :label="tr('account.accountSecurityView.name')"
          ><el-input v-model="name" maxlength="64" :disabled="busy" :aria-label="tr('account.accountSecurityView.passkeyName')"
        /></el-form-item>
        <div v-if="setup" class="totp-setup">
          <img :src="setup.qr" :alt="tr('account.accountSecurityView.totpPeiDuiErWeiMa')" /><code>{{ setup.secret }}</code>
        </div>
        <el-form-item v-if="totpFlow" :label="needsOTP ? tr('account.accountSecurityView.totpVerifyMa') : tr('account.accountSecurityView.currentMiMa')">
          <el-input
            v-if="needsOTP"
            v-model="otp"
            inputmode="numeric"
            autocomplete="one-time-code"
            maxlength="6"
            :disabled="busy"
            :aria-label="tr('account.accountSecurityView.totpVerifyMa')"
            @keyup.enter="save"
          />
          <el-input
            v-else
            v-model="password"
            type="password"
            autocomplete="current-password"
            :disabled="busy"
            :aria-label="tr('account.accountSecurityView.currentMiMa')"
            @keyup.enter="save"
          />
        </el-form-item>
        <p v-if="error" class="security-error" role="alert">{{ error }}</p>
      </el-form>
      <template #footer="{ close }"
        ><el-button v-if="uncertain" type="primary" @click="relogin">{{ tr('account.accountSecurityView.againSignInHeShi') }}</el-button
        ><template v-else
          ><el-button :disabled="busy" @click="close">{{ tr('account.accountSecurityView.cancel') }}</el-button
          ><el-button class="oc-stable-loading" :type="['disable', 'delete', 'unbind'].includes(mode) ? 'danger' : 'primary'" :loading="busy" :aria-busy="busy" @click="save">{{
            mode === 'enable' && !setup ? tr('account.accountSecurityView.xiaYiBu') : tr('account.accountSecurityView.confirm')
          }}</el-button></template
        ></template
      >
    </FormDialog>
  </section>
</template>

<style scoped>
.account-security {
  max-width: 1100px;
}
.security-section {
  padding: 24px 0;
}
.security-section--divided {
  border-bottom: 1px solid var(--oc-border);
}
.section-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
}
h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}
.state {
  margin-left: 14px;
  font-size: 13px;
  color: var(--oc-secondary);
  font-weight: 400;
}
.necessary-note {
  color: var(--oc-secondary);
  font-size: 13px;
  margin: 12px 0;
}
.passkeys-table {
  margin-top: 20px;
}
.passkeys-table :deep(td.passkey-actions .cell) {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
}
.security-error,
.risk {
  color: var(--el-color-danger);
  font-size: 13px;
}
.totp-setup {
  display: flex;
  align-items: center;
  flex-direction: column;
  gap: 12px;
  margin-bottom: 20px;
}
.totp-setup code {
  overflow-wrap: anywhere;
}
.totp-setup img {
  width: 200px;
  height: 200px;
}

@media (max-width: 640px) {
  .section-heading {
    flex-wrap: wrap;
    gap: 12px;
  }

  .section-heading h3 {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .state {
    display: inline-block;
    margin-left: 8px;
  }

  .risk,
  .necessary-note {
    overflow-wrap: anywhere;
    line-height: 1.6;
  }
}
</style>
