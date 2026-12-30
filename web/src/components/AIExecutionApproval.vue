<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref, watch } from 'vue'
import AIPersonalFilePicker from './AIPersonalFilePicker.vue'
import type { ExecutionApproval, PersonalSelection } from '@/apis/ai'
import { registrationActions, registrationFields } from '@/ai/registration'
import { automaticReviewPending, humanDecisionPending } from '@/ai/approval'
import { isShellCommand } from '@/ai/activity'
import { assetFileActions, workspaceActions, workspaceTransferFields } from '@/ai/workspaceTools'
import AppIcon from './AppIcon.vue'
import AIFileDiff from './AIFileDiff.vue'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{
  operation: ExecutionApproval
  busy: boolean
  embedded?: boolean
}>()
const emit = defineEmits<{ decide: [operation: ExecutionApproval, approve: boolean, items?: PersonalSelection[], registrationPassword?: string] }>()
const pending = computed(() =>
  props.operation.decision === 'pending' && props.operation.status === 'prepared',
)
const labels: Record<string, string> = {
  get asset_import_file() { return tr(assetFileActions.asset_import_file[0]) },
  get asset_export_file() { return tr(assetFileActions.asset_export_file[0]) },
  get open_execution_session() { return tr('ai.aiExecutionApproval.jianLiExecuteSession') },
  get execute_shell() { return tr('ai.aiExecutionApproval.executeMingLing') },
  get read_file() { return tr('ai.aiExecutionApproval.readFile') },
  get edit_file() { return tr('ai.aiExecutionApproval.editFile') },
  get personal_copy_file() { return tr('ai.aiExecutionApproval.copyFile') },
  get personal_request_access() { return tr('ai.aiExecutionApproval.chooseGeRenSpaceFile') },
  get execute_sql() { return tr('ai.aiExecutionApproval.executeSql') },
  get query_sql() { return tr('ai.aiExecutionApproval.zhiDuQuerySql') },
  get get_database_session_context() { return tr('ai.aiExecutionApproval.readShiWuShangXiaWen') },
  get begin_transaction() { return tr('ai.aiExecutionApproval.kaiShiShiWu') },
  get commit_transaction() { return tr('ai.aiExecutionApproval.submitShiWu') },
  get rollback_transaction() { return tr('ai.aiExecutionApproval.huiGunShiWu') },
  get close_execution_session() { return tr('ai.aiExecutionApproval.guanBiExecuteSession') },
  get get_execution_status() { return tr('ai.aiExecutionApproval.queryExecuteStatus') },
}
const workspaceAction = computed(() => {
  const { action, request } = props.operation
  if (!Object.prototype.hasOwnProperty.call(workspaceActions, action)) return
  const label = tr(workspaceActions[action]![0])
  return request.background ? [label, tr('ai.workspaceTools.background')].join(' · ') : label
})
const transfer = computed(() => workspaceTransferFields(props.operation.action, props.operation.request))
const diff = computed(() => {
  const { action, file_diff, request } = props.operation
  if (file_diff) return file_diff
  if (action === 'workspace_edit_file' && request.path && request.old_string)
    return { path: request.path, before: request.old_string, after: request.new_string ?? '' }
})
const description = computed(() =>
  props.operation.request.description?.trim() ||
  workspaceAction.value || labels[props.operation.action] || props.operation.action,
)
const reason = computed(() => props.operation.request.reason?.trim())
const registration = computed(() => props.operation.request.registration)
const password = ref<HTMLInputElement>()
const hasPassword = ref(false)
watch(() => props.operation.id, () => { hasPassword.value = false })
function decide(approve: boolean) {
  if (props.busy) return
  const input = password.value
  const secret = approve && registration.value?.needs_credentials ? input?.value : undefined
  if (approve && registration.value?.needs_credentials && !secret) return
  if (input) input.value = ''
  hasPassword.value = false
  if (secret) emit('decide', props.operation, true, undefined, secret)
  else emit('decide', props.operation, approve)
}
const requestFields = computed(() => {
  if (transfer.value.length) {
    const origin = props.operation.request.library_origin_host
    if (origin) return [{ label: tr('ai.aiExecutionApproval.laiYuanAsset'), value: origin }, ...transfer.value]
    const source = props.operation.request.personal_source
    if (!source?.origin_host) return transfer.value
    return [{
      label: tr('ai.aiExecutionApproval.laiYuanAsset'),
      value: [source.origin_name, source.origin_host].filter(Boolean).join(' · '),
    }, ...transfer.value]
  }
  if (registration.value) return registrationFields(registration.value)
  const copy = props.operation.request.personal_copy
  if (copy) {
    const connection = copy.agent_id ? `Agent#${copy.agent_id}` : `SSH#${copy.connection_id}`
    const space = tr('ai.aiExecutionApproval.geRenSpace', { spacePath: copy.space_path })
    const asset = [props.operation.target, props.operation.connection_name, connection, copy.asset_path].filter(Boolean).join(' · ')
    const outgoing = copy.direction === 'space_to_asset'
    return [{ label: tr('ai.aiExecutionApproval.yuanFile'), value: outgoing ? space : asset }, { label: tr('ai.aiExecutionApproval.muBiaoFile'), value: outgoing ? asset : space }]
  }
  return props.operation.request.path && !diff.value
    ? [{ label: tr('ai.aiExecutionApproval.file'), value: props.operation.request.path }] : []
})
const copyFields = computed(() => {
  const copy = props.operation.request.personal_copy
  if (!copy) return []
  const outgoing = copy.direction === 'space_to_asset'
  // Keep untrusted names within their own rows and show the stable identifiers.
  const name = (value: string) => value.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, '�')
  const hostID = props.operation.request.host_id
  return [
    { label: tr('ai.aiExecutionApproval.laiYuanAsset'), value: [name(props.operation.request.personal_source?.origin_name || ''), props.operation.request.personal_source?.origin_host].filter(Boolean).join(' · ') },
    { label: tr('ai.aiExecutionApproval.muBiaoAsset'), value: [name(props.operation.target), hostID].filter(Boolean).join(' · ') },
    { label: tr('ai.aiExecutionApproval.connect'), value: copy.agent_id ? `Agent · ${copy.agent_id}` :
      [name(props.operation.connection_name || 'SSH'), `SSH#${copy.connection_id}`].join(' · ') },
    { label: outgoing ? tr('ai.aiExecutionApproval.yuanFileGeRenSpace') : tr('ai.aiExecutionApproval.yuanFileAsset'), value: outgoing ? copy.space_path : copy.asset_path },
    { label: outgoing ? tr('ai.aiExecutionApproval.muBiaoFileAsset') : tr('ai.aiExecutionApproval.muBiaoFileGeRenSpace'), value: outgoing ? copy.asset_path : copy.space_path },
  ]
})
const copyDialog = ref(false)
const pendingPicker = computed(() => !props.embedded && pending.value && props.operation.action === 'personal_request_access')
const pendingCopy = computed(() => !props.embedded && pending.value && props.operation.request.personal_copy &&
  props.operation.request.personal_source?.origin_host && props.operation.request.personal_source.origin_host !== props.operation.request.host_id
  ? props.operation.id : '')
