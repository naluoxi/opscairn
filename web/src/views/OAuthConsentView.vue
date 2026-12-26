<script setup lang="ts">
import { computed, onMounted, onScopeDispose, reactive, ref, watch } from 'vue'
import { usePageReveal } from '@/composables/usePageReveal'
import { RouterLink, useRoute } from 'vue-router'
import { mcpApi, type ConsentRequest, type GrantAccess } from '@/apis/mcp'
import AppIcon from '@/components/AppIcon.vue'
import BrandLogo from '@/components/BrandLogo.vue'
import ResourceSelect from '@/components/ResourceSelect.vue'
import { useMCPResources } from '@/composables/useMCPResources'
import { tr, type MessageKey } from '@/i18n'
import { useAuth } from '@/stores/auth'
import { availableScopes, callbackURL, consentAccess, matchesCallback, scopeLabels, scopeTargets } from '@/utils/mcp'

const { vReveal } = usePageReveal()
const { user } = useAuth()
const { request_id } = useRoute().query
const requestID = typeof request_id === 'string' ? request_id : ''
const request = ref<ConsentRequest>()
const error = ref<MessageKey>()
const submitting = ref<'allow' | 'deny'>()
const controller = new AbortController()
let expiry: ReturnType<typeof setTimeout> | undefined

// Keep the selected day in local time until the final API request.
const today = new Date()
const grantExpiry = ref(new Date(today.getFullYear(), today.getMonth(), today.getDate() + 30))
function disabledDate(value: Date) {
  const limit = Date.parse(request.value?.max_grant_expiry ?? '')
  return !(value?.getTime() > Date.now() && value.getTime() <= limit)
}
const grant = reactive<GrantAccess>({ scopes: [], all_resources: false, host_ids: [], database_ids: [] })
const choices = computed(() => availableScopes(request.value?.scopes ?? []))
watch(() => grant.scopes.includes('files.read'), readable => {
  if (!readable) grant.scopes = grant.scopes.filter(scope => scope !== 'files.write')
}, { flush: 'sync' })
const selectedAll = computed(() => choices.value.length === grant.scopes.length)
const targets = computed(() => scopeTargets(grant.scopes))
const { hosts, databases } = useMCPResources()
const selectors = computed(() => [
  {
    field: 'host_ids' as const, label: tr('settings.mcp.hosts'), list: hosts, visible: targets.value.hosts,
    required: targets.value.requireHosts,
  },
  {
    field: 'database_ids' as const, label: tr('settings.mcp.databases'), list: databases,
    visible: targets.value.databases, required: true,
  },
].filter(item => item.visible))
const access = computed(() => consentAccess(grant))
const tooMany = computed(() => access.value.host_ids.length + access.value.database_ids.length > 1000)
const canAllow = computed(() => !disabledDate(grantExpiry.value) && grant.scopes.length > 0 && !tooMany.value && (grant.all_resources
  || selectors.value.every(item => !item.required || grant[item.field].length > 0)))

