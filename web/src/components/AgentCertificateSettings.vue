<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { agentEnrollmentApi, type AuthorityAction, type AuthorityStatus } from '@/apis/agentEnrollment'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import CollectionState from './CollectionState.vue'
import ConfirmDialog from './ConfirmDialog.vue'

const route = useRoute()
const status = ref<AuthorityStatus>()
const loading = ref(false)
const failed = ref(false)
const saving = ref(false)
const error = ref('')
const skipOpen = ref(false)
const skipConfirmed = ref(false)
const technical = ref<string[]>([])
const labels = { get stable() { return tr('assets.agentCertificateSettings.zhengChangQianFa') }, get preparing() { return tr('assets.agentCertificateSettings.dengDaiSaveShuangCaXinRen') }, get transition() { return tr('assets.agentCertificateSettings.xinCaQianFaZhongDengDaiHuanZheng') }, get retiring() { return tr('assets.agentCertificateSettings.dengDaiYiChuJiuCaXinRen') } }
const actions: Record<AuthorityStatus['phase'], { action: AuthorityAction; label: string; message: string }> = {
  stable: { action: 'prepare', get label() { return tr('assets.agentCertificateSettings.zhunBeiCaLunHuan') }, get message() { return tr('assets.agentCertificateSettings.chuangJianXinCaBingXiangRenJiXu') } },
  preparing: { action: 'cutover', get label() { return tr('assets.agentCertificateSettings.qieHuanCaQianFa') }, get message() { return tr('assets.agentCertificateSettings.houXuFuWuQiYuLiuJiXu') } },
  transition: { action: 'retire', get label() { return tr('assets.agentCertificateSettings.yiChuJiuCaXinRen') }, get message() { return tr('assets.agentCertificateSettings.xiangAgentFenFaJinHanHeJiXu') } },
  retiring: { action: 'finalize', get label() { return tr('assets.agentCertificateSettings.wanChengLunHuan') }, get message() { return tr('assets.agentCertificateSettings.chiJiuCaZhengShuDeXinJianConnection') } },
}
const next = computed(() => status.value ? actions[status.value.phase] : undefined)
const actionTone = computed(() => next.value?.action === 'retire' || next.value?.action === 'finalize' ? 'danger' : 'primary')
const authorities = computed(() => {
  const roles = {
    active: tr('assets.agentCertificateSettings.activeCA'),
    next: tr('assets.agentCertificateSettings.nextCA'),
    previous: tr('assets.agentCertificateSettings.previousCA'),
  }
  return status.value?.authorities.map(ca => ({
    ...ca, role: ca.role_code ? roles[ca.role_code] ?? ca.role : ca.role,
  })) ?? []
})
const participants = computed(() => {
  const s = status.value
  if (!s) return []
  return s.workspace ? [{ host_name: 'Sandbox Connector', ...s.workspace }, ...s.agents] : s.agents
})
const connectorWarning = computed(() => {
  const node = status.value?.workspace
  if (!node) return ''
  const expires = node.not_after ? Date.parse(node.not_after) : Infinity
  const remaining = expires - Date.now()
  if (remaining <= 0) return tr('assets.agentCertificateSettings.workspaceExpired')
  if (remaining <= 30 * 86400000 && confirmed(node)) {
    const active = status.value?.authorities.find(ca => ca.role_code === 'active')
    if (active && node.certificate_updated && Date.parse(active.not_after) <= expires)
      return tr('assets.agentCertificateSettings.workspaceNeedsRotation')
    return tr('assets.agentCertificateSettings.workspaceRenewal')
  }
  return ''
})
function confirmed(item: { trusted: boolean; certificate_updated: boolean }) {
  return item.trusted && (status.value?.phase === 'preparing' || item.certificate_updated)
}
const ready = computed(() => status.value && (status.value.phase === 'stable' || participants.value.every(confirmed)))
const skippableIdentity = computed(() => {
  const state = status.value
  const node = state?.workspace
  if (!state || state.phase === 'stable' || !node?.can_skip || node.online !== false ||
      confirmed(node) || !state.agents.every(confirmed)) return
  return node.identity
})
// Never carry the administrator's decision into a new step or a different node.
watch([skippableIdentity, () => status.value?.revision, () => status.value?.phase, failed], () => {
  if (!skipOpen.value || saving.value) return
  skipOpen.value = false
  error.value = tr('assets.agentCertificateSettings.rotationChanged')
})
let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false