watch(pendingCopy, id => { copyDialog.value = Boolean(id) }, { immediate: true })
function decideCopy(approve: boolean) {
  if (pendingCopy.value && !props.busy) emit('decide', props.operation, approve)
}
const review = computed(() => props.operation.review)
const reviewStatus = computed(() => review.value?.status || props.operation.review_status)
const manual = computed(() => !props.embedded && humanDecisionPending(props.operation) &&
  !pendingPicker.value && !pendingCopy.value)
const prompt = computed(() => {
  if (registration.value && Object.prototype.hasOwnProperty.call(registrationActions, props.operation.action))
    return tr(registrationActions[props.operation.action]![0])
  if (Object.prototype.hasOwnProperty.call(assetFileActions, props.operation.action)) return tr(assetFileActions[props.operation.action][0])
  if (reason.value) return reason.value
  if (isShellCommand(props.operation.action))
    return tr('ai.aiExecutionApproval.keYiRangWoYunXingMingLingMa')
  if (props.operation.request.transport === 'database' || props.operation.request.sql)
    return tr('ai.aiExecutionApproval.keYiRangWoExecuteZheDatabaseActionMa')
  if (props.operation.file_diff || props.operation.request.path || props.operation.request.personal_copy)
    return tr('ai.aiExecutionApproval.keYiRangWoExecuteZheFileActionMa')
  return tr('ai.aiExecutionApproval.keYiRangWoExecuteZheXiangActionMa')
})
const code = computed(() => props.operation.request.command || props.operation.request.sql ||
  (props.operation.action === 'workspace_write_file' ? props.operation.request.content : undefined))
