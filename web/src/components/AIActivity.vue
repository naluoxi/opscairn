<script setup lang="ts">
import { punctuation, tr, type MessageKey } from '@/i18n'
import { computed, nextTick, ref, watch, watchEffect } from 'vue'
import { activitySummaryTitleLimit, canonicalToolName, toolStateCode, toolStateLabel, toolSummary, type ActivitySegment } from '@/ai/activity'
import { executionOutput, progressForTool, type ExecutionSnapshots } from '@/ai/execution'
import { toolOutcomeCode, toolOutcomeLabel, toolPresentation } from '@/ai/toolPresentation'
import { registrationActions } from '@/ai/registration'
import { credentialArtifact, credentialDownloadURL } from '@/ai/credentialArtifact'
import { automaticReviewPending } from '@/ai/approval'
import type { AIPhase, AIToolCall, ExecutionApproval } from '@/apis/ai'
import AppIcon from './AppIcon.vue'
import AIExecutionOutput from './AIExecutionOutput.vue'
import AIExecutionApproval from './AIExecutionApproval.vue'
import AIMessage from './AIMessage.vue'

const props = defineProps<{
  segment: ActivitySegment
  active: boolean
  phase?: AIPhase
  resourceNames: Record<string, string>
  executionProgress: ExecutionSnapshots
  toolApprovals?: ExecutionApproval[]
  pendingToolIds?: string[]
  conversationId?: string
  compactionLabel?: string
}>()
const presentations = computed(() => Object.fromEntries(
  props.segment.tools.map(tool => {
    const omitFilePath = props.toolApprovals?.some(operation => operation.tool_id === tool.id && operation.file_diff)
    return [tool.id, toolPresentation(tool, props.resourceNames, progressForTool(tool, props.executionProgress), omitFilePath)]
  }),
))
const artifacts = computed(() => Object.fromEntries(
  props.segment.tools.map(tool => [tool.id, credentialArtifact(tool, progressForTool(tool, props.executionProgress))]),
))
const reviewing = computed(() => new Set(
  props.toolApprovals?.filter(automaticReviewPending).map(op => op.tool_id),
))
function commandOutput(tool: AIToolCall) {
  return ['execute_shell', 'get_execution_output', 'get_execution_status', 'cancel_execution']
    .includes(canonicalToolName(tool.name))
    ? executionOutput(tool, props.executionProgress)
    : ''
}
const actions: Record<string, [label: MessageKey, icon: string]> = {
  ...registrationActions,
  web_search: ['ai.aiActivity.searchWangYe', 'globe'],
  web_fetch: ['ai.aiActivity.readWangYe', 'globe'],
  list_execution_targets: ['ai.aiActivity.queryExecuteConnection', 'server'],
  open_execution_session: ['ai.aiActivity.jianLiExecuteSession', 'terminal'],
  execute_shell: ['ai.aiActivity.executeMingLing', 'terminal'],
  read_file: ['ai.aiActivity.readFile', 'file'],
  edit_file: ['ai.aiActivity.editFile', 'edit'],
  personal_copy_file: ['ai.aiActivity.copyFile', 'file'],
  personal_copy_list: ['ai.aiActivity.chaKanFileDirectory', 'folder'],
  asset_request_private_input: ['ai.private.title', 'key'],
  personal_request_access: ['ai.aiActivity.chooseGeRenSpaceFile', 'folder'],
  personal_read_file: ['ai.aiActivity.readSuoXuanFile', 'file'],
  memory_list: ['ai.aiActivity.queryMemory', 'search'],
  memory_read: ['ai.aiActivity.readMemory', 'archive'],
  memory_save: ['ai.aiActivity.saveMemory', 'archive'],
  memory_delete: ['ai.aiActivity.deleteMemory', 'trash'],
  asset_docker_read: ['ai.aiActivity.queryContainerStatus', 'server'],
  asset_smart_read: ['ai.aiActivity.readCiPanHuanCun', 'server'],
  asset_smart_history: ['ai.aiActivity.readCiPanLiShi', 'history'],
  alert_get_context: ['ai.aiActivity.readAlertShangXiaWen', 'warning'],
  execute_sql: ['ai.aiActivity.executeSql', 'database'],
  query_sql: ['ai.aiActivity.zhiDuQuerySql', 'database'],
  get_database_session_context: ['ai.aiActivity.readShiWuShangXiaWen', 'database'],
  begin_transaction: ['ai.aiActivity.kaiShiShiWu', 'database'],
  commit_transaction: ['ai.aiActivity.submitShiWu', 'database'],
  rollback_transaction: ['ai.aiActivity.huiGunShiWu', 'database'],
  close_execution_session: ['ai.aiActivity.guanBiSession', 'disconnect'],
  get_execution_status: ['ai.aiActivity.heDuiYuanExecuteResult', 'search'],
  get_execution_output: ['ai.aiActivity.readExecuteOutput', 'terminal'],
  cancel_execution: ['ai.aiActivity.tingZhiExecute', 'pause'],
  list_assets: ['ai.aiActivity.queryAsset', 'server'],
  get_asset_metrics: ['ai.aiActivity.readZuiXinZhiBiao', 'chart'],
  get_asset_metric_history: ['ai.aiActivity.readLiShiZhiBiao', 'chart'],
  list_databases: ['ai.aiActivity.queryDatabase', 'database'],
  get_database_schema: ['ai.aiActivity.readDatabaseJieGou', 'database'],
}

