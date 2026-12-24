<script setup lang="ts">
import { computed, nextTick, onMounted, onScopeDispose, ref, watch } from 'vue'
import { sshGatewayApi, type SSHCertificate } from '@/apis/sshGateway'
import { locale, tr } from '@/i18n'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'

const viewport = ref<HTMLElement>()
const scrollable = ref(false)
const rows = ref<SSHCertificate[]>([])
const cursors = ref<string[]>([])
const nextCursor = ref<string>()
const paginated = computed(() => cursors.value.length > 0 || !!nextCursor.value)
const loading = ref(false)
const revoking = ref('')
const error = ref('')
const controller = new AbortController()
const { signal } = controller
let refresh: ReturnType<typeof setTimeout> | undefined
let reloadPending = false

// Short lists should leave wheel and keyboard navigation to the settings page.
watch([viewport, rows], ([el], _previous, onCleanup) => {
  if (!el) return
  const measure = () => { scrollable.value = el.scrollHeight > el.clientHeight }
  measure()
  const observer = new ResizeObserver(measure)
  observer.observe(el)
  onCleanup(() => observer.disconnect())
}, { flush: 'post' })

function statusLabel(status: SSHCertificate['status']) {
  switch (status) {
    case 'active': return tr('settings.sshGateway.active')
    case 'expired': return tr('settings.sshGateway.expired')
    case 'revoked': return tr('settings.sshGateway.revoked')
  }
}

function target(row: SSHCertificate) {
  return [row.host_name, row.transport === 'ssh' ? 'SSH' : 'Agent', row.remote_user].filter(Boolean).join(' · ')
}

// Recheck the next expiry with the server. Local clock skew must not disable revocation.
function scheduleRefresh() {
  clearTimeout(refresh)
  const now = Date.now()
  let next = Infinity
  for (const row of rows.value) {
    const expiry = Date.parse(row.expires_at)
    if (row.status === 'active' && expiry > now) next = Math.min(next, expiry)
  }
  if (Number.isFinite(next)) refresh = setTimeout(load, Math.min(next - now + 1000, 86_400_000))
}

function load() {
  if (signal.aborted) return
  if (loading.value || revoking.value) {
    reloadPending = true
    return
  }
  return readPage(cursors.value)
}

function changePage(direction: 'previous' | 'next') {
  if (signal.aborted || loading.value || revoking.value) return
  if (direction === 'previous') {
    if (cursors.value.length) return readPage(cursors.value.slice(0, -1))
  } else if (nextCursor.value) {
    return readPage([...cursors.value, nextCursor.value])
  }
}

async function readPage(path: string[]) {
  reloadPending = false
  loading.value = true
  try {
    let response = await sshGatewayApi.certificates(signal, path[path.length - 1])
    if (signal.aborted) return
    if (path.length && !response.items?.length) {
      path = []
      response = await sshGatewayApi.certificates(signal)
      if (signal.aborted) return
    }
    // Commit rows and cursor history together. A failed turn leaves the current page intact.
    const changed = path.length !== cursors.value.length
    rows.value = response.items ?? []
    cursors.value = path
    nextCursor.value = response.next_cursor && !path.includes(response.next_cursor) ? response.next_cursor : undefined
    error.value = ''
    scheduleRefresh()
    if (changed) {
      await nextTick()
      if (viewport.value) viewport.value.scrollTop = 0
    }
  } catch {
    if (!signal.aborted) error.value = tr('common.forms.requestFailed')
  } finally {
    loading.value = false
    if (reloadPending) void load()
  }
}

async function revoke(row: SSHCertificate) {
  if (revoking.value || loading.value || error.value || row.status !== 'active') return
  revoking.value = row.id
  try {
    const title = tr('settings.sshGateway.revokeCertificate', { serial: row.serial })
    const detail = [row.client_name, row.login, target(row)].join(' · ')
    try {
      await confirmDialog(detail + '\n' + tr('settings.sshGateway.revokeCertificateRisk'), title, {
        tone: 'danger', confirmButtonText: tr('account.accountSecurityView.diaoXiao'),
      })
    } catch { return }
    if (signal.aborted) return
    clearTimeout(refresh)
    await sshGatewayApi.revokeCertificate(row.id)
    reloadPending = true
  } catch (cause) {
    reloadPending = false
    error.value = formError(cause, tr('common.forms.unknownOutcome'))
  } finally {
    revoking.value = ''
    if (reloadPending) await load()
  }
}