const filePath = computed(() => props.operation.file_diff?.path || props.operation.request.path)
const targetName = computed(() => workspaceAction.value || props.operation.target || props.operation.request.host_id || props.operation.connection_name)
const connectionName = computed(() => props.operation.connection_name !== targetName.value ? props.operation.connection_name : '')
const requestCwd = computed(() => {
  const { action, request } = props.operation
  if (isShellCommand(action) || action === 'open_execution_session' || (filePath.value && !filePath.value.startsWith('/')))
    return request.cwd
})
const requestDescription = computed(() => {
  const text = props.operation.request.description?.trim()
  if (Object.prototype.hasOwnProperty.call(assetFileActions, props.operation.action)) return reason.value || text
  if (!text || text === prompt.value || text === filePath.value || text === code.value) return ''
  if (reason.value && (code.value || filePath.value || props.operation.request.personal_copy)) return ''
  return text
})
const preview = ref<HTMLPreElement>()
const codeExpanded = ref(false)
const longCode = ref(false)
watch(preview, (element, _, cleanup) => {
  if (!element) return
  function measure() {
    if (!element) return
    const style = getComputedStyle(element)
    longCode.value = element.scrollHeight > 3 * parseFloat(style.lineHeight) +
      parseFloat(style.paddingTop) + parseFloat(style.paddingBottom) + 1
  }
  measure()
  const observer = new ResizeObserver(measure)
  observer.observe(element)
  cleanup(() => observer.disconnect())
}, { flush: 'post' })
const advice = computed(() => review.value?.purpose === 'advice')
const reviewUnavailable = computed(() =>
  reviewStatus.value === 'failed' || reviewStatus.value === 'unconfigured',
)
const historyNotice = computed(() => review.value?.error_code === 'review_history_incomplete'
  ? tr('ai.aiExecutionApproval.buFenLiShiZhiLingBiaoHeAction') : '')