function completedLabel(tool: AIToolCall, name: string, label: string) {
  const result = tool.result
  if (result && typeof result === 'object') {
    if (name === 'read_file' && 'exists' in result && result.exists === false) return tr('ai.aiActivity.yiJianChaFile')
    if ('changed' in result && result.changed === false) return tr('ai.aiActivity.wuGaiDong', { label })
  }
  if (name === 'execute_shell') return tr('ai.aiActivity.yiYunXingMingLing')
  return tr('ai.aiActivity.yi', { label })
}

const rows = computed(() => props.segment.tools.map(tool => {
  const name = canonicalToolName(tool.name)
  const known = Object.prototype.hasOwnProperty.call(actions, name) ? actions[name] : undefined
  const action = known ? tr(known[0]) : tool.name
  const icon = known?.[1] ?? 'settings'
  const pending = props.pendingToolIds?.includes(tool.id) === true
  const review = reviewing.value.has(tool.id)
  const progress = progressForTool(tool, props.executionProgress)
  const outcome = !pending && !review ? toolOutcomeCode(tool, progress) : undefined
  const stateCode = pending ? 'pending' : review ? 'reviewing' : outcome ?? toolStateCode(tool, progress)
  const state = pending ? tr('ai.aiActivity.dengDaiPiZhun') : review ? tr('ai.aiActivity.reviewing')
    : outcome ? toolOutcomeLabel(outcome) : toolStateLabel(stateCode)
  const label = known && stateCode === 'completed' ? completedLabel(tool, name, action) : action
  return { tool, label, icon, stateCode, state, pending, review, detail: toolSummary(tool, props.resourceNames) }
}))

const pending = computed(() => rows.value.find(row => row.pending))
const review = computed(() => rows.value.find(row => row.review))
const working = computed(() => rows.value.filter(row =>
  row.tool.status === 'running' && ['reviewing', 'running', 'executing', 'stillRunning', 'stopping'].includes(row.stateCode),
))
const runningTool = computed(() => props.active && (!props.phase || props.phase === 'tool') && working.value.length > 0)
const showingTools = computed(() => pending.value || review.value || runningTool.value || !props.active)
const singleWebTool = computed(() => rows.value.length === 1 && showingTools.value &&
  ['web_search', 'web_fetch'].includes(canonicalToolName(rows.value[0]!.tool.name) ?? ''),
)

