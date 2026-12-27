<script setup lang="ts">
import { nextTick, onMounted, onScopeDispose, ref } from 'vue'
import { mcpApi, type AuthorizedApp, type AuthorizedApps } from '@/apis/mcp'
import { useMCPResources } from '@/composables/useMCPResources'
import { locale, tr } from '@/i18n'
import { useAuth } from '@/stores/auth'
import { confirmDialog } from '@/utils/dialogs'
import { scopeLabels } from '@/utils/mcp'
import { grantDate } from '@/utils/mcpExpiry'
import { useSettingsDraft } from '@/settingsDrafts'
import AppIcon from './AppIcon.vue'
import MCPClientLogo from './MCPClientLogo.vue'
import MCPAccessDialog from './MCPAccessDialog.vue'
import MCPRenewDialog from './MCPRenewDialog.vue'
import MCPSetup from './MCPSetup.vue'

const { user } = useAuth()
const { hosts, databases } = useMCPResources()
const grants = ref<AuthorizedApps>()
const loading = ref(false)
const revoking = ref('')
const error = ref('')
const expanded = ref(new Set<string>())
const draft = ref<{ id: string; note: string; previous: string }>()
const editing = ref<AuthorizedApp>()
const renewing = ref<AuthorizedApp>()
const saving = ref(false)
const noteError = ref('')
let request: AbortController | undefined
useSettingsDraft(() => draft.value?.note !== draft.value?.previous, () => saving.value)

function canRenew(app: AuthorizedApp) {
  const limit = grants.value?.max_grant_expiry
  return limit && grantDate(0, new Date(limit)).getTime() > Date.parse(app.expires_at)
}

function expiresSoon(value: string) {
  const remaining = Date.parse(value) - Date.now()
  return remaining > 0 && remaining <= 7 * 86400_000
}

async function editNote(app: AuthorizedApp) {
  if (draft.value) return
  noteError.value = ''
  draft.value = { id: app.id, note: app.note, previous: app.note }
  await nextTick()
  document.getElementById('edit-grant-note')?.focus()
}

async function closeNote() {
  const id = draft.value?.id
  draft.value = undefined
  await nextTick()
  document.getElementById(`grant-note-${id}`)?.focus({ preventScroll: true })
}

async function saveNote() {
  const editing = draft.value
  if (!editing || saving.value) return
  if (editing.note.trim() === editing.previous) return closeNote()
  saving.value = true
  noteError.value = ''
  try {
    const result = await mcpApi.updateNote(editing.id, editing.note.trim(), editing.previous)
    const app = grants.value?.items.find(item => item.id === editing.id)
    if (app) app.note = result.note
    await closeNote()
  } catch (cause) {
    const status = (cause as { response?: { status: number } }).response?.status
    noteError.value = status === 409 ? tr('settings.mcp.noteConflict')
      : status && status < 500 ? tr('common.forms.requestFailed') : tr('common.forms.unknownOutcome')
  } finally {
    saving.value = false
  }
}

function date(value: string) {
  return new Date(value).toLocaleString(locale.value, { hour12: false })
}

function toggle(app: AuthorizedApp) {
  if (expanded.value.delete(app.id)) return
  expanded.value.add(app.id)
  if (app.host_ids.length) void hosts.load()
  if (app.database_ids.length) void databases.load()
}