watch(targets, (current, previous) => {
  if (!current.hosts) grant.host_ids = []
  if (!current.databases) grant.database_ids = []
  if (current.hosts !== previous.hosts || current.databases !== previous.databases) grant.all_resources = false
})
watch([selectors, () => grant.all_resources], () => {
  if (!grant.all_resources) for (const item of selectors.value) void item.list.load()
})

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
    const result = await mcpApi.decide(requestID, allow ? { allow, expires_at: grantExpiry.value.toISOString(), ...access.value } : { allow })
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
          <strong><bdi>{{ request.client_name }}</bdi></strong>
          <p>{{ request.registration === 'cimd' ? tr('settings.mcp.cimd') : tr('settings.mcp.dcr') }}</p>
          <dl>
            <dt>{{ tr('settings.mcp.clientID') }}</dt>
            <dd dir="ltr">{{ request.client_id }}</dd>
            <dt>{{ tr('settings.mcp.callback') }}</dt>
            <dd dir="ltr">{{ request.redirect_uri }}</dd>
          </dl>
        </div>

        <section>
          <div class="row">
            <h2>{{ tr('settings.mcp.scopes') }}</h2>
            <el-button
              v-if="choices.length !== 1 || choices[0] !== 'ssh.certificates'"
              link type="primary" :disabled="!!submitting" @click="grant.scopes = selectedAll ? [] : [...choices]"
            >
              {{ selectedAll ? tr('settings.mcp.clear') : tr('settings.mcp.select') }}
            </el-button>
          </div>
          <p>{{ tr('settings.mcp.choose') }}</p>
          <el-checkbox-group v-model="grant.scopes" class="scopes" :aria-label="tr('settings.mcp.scopes')" :disabled="!!submitting">
            <el-checkbox
              v-for="scope in choices" :key="scope" :value="scope"
              :disabled="scope === 'files.write' && !grant.scopes.includes('files.read')"
            >{{ tr(scopeLabels[scope]) }}</el-checkbox>
          </el-checkbox-group>
          <p v-if="grant.scopes.includes('memory')">{{ tr('settings.mcp.memoryHint') }}</p>
        </section>

        <section v-if="selectors.length">
          <h2>{{ tr('settings.mcp.resources') }}</h2>
          <el-checkbox v-model="grant.all_resources" :disabled="!!submitting">{{ tr('settings.mcp.all') }}</el-checkbox>
          <template v-if="!grant.all_resources">
            <div v-for="item in selectors" :key="item.field" class="target">
              <label :for="item.field">{{ item.label }} {{ item.required ? '*' : '' }}</label>
              <ResourceSelect
                :id="item.field" v-model="grant[item.field]" multiple filterable clearable
                :loading="item.list.state.loading" :disabled="!!submitting" :aria-label="item.label"
                :aria-required="item.required" :placeholder="tr('settings.mcp.pick')"
              >
                <el-option v-for="[id, label] in item.list.state.labels" :key="id" :label="`${label} #${id}`" :value="id" />
              </ResourceSelect>
              <p v-if="item.list.state.failed" role="alert" class="oc-state-error">
                {{ tr('common.forms.requestFailed') }}
                <el-button link type="primary" @click="item.list.load">{{ tr('common.collectionState.retry') }}</el-button>
              </p>
            </div>
            <p v-if="tooMany" role="alert" class="oc-state-error">{{ tr('settings.mcp.limit') }}</p>
          </template>
        </section>

        <section class="row expiry">
          <div>
            <h2>{{ tr('settings.mcp.duration') }}</h2>
            <p>{{ tr('settings.mcp.expiryHint') }}</p>
          </div>
          <el-date-picker
            v-model="grantExpiry"
            type="date"
            :aria-label="tr('settings.mcp.duration')"
            :clearable="false"
            :editable="false"
            :disabled-date="disabledDate"
            :disabled="!!submitting"
          />
        </section>
        <aside>
          <AppIcon name="warning" :size="18" />
          <div>
            {{ tr('settings.mcp.warning') }}
            <strong v-if="grant.scopes.includes('ssh.certificates')">{{ tr('settings.mcp.sshCertificateHint') }}</strong>
            <strong v-if="grant.scopes.includes('shell')">{{ tr('settings.mcp.shellHint') }}</strong>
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
header, .row, footer { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
header { padding: 20px 0; margin-bottom: 24px; border-bottom: 1px solid var(--oc-border); color: var(--oc-muted); font-size: 13px; }
header bdi { margin-left: 4px; color: var(--oc-text); }
.brand-logo { width: 136px; }
h1, h2, dl, dd, p { margin: 0; }
h1 { margin-bottom: 16px; font-size: 24px; }
h2 { font-size: 15px; }
.client { padding-bottom: 20px; border-bottom: 1px solid var(--oc-border); }
.client strong { font-size: 16px; }
p, dl, aside { font-size: 13px; }
p:not(.oc-state-error), dt { color: var(--oc-muted); }
p { margin-top: 4px; }
dl { display: grid; grid-template-columns: fit-content(38%) 1fr; gap: 4px 14px; margin-top: 8px; }
dd { font-family: var(--oc-mono); }
section { margin-top: 18px; }
.scopes { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 2px 14px; margin-top: 6px; }
.el-checkbox { height: auto; min-height: 30px; margin: 0; white-space: normal; }
.el-checkbox :deep(.el-checkbox__label) { line-height: 1.45; }
.expiry :deep(.el-date-editor) { width: 180px; max-width: 100%; }
.target { margin-top: 8px; }
.target label { display: block; margin-bottom: 4px; font-size: 13px; }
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
  .scopes { grid-template-columns: 1fr; }
  .el-checkbox { min-height: 36px; }
  footer .el-button { flex: 1; min-height: 40px; }
}
</style>
