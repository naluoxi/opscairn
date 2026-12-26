<script setup lang="ts">
import { selectLoginLocale, tr } from '@/i18n'
import { usePageReveal } from '@/composables/usePageReveal'
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { loginDestination } from '@/router'
import { useAuth } from '@/stores/auth'
import { passkeyError, passkeyLogin, securityApi, supportsPasskeys, type Proof } from '@/apis/security'
import { formError } from '@/utils/forms'
import { useAlertDialog } from '@/utils/dialogs'
import BrandLogo from '@/components/BrandLogo.vue'
import LanguagePicker from '@/components/LanguagePicker.vue'
import VerificationDialog from '@/components/VerificationDialog.vue'

const { vReveal } = usePageReveal()
const auth = useAuth()
const route = useRoute()
const router = useRouter()
const username = ref('')
const password = ref('')
const loading = ref(false)
const pending = ref(false)
const confirmedNotice = ref('')
const hasPasskey = ref(false)
const factorError = ref('')
const options = ref({ passkey: false, github: false })
const alertDialog = useAlertDialog()
const controller = new AbortController()
function destination() {
  const saved = route.query.oauth ? sessionStorage.getItem('opscairn:login-redirect') : undefined
  if (saved) sessionStorage.removeItem('opscairn:login-redirect')
  return loginDestination(saved ?? route.query.redirect)
}
let disposed = false

async function onSubmit() {
  if (loading.value || pending.value) return
  if (!username.value || !password.value) {
    void alertDialog(tr('account.loginView.enterUsernameHeMiMa'), tr('account.loginView.signIn'))
    return
  }
  loading.value = true
  try {
    const result = await auth.login(username.value, password.value)
    password.value = ''
    if ('second_factor' in result) {
      factorError.value = ''
      hasPasskey.value = result.passkey && supportsPasskeys()
      pending.value = true
    } else await router.replace(destination())
  } catch (cause) {
    void alertDialog(formError(cause, tr('account.loginView.loginFailed')), tr('account.loginView.signIn'))
  } finally {
    loading.value = false
  }
}

async function verifyOTP({ otp }: Proof) {
  if (!otp || loading.value || !pending.value) return
  loading.value = true
  factorError.value = ''
  try {
    await auth.adoptUser(await securityApi.otpLogin(otp))
    await router.replace(destination())
  } catch (cause) {
    factorError.value = formError(cause, tr('account.loginView.loginFailed'))
    await checkFactorFailure(factorError.value)
  } finally {
    loading.value = false
  }
}

async function checkFactorFailure(message: string) {
  // Offer another factor while the primary sign-in is still valid.
  try {
    await readPending()
  } catch (cause) {
    message = formError(cause, tr('account.loginView.cannotReadErCiVerifyStatusHouZhongShi'))
  }
  if (!pending.value) void alertDialog(message, tr('account.loginView.signIn'))
}

async function signInWithPasskey(signal: AbortSignal) {
  const user = await passkeyLogin(signal)
  if (disposed || signal.aborted) return
  await auth.adoptUser(user)
  if (!disposed) await router.replace(destination())
}

async function verifyPendingPasskey(signal: AbortSignal) {
  try {
    await signInWithPasskey(signal)
  } catch (cause) {
    if (disposed || signal.aborted) return
    if (!(cause instanceof DOMException)) await checkFactorFailure(passkeyError(cause))
    throw cause
  }
}