const opened = ref(false)
const thinkingOpened = ref(false)
const thinkingBody = ref<HTMLElement>()
const publicThinking = computed(() =>
  !showingTools.value && props.phase === 'reasoning' ? props.segment.publicThinking : undefined,
)
const expanded = computed(() => publicThinking.value ? thinkingOpened.value : opened.value)
watch(() => !!publicThinking.value, () => { thinkingOpened.value = false }, { flush: 'sync' })
function toggleDetails() {
  if (publicThinking.value) thinkingOpened.value = !thinkingOpened.value
  else opened.value = !opened.value
}
watch(publicThinking, async () => {
  const body = thinkingBody.value
  if (!body || body.scrollHeight - body.scrollTop - body.clientHeight >= 40) return
  await nextTick()
  if (body === thinkingBody.value) body.scrollTop = body.scrollHeight
})

const incomingSummary = computed(() => props.active ? props.segment.summaryText ?? '' : '')
const admittedSummary = ref<number>()
const summaryText = ref('')
watch(() => props.segment.summaryIndex, (index, old, cleanup) => {
  if (import.meta.env.SSR || index === undefined || (old !== undefined && index < old)) {
    admittedSummary.value = index
    return
  }
  // A title may arrive only a frame before the next title or tool.
  const timer = setTimeout(() => { admittedSummary.value = index }, 160)
  cleanup(() => clearTimeout(timer))
}, { immediate: true })
watchEffect(() => {
  if (!incomingSummary.value || admittedSummary.value === props.segment.summaryIndex || runningTool.value)
    summaryText.value = incomingSummary.value
})
const summaryTitle = computed(() => {
  const line = summaryText.value.split(/\r?\n/, 1)[0]?.trim() ?? ''
  const chars = Array.from(line)
  return chars.length > activitySummaryTitleLimit
    ? chars.slice(0, activitySummaryTitleLimit).join('').trimEnd() + '…'
    : line
})
const summaryDetails = computed(() => {
  const [first, ...rest] = summaryText.value.split(/\r?\n/)
  return first === summaryTitle.value ? rest.join('\n').trim() : summaryText.value
})
const focusRow = computed(() => pending.value || review.value ||
  (runningTool.value && working.value.length === 1 ? working.value[0] : undefined) ||
  (rows.value.length === 1 ? rows.value[0] : undefined),
)
const toolTitle = computed(() => {
  const current = focusRow.value
  if (current) {
    const action = current.stateCode === 'executing' && canonicalToolName(current.tool.name) === 'execute_shell'
      ? tr('ai.aiActivity.ongoingYunXingMingLing') : current.label
    const label = current.detail ? `${action} · ${current.detail}` : action
    if (current.pending) return tr('ai.aiActivity.dengDaiPiZhunLabel', { label })
    if (!expanded.value && current.stateCode === 'unknown')
      return punctuation.value.withParentheses(label, current.state)
    return label
  }
  const counts = new Map<string, number>()
  for (const { label, state, stateCode, tool } of rows.value) {
    const showState = !expanded.value && tool.status !== 'running' && stateCode !== 'completed'
    const title = showState ? punctuation.value.withParentheses(label, state) : label
    counts.set(title, (counts.get(title) ?? 0) + 1)
  }
  return Array.from(counts, ([label, count]) => count > 1 ? tr('ai.aiActivity.ci', { label, count }) : label).join(punctuation.value.list)
})
const heading = computed(() => {
  if (showingTools.value) return toolTitle.value
  if (publicThinking.value) return tr('ai.aiActivity.ongoingSiKao')
  if (summaryTitle.value) return summaryTitle.value
  return props.phase === 'output' ? tr('ai.aiActivity.ongoingHuiFu') : tr('ai.aiActivity.siKaoZhong')
})
const headingIcon = computed(() => {
  if (pending.value) return 'hand'
  if (review.value) return 'shieldTerminal'
  if (showingTools.value) return (focusRow.value || rows.value[0])?.icon
})
const shimmer = computed(() => props.active && !pending.value)
const hasDetails = computed(() => !!(publicThinking.value || summaryDetails.value || rows.value.length))
</script>

