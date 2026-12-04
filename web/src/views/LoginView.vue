<script setup lang="ts">
import { selectLoginLocale, tr } from '@/i18n'
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { loginDestination } from '@/router'
import { useAuth } from '@/stores/auth'
import { passkeyError, passkeyLogin, securityApi } from '@/apis/security'
import { formError } from '@/utils/forms'
import { useAlertDialog } from '@/utils/dialogs'
import BrandLogo from '@/components/BrandLogo.vue'
import LanguagePicker from '@/components/LanguagePicker.vue'

const auth = useAuth()
const route = useRoute()
const router = useRouter()
const username = ref('')
const password = ref('')
const otp = ref('')
const loading = ref(false)
const pending = ref(false)
const confirmedNotice = ref('')
const hasPasskey = ref(false)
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
  if (loading.value) return
  if (pending.value ? !/^\d{6}$/.test(otp.value) : !username.value || !password.value) {
    void alertDialog(pending.value ? tr('account.loginView.enter6WeiVerifyMa') : tr('account.loginView.enterUsernameHeMiMa'), tr('account.loginView.signIn'))
    return
  }
  loading.value = true
  try {
    if (pending.value) {
      await auth.adoptUser(await securityApi.otpLogin(otp.value))
      await router.replace(destination())
    } else {
      const result = await auth.login(username.value, password.value)
      password.value = ''
      if ('second_factor' in result) {
        pending.value = true
        hasPasskey.value = result.passkey
      } else await router.replace(destination())
    }
  } catch (cause) {
    void alertDialog(formError(cause, tr('account.loginView.loginFailed')), tr('account.loginView.signIn'))
    if (pending.value) {
      pending.value = false
      hasPasskey.value = false
    }
  } finally {
    loading.value = false
    otp.value = ''
  }
}
async function withPasskey() {
  if (loading.value) return
  loading.value = true
  try {
    await auth.adoptUser(await passkeyLogin(controller.signal))
    if (!disposed) await router.replace(destination())
  } catch (cause) {
    let message = passkeyError(cause)
    try {
      await readPending()
    } catch (failure) {
      message = formError(failure, tr('account.loginView.cannotReadErCiVerifyStatusHouZhongShi'))
    }
    void alertDialog(message, tr('account.loginView.tongXingMiYaoSignIn'))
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
  otp.value = ''
  try {
    await securityApi.cancel()
    pending.value = false
  } catch (cause) {
    void alertDialog(formError(cause, tr('account.loginView.cannotTuiChuErCiVerifyRefreshHeShi')), tr('account.loginView.tuiChuErCiVerify'))
  } finally {
    loading.value = false
  }
}
async function readPending() {
  const state = await securityApi.pending()
  pending.value = state.pending
  hasPasskey.value = state.passkey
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
  otp.value = ''
})
</script>

<template>
  <div class="login-page">
    <LanguagePicker class="login-language" :disabled="loading" @select="selectLoginLocale" />
    <form class="login-card" @submit.prevent="onSubmit">
      <div class="brand"><BrandLogo variant="horizontal" class="login-logo" /></div>
      <h1 class="login-title" aria-live="polite">{{ pending ? tr('account.loginView.erCiVerify') : confirmedNotice || tr('account.loginView.signIn') }}</h1>
      <template v-if="!pending">
        <el-input
          v-model="username"
          :placeholder="tr('account.loginView.username')"
          autocomplete="username"
          :aria-label="tr('account.loginView.username')"
          size="large"
          class="field"
          :disabled="loading"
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
          :disabled="loading"
        />
      </template>
      <el-button
        v-if="pending && hasPasskey"
        size="large"
        type="primary"
        class="pending-passkey"
        :loading="loading"
        @click="withPasskey"
        >{{ tr('account.loginView.shiYongPasskeyVerify') }}</el-button
      >
      <el-input
        v-if="pending"
        v-model="otp"
        :placeholder="tr('account.loginView.totpVerifyMa')"
        :aria-label="tr('account.loginView.totpVerifyMa')"
        inputmode="numeric"
        autocomplete="one-time-code"
        maxlength="6"
        size="large"
        class="field"
        :disabled="loading"
      />
      <el-button
        :type="pending && hasPasskey ? 'default' : 'primary'"
        native-type="submit"
        size="large"
        :loading="loading"
        class="submit"
        >{{ pending ? tr('account.loginView.verifyTotp') : tr('account.loginView.signIn') }}</el-button
      >
      <template v-if="!pending">
        <el-button
          v-if="options.passkey"
          size="large"
          class="alternative"
          :disabled="loading"
          @click="withPasskey"
          >{{ tr('account.loginView.shiYongPasskeySignIn') }}</el-button
        >
        <el-button
          v-if="options.github"
          size="large"
          class="alternative"
          :disabled="loading"
          @click="github"
          >{{ tr('account.loginView.shiYongGithubSignIn') }}</el-button
        >
      </template>
      <el-button v-else link class="back" :disabled="loading" @click="back">{{ tr('account.loginView.returnSignIn') }}</el-button>
    </form>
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
.pending-passkey {
  width: 100%;
  margin: 0 0 16px !important;
}
.back {
  margin-top: 16px;
}
</style>