async function withPasskey() {
  if (loading.value || pending.value) return
  loading.value = true
  try {
    await signInWithPasskey(controller.signal)
  } catch (cause) {
    if (!disposed) void alertDialog(passkeyError(cause), tr('account.loginView.tongXingMiYaoSignIn'))
  } finally {
    loading.value = false
  }
}
async function github() {
  if (loading.value) return
  loading.value = true
  try {
    sessionStorage.setItem('opscairn:login-redirect', loginDestination(route.query.redirect))
    const result = await securityApi.githubLogin()
    window.location.assign(result.url)
  } catch (cause) {
    void alertDialog(formError(cause, tr('account.loginView.cannotOpenGithubSignInQingZhongShi')), tr('account.loginView.githubSignIn'))
    loading.value = false
  }
}
async function back() {
  if (loading.value) return
  loading.value = true
  try {
    await securityApi.cancel()
    pending.value = false
  } catch (cause) {
    factorError.value = formError(cause, tr('account.loginView.cannotTuiChuErCiVerifyRefreshHeShi'))
  } finally {
    loading.value = false
  }
}
async function readPending() {
  const state = await securityApi.pending()
  pending.value = state.pending
  hasPasskey.value = state.passkey && supportsPasskeys()
}
onMounted(async () => {
  const sessionNotice = auth.takeLoginNotice()
  if (sessionNotice?.confirmed) confirmedNotice.value = sessionNotice.message
  let notice = sessionNotice && !sessionNotice.confirmed ? sessionNotice.message : ''
  const oauth = route.query.oauth
  if (typeof oauth === 'string' && ['success', 'failed', 'cancelled', 'bound'].includes(oauth)) {
    const redirect = destination()
    if (oauth === 'success') {
      try {
        await auth.adoptUser(await (await import('@/apis/auth')).authApi.me())
        await router.replace(redirect)
        return
      } catch (cause) {
        notice = formError(cause, tr('account.loginView.cannotConfirmGithubSignInResultAgainSignIn'))
      }
    }
    if (oauth === 'failed') notice = tr('account.loginView.githubVerifyFailedQingAgainSignIn')
    if (oauth === 'cancelled') notice = tr('account.loginView.githubGrantYiCancel')
    if (oauth === 'bound') confirmedNotice.value = tr('account.loginView.githubYiBangDingQingAgainSignIn')
    const query = { ...route.query }
    delete query.oauth
    await router.replace({ name: 'login', query: { ...query, redirect } })
  }
  try {
    options.value = await securityApi.options()
  } catch (cause) {
    notice ||= formError(cause, tr('account.loginView.qiTaSignInFangShiZanUnavailable'))
  }
  try {
    await readPending()
  } catch (cause) {
    notice ||= formError(cause, tr('account.loginView.cannotReadErCiVerifyStatusHouZhongShi'))
  }
  if (notice) void alertDialog(notice, tr('account.loginView.signIn'))
})
onBeforeUnmount(() => {
  disposed = true
  controller.abort()
  password.value = ''
})
</script>

<template>
  <div class="login-page">
    <LanguagePicker class="login-language" :disabled="loading" @select="selectLoginLocale" />
    <form v-reveal:page class="login-card" @submit.prevent="onSubmit">
      <div class="brand"><BrandLogo variant="horizontal" class="login-logo" /></div>
      <h1 class="login-title" aria-live="polite">{{ confirmedNotice || tr('account.loginView.signIn') }}</h1>
      <el-input
        v-model="username"
        :placeholder="tr('account.loginView.username')"
        autocomplete="username"
        :aria-label="tr('account.loginView.username')"
        size="large"
        class="field"
        :disabled="loading || pending"
      />
      <el-input
        v-model="password"
        type="password"
        :placeholder="tr('account.loginView.password')"
        autocomplete="current-password"
        :aria-label="tr('account.loginView.password')"
        size="large"
        show-password
        class="field"
        :disabled="loading || pending"
      />
      <el-button type="primary" native-type="submit" size="large" class="submit" :loading="loading" :disabled="pending">
        {{ tr('account.loginView.signIn') }}
      </el-button>
      <el-button v-if="options.passkey && supportsPasskeys()" size="large" class="alternative" :disabled="loading || pending" @click="withPasskey">
        {{ tr('account.loginView.shiYongPasskeySignIn') }}
      </el-button>
      <el-button v-if="options.github" size="large" class="alternative" :disabled="loading || pending" @click="github">
        {{ tr('account.loginView.shiYongGithubSignIn') }}
      </el-button>
    </form>
    <VerificationDialog
      :open="pending"
      :primary="hasPasskey ? 'passkey' : 'totp'"
      :verify-passkey="verifyPendingPasskey"
      :busy="loading"
      :error="factorError"
      :confirm-label="tr('account.loginView.verifyTotp')"
      @submit="verifyOTP"
      @close="back"
      @clear-error="factorError = ''"
    />
  </div>
</template>

<style scoped>
.login-page {
  position: relative;
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--oc-bg);
  padding: 20px;
  box-sizing: border-box;
}
.login-page > .login-language {
  position: absolute;
  inset-block-start: max(16px, env(safe-area-inset-top));
  inset-inline-end: max(16px, env(safe-area-inset-right));
}

.login-card {
  width: 360px;
  max-width: 100%;
  padding: 36px 32px 32px;
  box-sizing: border-box;
  background: var(--oc-surface);
  border: 1px solid var(--oc-border);
  border-radius: 8px;
}
.brand {
  display: flex;
  align-items: center;
  justify-content: center;
  margin-bottom: 24px;
}
.login-logo {
  width: 190px;
}
.login-title {
  font-size: 18px;
  font-weight: 600;
  color: var(--oc-text);
  margin: 0 0 24px;
}
.field {
  margin-bottom: 14px;
}
.submit {
  width: 100%;
  margin-top: 6px;
}
.alternative {
  width: 100%;
  margin: 12px 0 0 !important;
}
</style>