<template>
  <div
    v-if="segment.type === 'compacting' || segment.type === 'compacted'"
    class="activity compaction-activity"
    role="status"
  >
    <AppIcon name="compaction" :size="15" class="activity-icon" />
    <span class="activity-title" :class="{ 'ai-activity-shimmer': segment.type === 'compacting' }">
      {{ compactionLabel ?? (segment.type === 'compacting' ? tr('ai.aiActivity.ongoingYouHuaDuiHua') : tr('ai.aiActivity.shangXiaWenYiYaSuo')) }}
    </span>
  </div>
  <section v-else-if="heading" class="activity">
    <button
      v-if="hasDetails"
      type="button"
      class="activity-heading"
      :aria-expanded="expanded"
      :aria-label="review && !pending ? tr('ai.aiActivity.ongoingZiDongShenCha', { heading }) : undefined"
      :title="review && !pending ? tr('ai.aiActivity.reviewing') : undefined"
      @click="toggleDetails"
    >
      <AppIcon v-if="headingIcon" :name="headingIcon" :size="15" class="activity-icon" />
      <span class="activity-title" :class="{ 'ai-activity-shimmer': shimmer }">{{ heading }}</span>
      <AppIcon name="chevronDown" :size="13" class="chevron" :class="{ opened: expanded, 'thinking-chevron': publicThinking }" />
    </button>
    <span
      v-else
      class="activity-standalone"
      :class="{ 'ai-activity-shimmer': shimmer }"
    >{{ heading }}</span>
    <div v-if="hasDetails && (opened || thinkingOpened)" v-show="expanded" class="activity-body">
      <div v-if="publicThinking && thinkingOpened" ref="thinkingBody" class="reasoning-text" tabindex="0">{{ publicThinking }}</div>
      <div v-else-if="!showingTools && summaryDetails" class="reasoning-text">{{ summaryDetails }}</div>
      <ul v-if="rows.length" class="tool-list">
        <li v-for="{ tool, label, icon, state, stateCode, detail, review } in rows" :key="tool.id">
          <component :is="singleWebTool ? 'div' : 'details'" class="tool-detail">
            <summary v-if="!singleWebTool" class="tool-heading">
              <span v-if="review" class="tool-icon" :title="tr('ai.aiActivity.reviewing')" role="img" :aria-label="tr('ai.aiActivity.reviewing')">
                <AppIcon name="shieldTerminal" :size="15" />
              </span>
              <AppIcon v-else class="tool-icon" :name="icon" :size="15" />
              <span class="tool-name">{{ label }}</span>
              <span v-if="detail" class="tool-summary">{{ detail }}</span>
              <span v-if="stateCode !== 'completed'" class="tool-status" :class="tool.status">{{ state }}</span>
              <AppIcon name="chevronDown" :size="12" class="tool-chevron" />
            </summary>
            <div class="tool-payload" :class="{ 'tool-payload-direct': singleWebTool }">
              <span v-if="singleWebTool && stateCode !== 'completed'" class="tool-status" :class="tool.status">{{ state }}</span>
              <p v-if="presentations[tool.id]?.reason" class="tool-reason">
                {{ tr('ai.aiActivity.yuanYin', { presentations: presentations[tool.id]!.reason }) }}
              </p>
              <template v-if="presentations[tool.id]?.code">
                <div class="payload-label">{{ presentations[tool.id]!.code!.label }}</div>
                <pre>{{ presentations[tool.id]!.code!.text }}</pre>
              </template>
              <dl v-if="presentations[tool.id]?.fields.length || presentations[tool.id]?.webPages?.title" class="tool-fields">
                <template v-for="(field, index) in presentations[tool.id]!.fields" :key="index">
                  <dt>{{ field.label }}</dt>
                  <dd>{{ field.value }}</dd>
                </template>
                <template v-if="presentations[tool.id]?.webPages?.title">
                  <dt>{{ tr('ai.aiActivity.yeMianBiaoTi') }}</dt>
                  <dd class="tool-web-pages">
                    <span>{{ presentations[tool.id]!.webPages!.title }}</span>
                    <AIMessage
                      v-if="presentations[tool.id]!.webPages!.sources.length"
                      :sources="presentations[tool.id]!.webPages!.sources"
                      citations-only
                    />
                  </dd>
                </template>
              </dl>
              <AIMessage
                v-if="presentations[tool.id]?.webPages && !presentations[tool.id]!.webPages!.title"
                :sources="presentations[tool.id]!.webPages!.sources"
                citations-only
              />
              <AIExecutionApproval
                v-for="operation in toolApprovals?.filter(item => item.tool_id === tool.id && !automaticReviewPending(item))"
                :key="operation.id"
                :operation="operation"
                :busy="false"
                embedded
              />
              <AIExecutionOutput
                v-if="commandOutput(tool)"
                :text="commandOutput(tool)"
              />
              <div v-for="(table, index) in presentations[tool.id]?.tables" :key="index" class="tool-table">
                <p v-if="table.title" class="payload-label">{{ table.title }}</p>
                <table>
                  <thead>
                    <tr>
                      <th v-for="(column, columnIndex) in table.columns" :key="columnIndex">{{ column }}</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr v-for="(row, rowIndex) in table.rows" :key="rowIndex">
                      <td v-for="(value, columnIndex) in row" :key="columnIndex">
                        <span v-if="value === null" class="empty-value">NULL</span>
                        <span v-else-if="value === ''" class="empty-value">{{ tr('ai.aiActivity.kongZiFuChuan') }}</span>
                        <span v-else>{{ value }}</span>
                      </td>
                    </tr>
                  </tbody>
                </table>
                <p v-if="!table.rows.length" class="empty-value">{{ tr('ai.aiActivity.value0Xing') }}</p>
              </div>
              <p v-for="(message, index) in presentations[tool.id]?.messages" :key="index" class="tool-message">{{ message }}</p>
              <a
                v-if="conversationId && artifacts[tool.id]"
                class="credential-download"
                :href="credentialDownloadURL(conversationId, artifacts[tool.id]!.id)"
                download
              >{{ tr('ai.aiActivity.xiaZai', { artifacts: artifacts[tool.id]!.label }) }}</a>
            </div>
          </component>
        </li>
      </ul>
    </div>
  </section>