async function load() {
  clearTimeout(timer)
  if (loading.value || saving.value || disposed) return
  loading.value = true
  failed.value = false
  try {
    const result = await agentEnrollmentApi.authorities()
    if (!disposed) status.value = result
  } catch {
    failed.value = true
  } finally {
    loading.value = false
    const node = status.value?.workspace
    if (!disposed && (status.value?.phase !== 'stable' || (node && !confirmed(node)) || connectorWarning.value))
      timer = setTimeout(load, 5000)
  }
}

async function advance(skip = false) {
  if (!status.value || !next.value || loading.value || saving.value || failed.value) return
  const identity = skip ? skippableIdentity.value : undefined
  if (skip ? (!identity || !skipOpen.value || !skipConfirmed.value) : !ready.value) return
  const revision = status.value.revision
  const action = next.value
  if (!skip) {
    try {
      await confirmDialog(action.message, action.label, { confirmButtonText: action.label, type: 'warning', tone: actionTone.value })
    } catch {
      return
    }
    if (disposed || revision !== status.value.revision || !ready.value || failed.value) return
  }
  saving.value = true
  error.value = ''
  try {
    await agentEnrollmentApi.advance(action.action, revision, identity)
  } catch (failure) {
    error.value = (failure as { response?: { status?: number } })?.response?.status === 409
      ? tr('assets.agentCertificateSettings.rotationChanged') : formError(failure)
  } finally {
    skipOpen.value = false
    saving.value = false
    await load()
  }
}

onMounted(load)
// Settings chapters stay mounted when a node is registered or revoked in AI Workspace.
watch(() => route.name, name => {
  if (name === 'agent-settings') void load()
})
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
})
</script>