onMounted(() => {
  window.addEventListener('opscairn:ssh-certificates-updated', load)
  window.addEventListener('opscairn:mcp-updated', load)
  void load()
})
onScopeDispose(() => {
  controller.abort()
  clearTimeout(refresh)
  window.removeEventListener('opscairn:ssh-certificates-updated', load)
  window.removeEventListener('opscairn:mcp-updated', load)
})
</script>

<template>
  <div class="certificates" :aria-busy="loading || !!revoking">
    <div class="ssh-heading">
      <h3>{{ tr('settings.sshGateway.certificates') }}<template v-if="!paginated"> · {{ rows.length }}</template></h3>
      <el-button link type="primary" :loading="loading" :disabled="!!revoking" @click="load">{{ tr('account.usersView.refresh') }}</el-button>
    </div>
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <p v-else-if="!loading && !rows.length" class="empty">{{ tr('settings.sshGateway.noCertificates') }}</p>
    <ul
      v-if="rows.length" ref="viewport" class="certificate-list" :tabindex="scrollable ? 0 : undefined"
      :aria-label="tr('settings.sshGateway.certificates')"
    >
      <li v-for="row in rows" :key="row.id" class="ssh-row certificate">
        <div>
          <div class="heading">
            <strong><bdi>{{ row.client_name }}</bdi></strong>
            <code dir="ltr">#{{ row.serial }}</code>
            <span :class="row.status">{{ statusLabel(row.status) }}</span>
          </div>
          <div><bdi>{{ target(row) }}</bdi></div>
          <code dir="ltr">{{ row.login }}</code>
          <code dir="ltr">{{ row.fingerprint }}</code>
          <div class="ssh-meta">
            <span>{{ tr('settings.sshGateway.issued') }} <time :datetime="row.issued_at">{{ new Date(row.issued_at).toLocaleString(locale) }}</time></span>
            <span>{{ tr('settings.mcp.expires') }} <time :datetime="row.expires_at">{{ new Date(row.expires_at).toLocaleString(locale) }}</time></span>
          </div>
        </div>
        <el-button
          v-if="row.status === 'active'" link type="danger"
          :loading="revoking === row.id" :disabled="!!revoking || loading || !!error" @click="revoke(row)"
        >{{ tr('account.accountSecurityView.diaoXiao') }}</el-button>
      </li>
    </ul>
    <footer v-if="paginated" class="pagination">
      <el-button :disabled="loading || !!revoking || !cursors.length" @click="changePage('previous')">
        {{ tr('audit.auditLogView.shangYiYe') }}
      </el-button>
      <span aria-live="polite">{{ tr('audit.auditLogView.diYe', { pageIndex: cursors.length + 1 }) }}</span>
      <el-button :disabled="loading || !!revoking || !nextCursor" @click="changePage('next')">
        {{ tr('audit.auditLogView.xiaYiYe') }}
      </el-button>
    </footer>
  </div>
</template>

<style scoped>
.certificate-list {
  margin: 16px 0 0;
  padding: 0;
  max-block-size: min(52dvh, 28rem);
  overflow-y: auto;
}
.certificate-list[tabindex] { overscroll-behavior-y: contain; }
.certificate-list[tabindex] .el-button { margin-inline-end: 8px; }
.certificate-list > .certificate:first-child { margin-top: 0; }
.certificate-list:focus-visible { outline: 2px solid var(--oc-primary); outline-offset: 2px; }
.heading { display: flex; align-items: baseline; flex-wrap: wrap; gap: 0 12px; }
.heading span { font-size: 13px; }
.expired, .revoked, code { color: var(--oc-secondary); }
.active { color: var(--oc-success); }
.pagination { display: flex; align-items: center; justify-content: flex-end; gap: 16px; margin-top: 20px; color: var(--oc-secondary); }
.pagination > span { flex-shrink: 0; }
.pagination .el-button { min-width: 0; height: auto; line-height: 1.4; white-space: normal; }
@media (max-width: 480px) {
  .pagination { justify-content: space-between; gap: 8px; }
  .pagination .el-button { padding-inline: 8px; }
}
</style>