const reviewHeading = computed(() => {
  if (reviewUnavailable.value) return tr('ai.aiExecutionApproval.shenChaYiJianUnavailable')
  if (reviewStatus.value === 'reviewing') return advice.value ? tr('ai.aiExecutionApproval.ongoingFenXiFengXian') : tr('ai.aiExecutionApproval.duLiShenChaZhong')
  return advice.value ? tr('ai.aiExecutionApproval.duLiFengXianJianYi') : tr('ai.aiExecutionApproval.duLiShenChaYiJian')
})
const riskLabel = computed(() => {
  if (props.operation.risk === 'high') return tr('ai.aiExecutionApproval.jiaoGaoPingTaiPanDing')
  const labels = { low: tr('ai.aiExecutionApproval.jiaoDi'), medium: tr('ai.aiExecutionApproval.zhongDeng'), high: tr('ai.aiExecutionApproval.jiaoGao'), unknown: tr('common.status.unknown') }
  return review.value?.risk ? labels[review.value.risk] : ''
})
const recommendation = computed(() => {
  if (reviewStatus.value === 'reviewing') return ''
  if (reviewStatus.value === 'unconfigured') return tr('ai.aiExecutionApproval.weiConfigAvailableDeDuLiShenChaModel')
  if (reviewStatus.value === 'failed') {
    const reasons: Record<string, string> = {
      review_timeout: tr('ai.aiExecutionApproval.duLiShenChaTimeoutXuYouNiConfirm'),
      review_input_unavailable: tr('ai.aiExecutionApproval.benCiCaiLiaoCannotAnYouNiConfirm'),
      review_history_unavailable: tr('ai.aiExecutionApproval.shiWuShenChaCaiLiaoYouNiConfirm'),
      review_context_unavailable: tr('ai.aiExecutionApproval.shenChaShangXiaWenUnavailableYouNiConfirm'),
      review_configuration_changed: tr('ai.aiExecutionApproval.shenChaModelConfigYiBianQingAgainSubmit'),
      review_proxy_failed: tr('ai.aiExecutionApproval.shenChaModelDaiLiRequestShangYouConnection'),
      review_request_failed: tr('ai.aiExecutionApproval.duLiShenChaRequestFailedYouNiConfirm'),
      review_response_incomplete: tr('ai.aiExecutionApproval.duLiShenChaHuiFuYouNiConfirm'),
      review_output_limit: tr('ai.aiExecutionApproval.duLiShenChaHuiFuYouNiConfirm2'),
      review_response_invalid: tr('ai.aiExecutionApproval.weiHuoDeYouXiaoShenChaYiJian'),
    }
    return reasons[review.value?.error_code || ''] || tr('ai.aiExecutionApproval.weiHuoDeYouXiaoShenChaYiJian')
  }
  if (review.value?.recommendation?.trim()) return review.value.recommendation.trim()
  if (reviewStatus.value === 'ask' || review.value?.decision === 'ask') return tr('ai.aiExecutionApproval.jianYiYouNiConfirm')
  if (reviewStatus.value === 'approved' || review.value?.decision === 'approve') return tr('ai.aiExecutionApproval.jianYiExecute')
  return ''
})
const decisionNote = computed(() => {
  if (reviewUnavailable.value) return recommendation.value
  if (historyNotice.value) return historyNotice.value
  if (reviewStatus.value === 'ask') {
    return review.value?.uncertainties?.trim() || review.value?.explanation?.trim() || recommendation.value
  }
  if (reviewStatus.value === 'reviewing') return reviewHeading.value
  return ''
})
const humanDecision = computed(() => {
  if (props.operation.decision === 'denied' && props.operation.code === 'user_denied') return tr('ai.aiExecutionApproval.yiJuJue')
  if (
    props.operation.decision === 'allowed' &&
    (advice.value || ['ask', 'failed', 'unconfigured'].includes(reviewStatus.value || ''))
  ) return tr('ai.aiExecutionApproval.yiPiZhun')
  return ''
})
const foldedRecord = computed(() => props.embedded && props.operation.decision === 'allowed' &&
  Boolean(reviewStatus.value || humanDecision.value),
)
const expanded = ref(false)
const hasReviewDetails = computed(() =>
  !reviewUnavailable.value &&
  [review.value?.explanation, recommendation.value, review.value?.uncertainties]
    .some(value => value && value.length > 160),
)
function brief(value?: string) {
  const text = value?.trim() || ''
  return !expanded.value && text.length > 160 ? `${text.slice(0, 160)}…` : text
}
const state = computed(() => {
  if (props.operation.status === 'unknown') return tr('common.status.unknown')
  if (props.operation.decision === 'denied') return tr('ai.aiExecutionApproval.yiJuJue')
  if (props.operation.decision === 'expired') return tr('ai.aiExecutionApproval.piZhunRequestYiExpired')
  if (props.operation.decision === 'cancelled' || props.operation.status === 'cancelled') return tr('ai.aiExecutionApproval.cancelled')
  if (pending.value && reviewStatus.value === 'reviewing' && !advice.value) return tr('ai.aiExecutionApproval.ziDongShenChaZhong')
  if (pending.value) return advice.value ? tr('ai.aiExecutionApproval.dengDaiBenRenPiZhun') : tr('ai.aiExecutionApproval.dengDaiPiZhun')
  if (props.operation.status === 'running') return tr('ai.aiExecutionApproval.executing')
  if (props.operation.status === 'completed') return tr('ai.aiExecutionApproval.completed')
  if (props.operation.status === 'failed') return tr('ai.aiExecutionApproval.weiSuccess')
  return tr('ai.aiExecutionApproval.yiPiZhun')
})
</script>