async function load() {
  request?.abort()
  request = new AbortController()
  const { signal } = request
  loading.value = true
  error.value = ''
  try {
    const result = await mcpApi.grants(signal)
    if (signal.aborted) return
    grants.value = result
    if (draft.value && !result.items.some(item => item.id === draft.value?.id)) draft.value = undefined
  } catch {
    if (!signal.aborted) error.value = tr('common.forms.requestFailed')
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

function saved(app: AuthorizedApp) {
  const items = grants.value?.items
  if (!items) return
  const index = items.findIndex(item => item.id === app.id)
  if (index < 0) return
  items[index] = app
  if (app.host_ids.length) void hosts.load()
  if (app.database_ids.length) void databases.load()
}

async function revoke(app: AuthorizedApp) {
  if (revoking.value || loading.value || draft.value) return
  const hasCertificates = app.scopes?.includes('ssh.certificates')
  try {
    const message = [tr('settings.mcp.revokeHint')]
    if (hasCertificates) message.push(tr('settings.mcp.revokeCertificates'))
    const name = app.note ? `${app.client_name} · ${app.note}` : app.client_name
    await confirmDialog(message.join(' '), tr('settings.mcp.revokeTitle', { name }), {
      type: 'warning', tone: 'danger', confirmButtonText: tr('settings.mcp.revoke'),
    })
  } catch { return }
  revoking.value = app.id
  error.value = ''
  try {
    await mcpApi.revoke(app.id)
    if (hasCertificates) window.dispatchEvent(new Event('opscairn:ssh-certificates-updated'))
    if (grants.value) grants.value.items = grants.value.items.filter(item => item.id !== app.id)
  } catch (cause) {
    const status = (cause as { response?: { status: number } }).response?.status
    error.value = status && status < 500 ? tr('common.forms.requestFailed') : tr('common.forms.unknownOutcome')
  } finally {
    revoking.value = ''
  }
}

onMounted(() => {
  window.addEventListener('opscairn:mcp-updated', load)
  void load()
})
onScopeDispose(() => {
  request?.abort()
  window.removeEventListener('opscairn:mcp-updated', load)
})
</script>

<template>
  <div class="authorized-apps">
    <div class="actions">
      <h2>{{ tr('settings.mcp.apps') }}</h2>
      <el-button :loading="loading" :disabled="!!revoking || !!draft" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <p v-else-if="grants && !grants.items.length" class="empty">{{ tr('settings.mcp.empty') }}</p>
    <article v-for="app in grants?.items" :key="app.id" class="grant" :class="{ open: expanded.has(app.id) }">
      <div class="grant-head">
        <MCPClientLogo :registration="app.registration" :grant-id="app.id" />
        <button
          type="button" class="client" :aria-expanded="expanded.has(app.id)"
          :aria-controls="`grant-details-${app.id}`" :aria-label="[app.client_name, app.note].filter(Boolean).join(' · ')"
          @click="toggle(app)"
        ><bdi>{{ app.client_name }}</bdi></button>
        <form v-if="draft && draft.id === app.id" class="edit" @submit.prevent="saveNote">
          <el-input
            id="edit-grant-note" v-model="draft.note" maxlength="64" autocomplete="off" :disabled="saving"
            :aria-label="tr('settings.mcp.editNote')" :placeholder="tr('settings.mcp.addNote')"
            @keydown.esc.stop="!saving && closeNote()"
          />
          <el-button type="primary" native-type="submit" :loading="saving">{{ tr('settings.mcp.saveNote') }}</el-button>
          <el-button :disabled="saving" @click="closeNote">{{ tr('common.confirmDialog.cancel') }}</el-button>
          <p v-if="noteError" role="alert" class="oc-state-error">{{ noteError }}</p>
        </form>
        <button
          v-else :id="`grant-note-${app.id}`" type="button" class="note" :class="{ empty: !app.note }"
          :title="app.note || tr('settings.mcp.addNote')" :disabled="loading || !!draft || !!revoking"
          :aria-label="[app.note ? tr('settings.mcp.editNote') : tr('settings.mcp.addNote'), app.client_name, app.note].filter(Boolean).join(' · ')"
          @click="editNote(app)"
        >
          <bdi>{{ app.note || tr('settings.mcp.addNote') }}</bdi><AppIcon name="edit" :size="14" />
        </button>
        <span v-if="expiresSoon(app.expires_at)" class="soon">{{ tr('settings.mcp.soon') }}</span>
        <AppIcon class="arrow" name="chevronDown" />
      </div>
      <div :id="`grant-details-${app.id}`" class="fold" :inert="!expanded.has(app.id)">
        <div class="clip">
          <div class="body">
            <dl class="details">
              <dt>{{ tr('settings.mcp.clientID') }}</dt>
              <dd><bdi class="client-id" dir="ltr">{{ app.client_id }}</bdi> <span>{{ app.registration.toUpperCase() }}</span></dd>
              <dt>{{ tr('settings.mcp.scopes') }}</dt>
              <dd>
                <span v-for="scope in app.scopes" :key="scope">{{ scopeLabels[scope] ? tr(scopeLabels[scope]) : scope }}</span>
              </dd>
              <template v-if="app.all_resources">
                <dt>{{ tr('settings.mcp.resources') }}</dt>
                <dd>{{ tr('settings.mcp.all') }}</dd>
              </template>
              <template v-if="app.host_ids.length">
                <dt>{{ tr('settings.mcp.hosts') }}</dt>
                <dd>
                  <span v-for="id in app.host_ids" :key="id">{{ hosts.state.labels?.get(id) }} #{{ id }}</span>
                </dd>
              </template>
              <template v-if="app.database_ids.length">
                <dt>{{ tr('settings.mcp.databases') }}</dt>
                <dd>
                  <span v-for="id in app.database_ids" :key="id">{{ databases.state.labels?.get(id) }} #{{ id }}</span>
                </dd>
              </template>
            </dl>
            <dl class="dates">
              <div><dt>{{ tr('settings.mcp.granted') }}</dt><dd>{{ date(app.created_at) }}</dd></div>
              <div>
                <dt>{{ tr('account.accountSecurityView.lastUsed') }}</dt>
                <dd>{{ app.last_used_at ? date(app.last_used_at) : tr('account.accountSecurityView.notYetShiYong') }}</dd>
              </div>
              <div><dt>{{ tr('settings.mcp.expires') }}</dt><dd>{{ date(app.expires_at) }}</dd></div>
            </dl>
            <div class="grant-actions">
              <template v-if="app.issued">
                <el-button :disabled="loading || !!revoking || !!draft" @click="editing = app">
                  {{ tr('settings.mcp.editPermissions') }}
                </el-button>
                <el-button
                  :disabled="loading || !!revoking || !!draft || !canRenew(app)"
                  @click="renewing = app"
                >{{ tr('settings.mcp.renew') }}</el-button>
              </template>
              <el-button type="danger" :loading="revoking === app.id" :disabled="loading || !!revoking || !!draft" @click="revoke(app)">
                {{ tr('settings.mcp.revoke') }}
              </el-button>
            </div>
          </div>
        </div>
      </div>
    </article>
    <MCPAccessDialog
      v-if="editing && grants" :app="editing" :scopes="grants.scopes"
      @saved="saved" @close="editing = undefined"
    />
    <MCPRenewDialog
      v-if="renewing && grants" :app="renewing" :limit="grants.max_grant_expiry"
      @saved="saved" @close="renewing = undefined"
    />
    <MCPSetup v-if="!error && user?.role !== 'admin' && grants?.ready && grants.origin" :origin="grants.origin" />
  </div>
</template>

<style scoped>
.authorized-apps { max-width: 780px; }
.actions { display: flex; justify-content: space-between; align-items: center; gap: 12px; margin-bottom: 16px; }
h2 { margin: 0; font-size: 18px; font-weight: 600; }
p, dl, dd { margin: 0; }
.empty, dt, .arrow { color: var(--oc-muted); }
.grant {
  --motion: 300ms cubic-bezier(.33333, 0, .66667, 1);
  border: 1px solid var(--oc-border);
  border-radius: 10px;
  overflow: hidden;
  overflow-anchor: none;
  line-height: 1.55;
  overflow-wrap: anywhere;
}
.grant + .grant { margin-top: 12px; }
.grant-head {
  display: grid;
  grid-template-columns: 36px minmax(0, 1fr) auto 18px;
  gap: 2px 14px;
  align-items: center;
  position: relative;
  padding: 15px 18px;
}
.grant-head:hover { background: color-mix(in srgb, var(--oc-hover) 45%, transparent); }
.grant-head .client-logo { grid-area: 1 / 1 / 3; justify-self: center; }
.client, .note {
  border: 0;
  background: transparent;
  text-align: start;
  font: inherit;
  color: inherit;
  cursor: pointer;
  padding: 0;
  justify-self: start;
  max-width: 100%;
  min-width: 0;
}
.client { grid-area: 1 / 2; font-size: 15px; font-weight: 600; }
.client::after { content: ""; position: absolute; inset: 0; z-index: 1; }
.client:focus-visible { outline: none; }
.client:focus-visible::after { outline: 2px solid var(--oc-primary); outline-offset: -3px; border-radius: 10px; }
.note, .edit { position: relative; z-index: 2; display: flex; align-items: center; gap: 6px; font-size: 13px; }
.note { grid-area: 2 / 2; padding: 1px 0; color: var(--oc-secondary); }
.note bdi { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.note svg { flex: none; }
.note.empty, .note:enabled:hover { color: var(--oc-primary); }
.note:disabled { cursor: default; }
.edit { grid-area: 2 / 2 / auto / 4; margin-top: 4px; flex-wrap: wrap; }
.edit .el-input { flex: 1 1 120px; max-width: 340px; }
.edit .el-button { margin: 0; }
.edit p { flex-basis: 100%; }
.soon { grid-area: 1 / 3 / 3; font-size: 12px; padding: 3px 8px; border-radius: 5px; background: #fff4e1; color: #916113; }
.edit + .soon { grid-row: 1; }
.arrow { grid-area: 1 / 4 / 3; transition: transform var(--motion); }
.open .arrow { transform: rotate(180deg); }
.fold { display: grid; grid-template-rows: 0fr; transition: grid-template-rows var(--motion); }
.clip { min-height: 0; overflow: hidden; }
.body {
  border-top: 1px solid var(--oc-border);
  padding: 18px 18px 14px 68px;
  font-size: 13px;
  opacity: 0;
  transition: opacity 200ms cubic-bezier(.33333, 0, .66667, 1);
}
.open .fold { grid-template-rows: 1fr; }
.open .body { opacity: 1; transition-delay: 35ms; }
.details { display: grid; grid-template-columns: fit-content(36%) minmax(0, 1fr); gap: 10px 20px; align-items: baseline; }
.client-id { font: 12px/1.6 var(--oc-mono); }
.details span { display: inline-block; margin: 0 5px 4px 0; padding: 3px 7px; border-radius: 5px; background: var(--oc-bg); font-size: 12px; }
.dates { display: grid; grid-template-columns: repeat(3, 1fr); gap: 12px; border-top: 1px solid var(--oc-border); margin-top: 14px; padding-top: 14px; }
.dates dd { font-variant-numeric: tabular-nums; }
.grant-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 16px; }
.grant-actions .el-button { margin: 0; }
.grant-actions .el-button--danger { margin-inline-start: auto; }
@media (max-width: 700px) {
  .grant-head { grid-template-columns: 30px minmax(0, 1fr) auto 18px; column-gap: 10px; padding: 13px 12px; }
  .client { font-size: 14px; }
  .note { grid-column: 2 / 4; }
  .edit { grid-area: 3 / 1 / auto / -1; }
  .soon { grid-row: 1; padding: 2px 5px; font-size: 11px; }
  .body { padding: 14px; }
  .details, .dates { grid-template-columns: 1fr; gap: 6px; }
  .details dt:not(:first-child) { margin-top: 6px; }
  .dates div { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 4px 8px; }
}
@media (prefers-reduced-motion: reduce) {
  .arrow, .fold, .body { transition: none; }
}
</style>
