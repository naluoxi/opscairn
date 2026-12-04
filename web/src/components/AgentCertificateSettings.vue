<script setup lang="ts">
import { locale, tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { agentEnrollmentApi, type AuthorityAction, type AuthorityStatus } from '@/apis/agentEnrollment'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import CollectionState from './CollectionState.vue'

const status = ref<AuthorityStatus>()
const loading = ref(false)
const failed = ref(false)
const saving = ref(false)
const error = ref('')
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
const ready = computed(() => {
  if (!status.value) return false
  if (status.value.phase === 'stable') return true
  return status.value.agents.every((agent) => agent.trusted && (status.value?.phase === 'preparing' || agent.certificate_updated))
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
    if (!disposed && status.value?.phase !== 'stable') timer = setTimeout(load, 5000)
  }
}

async function advance() {
  if (!status.value || !next.value || !ready.value || saving.value) return
  const revision = status.value.revision
  const action = next.value
  try {
    const remaining = status.value.agents.filter(agent => !agent.certificate_updated).length
    const message = action.action === 'finalize' ? tr('assets.agentCertificateSettings.currentQingDanRengDaiHuanZhengTai', { message: action.message, remaining }) : action.message
    await confirmDialog(message, action.label, { confirmButtonText: action.label, type: 'warning', tone: actionTone.value })
  } catch {
    return
  }
  saving.value = true
  error.value = ''
  try {
    await agentEnrollmentApi.advance(action.action, revision)
  } catch (failure) {
    error.value = formError(failure)
  } finally {
    saving.value = false
    await load()
  }
}

onMounted(load)
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
})
</script>

<template>
  <section class="agent-certificates" :aria-label="tr('assets.agentCertificateSettings.agentZhengShu')">
    <div class="certificate-heading">
      <el-button link type="primary" :loading="loading" :disabled="saving" @click="load">{{ tr('assets.agentCertificateSettings.refresh') }}</el-button>
    </div>
    <CollectionState :loading="loading && !status" :error="failed ? tr('assets.agentCertificateSettings.agentZhengShuStatusLoadFailed') : ''" :count="1" @retry="load">
      <template v-if="status">
        <el-alert v-if="status.expiry_warning" :title="tr('assets.agentCertificateSettings.caJuLiDaoQiBuLiXianDevice')" type="warning" :closable="false" />
        <p class="certificate-phase">{{ labels[status.phase] }}</p>
        <el-table v-responsive-table class="oc-list-surface" :data="status.authorities" :show-header="status.authorities.length > 0" :aria-label="tr('assets.agentCertificateSettings.caZhengShu')">
          <el-table-column class-name="oc-mobile-primary" prop="role" :label="tr('assets.agentCertificateSettings.yongTu')" />
          <el-table-column :label="tr('assets.agentCertificateSettings.youXiaoZhi')" min-width="180">
            <template #default="{ row }">{{ new Date(row.not_after).toLocaleDateString(locale) }}</template>
          </el-table-column>
        </el-table>
        <el-table v-if="status.agents.length" v-responsive-table :data="status.agents" class="agent-progress oc-list-surface" :aria-label="tr('assets.agentCertificateSettings.agentZhengShuConfirm')">
          <el-table-column class-name="oc-mobile-primary" prop="host_name" :label="tr('assets.agentCertificateSettings.asset')" min-width="160" />
          <el-table-column :label="tr('assets.agentCertificateSettings.xinRenSaved')" min-width="120">
            <template #default="{ row }">{{ row.trusted ? tr('assets.agentCertificateSettings.yiConfirm') : tr('assets.agentCertificateSettings.dengDaiConfirm') }}</template>
          </el-table-column>
          <el-table-column :label="tr('assets.agentCertificateSettings.currentCaZhengShu')" min-width="130">
            <template #default="{ row }">{{ row.certificate_updated ? tr('assets.agentCertificateSettings.yiConfirm') : tr('assets.agentCertificateSettings.dengDaiHuanZheng') }}</template>
          </el-table-column>
        </el-table>
        <el-alert v-if="error" :title="error" type="error" :closable="false" class="certificate-error" />
        <el-button v-if="next" :type="actionTone" :loading="saving" :aria-busy="saving" :disabled="!ready || loading" class="certificate-action oc-stable-loading" @click="advance">{{ next.label }}</el-button>
        <el-collapse v-model="technical" class="certificate-technical">
          <el-collapse-item :title="tr('assets.agentCertificateSettings.zhengShuGongKaiInformation')" name="technical">
            <dl v-for="authority in status.authorities" :key="authority.id">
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

.agent-progress, .certificate-error {
  margin-top: 20px;
}

.certificate-action {
  margin: 20px 0;
}

.certificate-technical dd {
  margin: 8px 0 20px;
  overflow-wrap: anywhere;
  font-family: monospace;
}
</style>