<template>
  <AIPersonalFilePicker v-if="pendingPicker" :busy="busy" @decide="(allow, items) => emit('decide', operation, allow, items)" />
  <component
    :is="foldedRecord ? 'details' : 'section'"
    v-else-if="!automaticReviewPending(operation)"
    :class="[embedded ? 'tool-review' : 'execution-card', { manual, pending, denied: operation.decision === 'denied' }]"
    :role="manual ? 'group' : undefined"
    :aria-label="manual ? prompt : undefined"
  >
    <summary v-if="foldedRecord" class="record-toggle">{{ tr('ai.aiExecutionApproval.shenPiJiLu') }}</summary>
    <div :class="{ 'request-body': pending && !embedded }" :tabindex="manual ? 0 : undefined">
      <template v-if="manual">
        <h3>{{ prompt }}</h3>
        <div v-if="!registration" class="request-target">
          <details v-if="connectionName || operation.target_account" class="target-details">
            <summary :title="tr('ai.aiExecutionApproval.chaKanExecuteMuBiaoXiangQing')">
              <bdi>{{ targetName || tr('ai.aiExecutionApproval.executeMuBiao') }}</bdi>
              <AppIcon name="chevronDown" :size="12" />
            </summary>
            <div class="target-fields">
              <bdi v-if="connectionName">{{ tr('ai.aiExecutionApproval.connection', { connectionName }) }}</bdi>
              <bdi v-if="operation.target_account">{{ tr('ai.aiExecutionApproval.zhangHao', { targetAccount: operation.target_account }) }}</bdi>
            </div>
          </details>
          <bdi v-else-if="targetName">{{ targetName }}</bdi>
          <span v-if="operation.risk === 'high' || (!reviewUnavailable && review?.risk === 'high')" class="high-risk">{{ tr('ai.aiExecutionApproval.gaoFengXian') }}</span>
        </div>
        <p v-if="requestDescription" class="request-description">{{ requestDescription }}</p>
        <p v-if="operation.request.private_input_ref" class="request-description">
          {{ tr('ai.private.title') }} · {{ operation.request.input_purpose }}
        </p>
        <p v-if="requestCwd" class="request-cwd">{{ tr('ai.aiExecutionApproval.gongZuoDirectory') }} <bdi>{{ requestCwd }}</bdi></p>
        <p v-if="filePath && !diff && !operation.request.personal_copy && !transfer.length" class="request-path"><bdi>{{ filePath }}</bdi></p>
        <p v-if="operation.action === 'workspace_write_file' && !code" class="request-description">{{ tr('ai.toolPresentation.fileWeiKong') }}</p>
        <pre v-if="code" ref="preview" class="command-preview" :class="{ expanded: codeExpanded }">{{ code }}</pre>
        <button v-if="longCode" type="button" class="review-expand" :aria-expanded="codeExpanded"
          @click="codeExpanded = !codeExpanded">{{ codeExpanded ? tr('ai.aiExecutionApproval.shouQi') : tr('ai.aiExecutionApproval.zhanKai') }}</button>
      </template>
      <header v-else-if="!embedded">
        <AppIcon name="shield" :size="17" />
        <strong>{{ state }}</strong>
        <span>{{ description }}</span>
      </header>
      <div v-if="!manual && !embedded && !operation.request.personal_copy" class="execution-target">
        {{ operation.target }}
        <span v-if="operation.connection_name"> · {{ operation.connection_name }}</span>
        <span v-if="operation.request.transport"> · {{ operation.request.transport }}</span>
        <code v-if="operation.request.cwd">{{ operation.request.cwd }}</code>
      </div>
      <p v-if="!manual && !embedded && reason" class="execution-reason">{{ tr('ai.aiExecutionApproval.yuanYin', { reason }) }}</p>
      <pre v-if="!manual && !embedded && code">{{ code }}</pre>
      <dl v-if="requestFields.length && ((!embedded && !manual) || operation.request.personal_copy || registration || (manual && transfer.length))" class="execution-parameters">
        <template v-for="field in requestFields" :key="field.label">
          <dt>{{ field.label }}</dt>
          <dd><bdi>{{ field.value }}</bdi></dd>
        </template>
      </dl>
      <p v-if="manual && registration?.auth_type === 'password'" class="request-description">{{ tr('ai.registration.savedPassword') }}</p>
      <label v-if="manual && registration?.needs_credentials" class="registration-password">
        {{ tr('credentials.credentialsView.signInMiMa') }}
        <span class="password-input">
          <AppIcon name="lock" :size="16" aria-hidden="true" />
          <input :key="operation.id" ref="password" type="password" autocomplete="new-password"
            :disabled="busy" required maxlength="8192" @input="hasPassword = !!password?.value" />
        </span>
      </label>
      <AIFileDiff v-if="diff" :diff="diff" />
      <template v-if="manual && (reviewStatus || operation.mandatory)">
        <p v-if="decisionNote" class="request-review-reason" role="status">{{ brief(decisionNote) }}</p>
        <details v-if="review && (reviewStatus === 'approved' || reviewStatus === 'ask')" class="request-review-details">
          <summary>{{ tr('ai.aiExecutionApproval.chaKanShenChaYiJian') }}</summary>
          <p v-if="riskLabel">{{ tr('ai.aiExecutionApproval.fengXian', { riskLabel }) }}</p>
          <p v-if="review.explanation">{{ review.explanation }}</p>
          <p v-if="recommendation">{{ recommendation }}</p>
          <p v-if="review.uncertainties">{{ tr('ai.aiExecutionApproval.weiHeShi', { uncertainties: review.uncertainties }) }}</p>
          <p v-if="review.configuration_changed">{{ tr('ai.aiExecutionApproval.shenChaModelConfigYiBianGongCanKao') }}</p>
        </details>
      </template>
      <div v-else-if="reviewStatus" class="execution-review" aria-live="polite">
        <div class="review-heading">
          <strong>{{ reviewHeading }}</strong>
          <span v-if="riskLabel && (operation.risk === 'high' || !reviewUnavailable)">{{ tr('ai.aiExecutionApproval.fengXian', { riskLabel }) }}</span>
        </div>
        <p v-if="historyNotice">{{ historyNotice }}</p>
        <p v-if="review?.explanation && !reviewUnavailable">{{ brief(review.explanation) }}</p>
        <p v-if="recommendation">{{ brief(recommendation) }}</p>
        <p v-if="review?.configuration_changed">{{ tr('ai.aiExecutionApproval.shenChaModelConfigYiBianGongCanKao') }}</p>
        <p v-if="review?.uncertainties && !reviewUnavailable" class="review-uncertainties">{{ tr('ai.aiExecutionApproval.weiHeShiBrief', { brief: brief(review.uncertainties) }) }}</p>
        <button
          v-if="hasReviewDetails"
          type="button"
          class="review-expand"
          :aria-expanded="expanded"
          @click="expanded = !expanded"
        >{{ expanded ? tr('ai.aiExecutionApproval.shouQiYiJian') : tr('ai.aiExecutionApproval.chaKanWanZhengYiJian') }}</button>
      </div>
      <p v-if="humanDecision" class="execution-decision">{{ tr('ai.aiExecutionApproval.benRenJueDing', { humanDecision }) }}</p>
    </div>
    <footer v-if="!embedded && pending && (reviewStatus !== 'reviewing' || advice)">
      <slot name="queue" />
      <button :disabled="busy" @click="decide(false)">{{ tr('ai.aiExecutionApproval.juJue') }}</button>
      <button v-if="pendingCopy" class="approve" :disabled="busy" @click="copyDialog = true">{{ tr('ai.aiExecutionApproval.heDuiCopy') }}</button>
      <button v-else class="approve" :disabled="busy || (registration?.needs_credentials && !hasPassword)" @click="decide(true)">{{ tr('ai.aiExecutionApproval.yunXuYiCi') }}</button>
    </footer>
  </component>
  <ConfirmDialog v-if="pendingCopy" :model-value="copyDialog" :title="tr('ai.aiExecutionApproval.copyDaoLingYiAsset')" :confirm-text="tr('ai.aiExecutionApproval.confirmCopy')" :cancel-text="tr('ai.aiExecutionApproval.juJueCopy')"
    :busy="busy" :close-on-click-modal="false" width="520px" @confirm="decideCopy(true)" @cancel="decideCopy(false)">
    <dl class="execution-parameters copy-endpoints">
      <template v-for="field in copyFields" :key="field.label">
        <dt>{{ field.label }}</dt><dd><bdi>{{ field.value }}</bdi></dd>
      </template>
    </dl>
    <p v-if="operation.risk === 'high'" class="copy-risk">{{ tr('ai.aiExecutionApproval.muBiaoWeiYuAnQuanRuWeiZhi') }}</p>
  </ConfirmDialog>