</template>

<style scoped>
.activity {
  min-width: 0;
  color: var(--oc-muted);
  font-size: 13px;
  line-height: 1.65;
}
.activity-heading,
.tool-heading,
.compaction-activity {
  display: flex;
  align-items: center;
  width: fit-content;
  max-width: 100%;
  gap: 7px;
  min-height: 24px;
}
.activity-heading,
.tool-heading {
  cursor: pointer;
}
.activity-heading {
  padding: 0;
  border: 0;
  background: none;
  color: inherit;
  font: inherit;
  text-align: left;
}
.activity-heading:hover,
.tool-heading:hover {
  color: var(--oc-text);
}
.activity-heading:focus-visible,
.tool-heading:focus-visible {
  border-radius: 3px;
  outline: 2px solid var(--oc-primary);
  outline-offset: 2px;
}
.activity-title,
.tool-summary {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.activity-standalone {
  display: block;
  width: fit-content;
  max-width: 100%;
  overflow-wrap: anywhere;
}
.activity-icon,
.tool-icon,
.chevron,
.tool-chevron {
  flex-shrink: 0;
}
.tool-icon {
  display: inline-flex;
}
.chevron,
.tool-chevron {
  color: var(--oc-muted);
  transform: rotate(-90deg);
}
.chevron.opened,
.tool-detail[open] > .tool-heading .tool-chevron {
  transform: rotate(0);
}
@media (hover: hover) {
  .chevron:not(.opened, .thinking-chevron),
  .tool-chevron {
    opacity: 0;
  }
  .activity-heading:is(:hover, :focus-visible) .chevron,
  .tool-heading:is(:hover, :focus-visible) .tool-chevron,
  .tool-detail[open] > .tool-heading .tool-chevron {
    opacity: 1;
  }
}
@media (prefers-reduced-motion: no-preference) and (forced-colors: none) {
  @supports (background-clip: text) and (color: color-mix(in srgb, black, white)) {
    :global(html.workspace-theme .ai-activity-shimmer) {
      --activity-glint: color-mix(in srgb, var(--oc-muted) 35%, var(--oc-text));
    }
    :global(.ai-activity-shimmer) {
      --activity-glint-half-width: max(1em, 7%);
      color: transparent;
      -webkit-text-fill-color: transparent;
      background-image: linear-gradient(
        90deg,
        var(--oc-muted) calc(50% - var(--activity-glint-half-width)),
        var(--activity-glint, color-mix(in srgb, var(--oc-muted) 30%, var(--oc-surface))) 50%,
        var(--oc-muted) calc(50% + var(--activity-glint-half-width))
      );
      background-clip: text;
      background-size: calc(240% + 2em) 100%;
      background-repeat: no-repeat;
      opacity: var(--personal-text-alpha);
      animation: activity-sweep 5.2s linear infinite;
    }
  }
}
@keyframes activity-sweep {
  0%, 100% { -webkit-text-fill-color: transparent; }
  0%, 32.5% { background-position: 100% 0; }
  50%, 100% { background-position: 0% 0; }
}
.activity-body {
  margin: 4px 0 2px 7px;
  padding-left: 16px;
  border-left: 1px solid var(--oc-border);
}
.reasoning-text {
  max-height: 16.5em;
  overflow-y: auto;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}
.tool-list {
  margin: 0;
  padding: 0;
  list-style: none;
}
.tool-list li + li {
  margin-top: 3px;
}
.tool-heading {
  width: 100%;
  list-style: none;
}
.tool-heading::-webkit-details-marker {
  display: none;
}
.tool-payload {
  margin: 10px 0 14px 21px;
  color: var(--oc-secondary);
}
.tool-payload-direct { margin-left: 0; }
.payload-label {
  margin: 10px 0 6px;
  font-size: 11px;
  color: var(--oc-muted);
}
.tool-payload pre {
  margin: 0;
  padding: 12px 14px;
  max-height: 320px;
  overflow: auto;
  border-radius: 6px;
  background: var(--oc-bg);
  white-space: pre;
  font-family: var(--oc-mono);
  font-size: 12px;
  line-height: 1.7;
}
.tool-payload p {
  margin: 0;
}
.tool-reason {
  overflow-wrap: anywhere;
}
.tool-fields {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: 4px 12px;
  margin: 10px 0;
  overflow-wrap: anywhere;
}
.tool-fields dt,
.empty-value {
  color: var(--oc-muted);
}
.tool-fields dd {
  margin: 0;
}
.tool-web-pages {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 6px;
  min-width: 0;
}
.tool-payload :deep(.execution-output) {
  margin-left: 0;
}
.tool-table {
  margin-top: 10px;
  max-height: 320px;
  overflow: auto;
}
.tool-table table {
  width: 100%;
  border-collapse: collapse;
  text-align: left;
}
.tool-table th,
.tool-table td {
  padding: 6px 10px;
  border-bottom: 1px solid var(--oc-border);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.tool-payload .tool-message {
  margin-top: 8px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.credential-download {
  display: inline-block;
  margin-top: 10px;
  color: var(--oc-primary);
  text-decoration: none;
}
.credential-download:hover {
  text-decoration: underline;
}
.tool-name {
  flex-shrink: 0;
  max-width: 50%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.tool-status {
  flex-shrink: 0;
  font-size: 11px;
}
.tool-status.failed,
.tool-status.interrupted {
  color: var(--el-color-danger);
}
</style>