<template>
  <section class="agent-certificates" :aria-label="tr('navigation.settingsSections.certificateManagement')">
    <div class="certificate-heading">
      <el-button link type="primary" :loading="loading" :disabled="saving" @click="load">{{ tr('assets.agentCertificateSettings.refresh') }}</el-button>
    </div>
    <CollectionState :loading="loading && !status" :error="failed ? tr('assets.agentCertificateSettings.statusLoadFailed') : ''" :count="1" @retry="load">
      <template v-if="status">
        <el-alert v-if="status.expiry_warning" :title="tr('assets.agentCertificateSettings.caJuLiDaoQiBuLiXianDevice')" type="warning" :closable="false" />
        <p class="certificate-phase">{{ labels[status.phase] }}</p>
        <el-table v-responsive-table class="oc-list-surface" :data="authorities" :show-header="authorities.length > 0" :aria-label="tr('assets.agentCertificateSettings.caZhengShu')">
          <el-table-column class-name="oc-mobile-primary" prop="role" :label="tr('assets.agentCertificateSettings.yongTu')" />
          <el-table-column :label="tr('assets.agentCertificateSettings.youXiaoZhi')" min-width="180">
            <template #default="{ row }">{{ new Date(row.not_after).toLocaleDateString(locale) }}</template>
          </el-table-column>
        </el-table>
        <el-alert v-if="connectorWarning" :title="connectorWarning" type="warning" :closable="false" class="certificate-error" />
        <el-table v-if="participants.length" v-responsive-table :data="participants" class="agent-progress oc-list-surface" :aria-label="tr('assets.agentCertificateSettings.rotationProgress')">
          <el-table-column class-name="oc-mobile-primary" prop="host_name" :label="tr('assets.agentCertificateSettings.node')" min-width="160">
            <template #default="{ row }">
              {{ row.host_name }}
              <span v-if="row.online !== undefined" class="certificate-connectivity"> · {{ row.online ? tr('assets.hostsView.online') : tr('assets.hostsView.offline') }}</span>
              <div v-if="row.not_after" class="certificate-expiry">{{ tr('assets.agentCertificateSettings.youXiaoZhi') }} {{ new Date(row.not_after).toLocaleDateString(locale) }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="tr('assets.agentCertificateSettings.xinRenSaved')" min-width="120">
            <template #default="{ row }">{{ row.trusted ? tr('assets.agentCertificateSettings.yiConfirm') : tr('assets.agentCertificateSettings.dengDaiConfirm') }}</template>
          </el-table-column>
          <el-table-column :label="tr('assets.agentCertificateSettings.currentCaZhengShu')" min-width="130">
            <template #default="{ row }">{{ row.certificate_updated ? tr('assets.agentCertificateSettings.yiConfirm') : tr('assets.agentCertificateSettings.dengDaiHuanZheng') }}</template>
          </el-table-column>
        </el-table>
        <el-alert v-if="error" :title="error" type="error" :closable="false" class="certificate-error" />
        <div v-if="next" class="certificate-actions">
          <el-button :type="actionTone" :loading="saving && !skipOpen" :aria-busy="saving && !skipOpen" :disabled="!ready || loading || saving" class="oc-stable-loading" @click="advance()">{{ next.label }}</el-button>
          <el-button v-if="skippableIdentity" type="danger" link :disabled="saving || loading" @click="skipConfirmed = false; skipOpen = true">
            {{ tr('assets.agentCertificateSettings.skipOffline') }}
          </el-button>
        </div>
        <ConfirmDialog
          v-if="next"
          v-model="skipOpen"
          :title="tr('assets.agentCertificateSettings.skipOffline')"
          :message="tr('assets.agentCertificateSettings.skipImpact', { action: next.label })"
          :confirm-text="tr('assets.agentCertificateSettings.skipContinue')"
          :confirm-disabled="!skipConfirmed || !skippableIdentity || loading"
          :busy="saving && skipOpen"
          :close-on-click-modal="false"
          tone="danger"
          @confirm="advance(true)"
        >
          <el-checkbox v-model="skipConfirmed" class="skip-confirmation" :disabled="saving">
            {{ tr('assets.agentCertificateSettings.skipAcknowledge') }}
          </el-checkbox>
        </ConfirmDialog>
        <el-collapse v-model="technical" class="certificate-technical">
          <el-collapse-item :title="tr('assets.agentCertificateSettings.zhengShuGongKaiInformation')" name="technical">
            <dl v-for="authority in authorities" :key="authority.id">
              <dt>{{ tr('assets.agentCertificateSettings.xuLieHao', { role: authority.role }) }}</dt>
              <dd>{{ authority.serial }}</dd>
              <dt>{{ tr('assets.agentCertificateSettings.sha256ZhiWen') }}</dt>
              <dd>{{ authority.fingerprint }}</dd>
            </dl>
          </el-collapse-item>
        </el-collapse>
      </template>
    </CollectionState>
  </section>
</template>

<style scoped>
.agent-certificates {
  max-width: 760px;
}

.certificate-heading {
  display: flex;
  justify-content: space-between;
  align-items: center;
}


.certificate-phase {
  margin: 20px 0;
  font-size: 14px;
}

.certificate-expiry, .certificate-connectivity {
  font-size: 12px;
  color: var(--oc-secondary);
}

.agent-progress, .certificate-error {
  margin-top: 20px;
}

.certificate-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  margin: 20px 0;
}

.certificate-actions .el-button {
  margin: 0;
  height: auto;
  white-space: normal;
  line-height: 1.4;
}

.skip-confirmation {
  margin-top: 16px;
  height: auto;
  white-space: normal;
}

.skip-confirmation :deep(.el-checkbox__label) {
  line-height: 1.5;
}

.certificate-technical dd {
  margin: 8px 0 20px;
  overflow-wrap: anywhere;
  font-family: monospace;
}
</style>