</template>

<style scoped>
.execution-card,
.tool-review {
  font-size: 13px;
  line-height: 1.6;
}
.execution-card {
  padding: 14px 16px;
  border: 1px solid var(--oc-border);
  border-radius: 10px;
  background: var(--oc-hover);
}
.execution-card.pending {
  display: flex;
  flex-direction: column;
  min-height: 0;
  max-height: var(--approval-max-height, min(44dvh, 430px));
  border-color: #c69b51;
}
.execution-card.manual {
  padding: 14px 16px;
  border-color: var(--oc-border);
  border-radius: var(--oc-radius-dialog);
  background: var(--oc-surface);
}
.request-body {
  min-width: 0;
  min-height: 0;
  overflow: auto;
  overscroll-behavior: contain;
}
.record-toggle {
  width: fit-content;
  color: var(--oc-muted);
  font-size: 12px;
  cursor: pointer;
}
.request-target {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 6px;
  margin-top: 8px;
  color: var(--oc-secondary);
  font-size: 12px;
  overflow-wrap: anywhere;
}
.target-details {
  min-width: 0;
}
.target-details summary {
  display: flex;
  align-items: center;
  gap: 4px;
  width: fit-content;
  cursor: pointer;
  list-style: none;
}
.target-details summary::-webkit-details-marker {
  display: none;
}
.target-details summary svg {
  flex-shrink: 0;
  color: var(--oc-muted);
}
.target-details[open] summary svg {
  transform: rotate(180deg);
}
.target-fields {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 12px;
  margin-top: 4px;
}
.request-path {
  margin: 8px 0 0;
  font: 12px/1.6 var(--oc-mono);
  overflow-wrap: anywhere;
}
.request-target .high-risk {
  margin-left: auto;
  color: var(--oc-danger);
}
.manual h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  line-height: 1.5;
  overflow-wrap: anywhere;
}
.request-description,
.request-cwd,
.request-review-reason,
.request-review-details {
  margin: 6px 0 0;
  color: var(--oc-secondary);
  font-size: 12px;
  overflow-wrap: anywhere;
}
.request-review-details summary {
  width: fit-content;
  cursor: pointer;
}
.request-review-details p {
  margin: 4px 0 0;
  white-space: pre-wrap;
}
pre.command-preview {
  max-height: calc(3 * 1.6em + 16px);
  margin: 8px 0 0;
  padding: 8px 12px;
  overflow: hidden;
  background: var(--oc-bg);
  font: 500 13px/1.6 var(--oc-mono);
}
.manual .review-expand {
  display: block;
  margin-inline-start: auto;
}
pre.command-preview.expanded {
  max-height: min(32vh, 300px);
  overflow: auto;
}
.manual footer .approve {
  color: var(--oc-surface);
  background: var(--oc-text);
}
.manual footer .approve:hover:not(:disabled) {
  background: color-mix(in srgb, var(--oc-text) 88%, var(--oc-surface));
}
.execution-card.denied {
  border-color: #cb7777;
}
header {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
header > span {
  color: var(--oc-muted);
}
.execution-target {
  margin-top: 8px;
  overflow-wrap: anywhere;
}
.execution-reason {
  margin: 8px 0 0;
  overflow-wrap: anywhere;
}
.registration-password {
  display: grid;
  gap: 4px;
  margin: 10px 0 2px;
  color: var(--oc-secondary);
}
.password-input {
  display: flex;
  align-items: center;
  gap: 8px;
  padding-inline: 10px;
  color: var(--oc-muted);
  min-width: 0;
  border-radius: 6px;
  border: 1px solid var(--oc-border);
  background: var(--oc-surface);
}
.password-input:focus-within { border-color: var(--oc-primary); }
.password-input input {
  flex: 1;
  min-width: 0;
  padding: 8px 0;
  background: transparent;
  color: var(--oc-text);
  border: 0;
  outline: none;
}
.execution-parameters {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: 4px 12px;
  margin: 10px 0;
  overflow-wrap: anywhere;
}
.copy-endpoints { margin: 0; line-height: 1.65; }
.copy-endpoints dd { white-space: pre-wrap; }
.copy-risk { margin: 12px 0 0; }
.execution-parameters dt {
  color: var(--oc-muted);
}
.execution-parameters dd {
  margin: 0;
}
.execution-review {
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px solid var(--oc-border);
  overflow-wrap: anywhere;
}
.review-heading {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 8px;
}
.review-heading > span,
.review-scope,
.review-expand {
  color: var(--oc-muted);
  font-size: 12px;
}
.execution-review p {
  margin: 5px 0 0;
  white-space: pre-wrap;
}
.review-uncertainties {
  color: var(--oc-secondary);
}
.review-expand {
  margin-top: 6px;
  padding: 0;
  border: 0;
  color: var(--oc-secondary);
  background: none;
  font: inherit;
  cursor: pointer;
}
.review-expand:hover {
  color: var(--oc-text);
}
.execution-decision {
  margin: 10px 0 0;
}
code {
  display: block;
  font-size: 12px;
}
pre {
  max-height: 240px;
  margin: 10px 0;
  padding: 10px 12px;
  overflow: auto;
  border-radius: 5px;
  background: var(--oc-bg);
  font: 12px/1.7 ui-monospace, SFMono-Regular, Consolas, monospace;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
footer {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 12px;
}
footer > button {
  padding: 5px 12px;
  border: 0;
  border-radius: 6px;
  color: var(--oc-text);
  background: var(--oc-button-bg);
  font: inherit;
  cursor: pointer;
}
footer > button:hover:not(:disabled) {
  background: var(--oc-button-hover-bg);
}
footer > button.approve {
  background: var(--oc-selected);
  color: var(--oc-primary);
}
footer > button.approve:hover:not(:disabled) {
  background: color-mix(in srgb, var(--oc-primary) 14%, var(--oc-selected));
}
button:disabled {
  opacity: 0.5;
  cursor: default;
}
@media (max-width: 900px) {
  .execution-card footer button { min-height: 44px; }
}
</style>
