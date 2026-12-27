<script setup lang="ts">
import { computed, onMounted, onScopeDispose, ref } from 'vue'
import { usePageReveal } from '@/composables/usePageReveal'
import { RouterLink, useRoute } from 'vue-router'
import { mcpApi, type ConsentRequest } from '@/apis/mcp'
import AppIcon from '@/components/AppIcon.vue'
import BrandLogo from '@/components/BrandLogo.vue'
import MCPClientLogo from '@/components/MCPClientLogo.vue'
import MCPAccessFields from '@/components/MCPAccessFields.vue'
import MCPExpiry from '@/components/MCPExpiry.vue'
import { useMCPAccess } from '@/composables/useMCPAccess'
import { tr, type MessageKey } from '@/i18n'
import { useAuth } from '@/stores/auth'
import { callbackURL, matchesCallback } from '@/utils/mcp'
import { grantDate, validExpiry } from '@/utils/mcpExpiry'

const { vReveal } = usePageReveal()
const { user } = useAuth()
const { request_id } = useRoute().query
const requestID = typeof request_id === 'string' ? request_id : ''
const request = ref<ConsentRequest>()
const error = ref<MessageKey>()
const note = ref('')
const submitting = ref<'allow' | 'deny'>()
const controller = new AbortController()
let expiry: ReturnType<typeof setTimeout> | undefined

const grantExpiry = ref(grantDate(30))
const form = useMCPAccess(() => request.value?.scopes ?? [])
function disabledDate(value: Date) {
  return !validExpiry(value, request.value?.max_grant_expiry ?? '')
}
const canAllow = computed(() => form.valid && !disabledDate(grantExpiry.value))

function expired() {
  return !request.value || !(Date.parse(request.value.expires_at) > Date.now())
}

async function load() {
  if (window.top !== window.self || !requestID) {
    error.value = 'settings.mcp.invalid'
    return
  }
  error.value = undefined
  try {
    const result = await mcpApi.consent(requestID, controller.signal)
    if (controller.signal.aborted) return
    if (result.user_id !== user.value?.id || !callbackURL(result.redirect_uri)) {
      error.value = 'settings.mcp.invalid'
      return
    }
    request.value = result
    if (expired()) error.value = 'settings.mcp.invalid'
    else expiry = setTimeout(() => { error.value = 'settings.mcp.invalid' }, Date.parse(result.expires_at) - Date.now())
  } catch (cause) {
    const status = (cause as { response?: { status: number } }).response?.status
    error.value = status && status < 500 ? 'settings.mcp.invalid' : 'common.forms.requestFailed'
  }
}

async function decide(allow: boolean) {
  if (!request.value || error.value || submitting.value || (allow && (!canAllow.value || disabledDate(grantExpiry.value)))) return
  if (expired() || request.value.user_id !== user.value?.id || window.top !== window.self) {
    error.value = 'settings.mcp.invalid'
    return
  }
  clearTimeout(expiry)
  submitting.value = allow ? 'allow' : 'deny'
  try {
    const text = note.value.trim()
    const result = await mcpApi.decide(requestID, allow
      ? { allow, ...(text && { note: text }), expires_at: grantExpiry.value.toISOString(), ...form.access }
      : { allow })
    if (controller.signal.aborted) return
    if (!matchesCallback(request.value.redirect_uri, result.redirect_uri)) {
      error.value = 'settings.mcp.unknown'
      return
    }
    const policy = document.createElement('meta')
    policy.name = 'referrer'
    policy.content = 'no-referrer'
    document.head.append(policy)
    window.location.replace(result.redirect_uri)
  } catch (cause) {
    // A dropped response can mean the grant was already created. Never resubmit.
    const status = (cause as { response?: { status: number } }).response?.status
    error.value = status && status < 500 ? 'settings.mcp.invalid' : 'settings.mcp.unknown'
  }
}

onMounted(load)
onScopeDispose(() => {
  clearTimeout(expiry)
  controller.abort()
})
</script>

<template>
  <main class="consent-page">
    <article v-reveal:page aria-labelledby="consent-title">
      <header>
        <BrandLogo />
        <span>{{ tr('account.loginView.username') }} <bdi>{{ user?.username }}</bdi></span>
      </header>
      <h1 id="consent-title">{{ tr('settings.mcp.authorize') }}</h1>
      <template v-if="error">
        <p role="alert" class="oc-state-error">{{ tr(error) }}</p>
        <el-button v-if="error === 'common.forms.requestFailed'" type="primary" link @click="load">
          {{ tr('common.collectionState.retry') }}
        </el-button>
        <RouterLink v-else :to="{ name: 'authorized-apps' }">{{ tr('settings.mcp.apps') }}</RouterLink>
      </template>
      <p v-else-if="!request" role="status">{{ tr('common.collectionState.loading') }}</p>
      <template v-else>
        <div class="client">
          <div class="client-name">
            <MCPClientLogo :registration="request.registration" :request-id="requestID" />
            <div>
              <strong><bdi>{{ request.client_name }}</bdi></strong>
              <p v-if="request.registration === 'dcr'">{{ tr('settings.mcp.dcr') }}</p>
            </div>
          </div>
          <dl>
            <dt>{{ tr('settings.mcp.clientID') }}</dt>
            <dd dir="ltr">{{ request.client_id }}</dd>
            <dt>{{ tr('settings.mcp.callback') }}</dt>
            <dd dir="ltr">{{ request.redirect_uri }}</dd>
          </dl>
        </div>

        <section class="grant-note">
          <label for="grant-note">{{ tr('settings.mcp.noteOptional') }}</label>
          <el-input
            id="grant-note" v-model="note" maxlength="64" autocomplete="off" :disabled="!!submitting"
            :placeholder="tr('settings.mcp.noteExample')"
          />
        </section>

        <MCPAccessFields :form="form" :disabled="!!submitting" />
        <MCPExpiry v-model="grantExpiry" :limit="request.max_grant_expiry" :disabled="!!submitting" />
        <aside>
          <AppIcon name="warning" :size="18" />
          <div>
            {{ tr('settings.mcp.warning') }}
            <strong v-if="form.grant.scopes.includes('ssh.certificates')">{{ tr('settings.mcp.sshCertificateHint') }}</strong>
            <strong v-if="form.grant.scopes.includes('shell')">{{ tr('settings.mcp.shellHint') }}</strong>
          </div>
        </aside>
        <footer>
          <el-button :disabled="!!submitting" :loading="submitting === 'deny'" @click="decide(false)">
            {{ tr('settings.mcp.deny') }}
          </el-button>
          <el-button type="primary" :disabled="!!submitting || !canAllow" :loading="submitting === 'allow'" @click="decide(true)">
            {{ tr('settings.mcp.allow') }}
          </el-button>
        </footer>
      </template>
    </article>
  </main>
</template>

<style scoped>
.consent-page {
  min-height: 100vh;
  padding: 0 32px 36px;
  background: var(--oc-surface);
  line-height: 1.55;
}
article { max-width: 688px; margin: 0 auto; overflow-wrap: anywhere; }
header, footer { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
header { padding: 20px 0; margin-bottom: 24px; border-bottom: 1px solid var(--oc-border); color: var(--oc-muted); font-size: 13px; }
header bdi { margin-left: 4px; color: var(--oc-text); }
.brand-logo { width: 136px; }
h1, dl, dd, p { margin: 0; }
h1 { margin-bottom: 16px; font-size: 24px; }
.client { padding-bottom: 20px; border-bottom: 1px solid var(--oc-border); }
.client-name { display: flex; align-items: center; gap: 12px; }
.client-name p { margin-top: 0; }
.client strong { font-size: 16px; }
p, dl, aside { font-size: 13px; }
p:not(.oc-state-error), dt { color: var(--oc-muted); }
p { margin-top: 4px; }
dl { display: grid; grid-template-columns: fit-content(38%) 1fr; gap: 4px 14px; margin-top: 8px; }
dd { font-family: var(--oc-mono); }
section { margin-top: 18px; }
.grant-note { padding-bottom: 18px; border-bottom: 1px solid var(--oc-border); }
.grant-note label { display: block; margin-bottom: 8px; font-size: 15px; font-weight: 600; }
aside {
  display: flex;
  gap: 10px;
  margin-top: 20px;
  padding-top: 18px;
  border-top: 1px solid var(--oc-border);
  color: var(--oc-danger-ink);
  text-wrap: pretty;
}
aside svg { flex-shrink: 0; margin-top: 1px; }
aside strong { display: block; margin-top: 4px; }
a { display: inline-block; margin-top: 14px; color: var(--oc-action-ink); }
footer { margin-top: 20px; justify-content: flex-end; }
footer .el-button { min-width: 92px; margin: 0; }
@media (max-width: 540px) {
  .consent-page { padding: 0 18px max(22px, env(safe-area-inset-bottom)); }
  header { padding: 16px 0; margin-bottom: 18px; }
  h1 { font-size: 21px; }
  dl { grid-template-columns: 1fr; gap: 0; }
  dt { margin-top: 4px; }
  footer .el-button { flex: 1; min-height: 40px; }
}
</style>
