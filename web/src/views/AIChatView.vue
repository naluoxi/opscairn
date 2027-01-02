<script setup lang="ts">
import { locale, punctuation, tr, type MessageKey } from '@/i18n'
import * as consoleRuntime from '@/consoleRuntime'
import { computed, inject, nextTick, onBeforeUnmount, onMounted, reactive, ref, useId, watch } from 'vue'
import { onBeforeRouteLeave, onBeforeRouteUpdate, routeLocationKey, routerKey, type RouteLocationNormalized } from 'vue-router'
import { isAxiosError, isCancel } from 'axios'
import AIJumpToEnd from '@/components/AIJumpToEnd.vue'
import { useChatScroll } from '@/ai/useChatScroll'
import { useReveal } from '@/directives/reveal'
import { ChatDisplayError, chatErrorKey, turnErrorText } from '@/ai/chatErrors'
import { useAlertDialog, confirmDialog, promptDialog } from '@/utils/dialogs'
import {
  aiApi,
  sendAIMessage,
  observeAITurn,
  type AIEvent,
  type AIExecutionEvent,
  type AICacheStats,
  type AIContextReport,
  type AIContextReading,
  AIStreamError,
  type AIConversation,
  type AIModel,
  type AITurn,
  type AIImage,
  type ExecutionMode,
  type ExecutionApproval,
  type PersonalSelection,
  type AIUserMessage,
  type AIRunningInput,
  type RunningInputMode,
} from '@/apis/ai'
import AILibrary from '@/components/AILibrary.vue'
import { aiLibraryApi, type LibraryFile } from '@/apis/aiLibrary'
import { inlineImage, libraryError, useLibraryDraft, visionEstimate } from '@/ai/library'
import { bytes } from '@/apis/monitoring'
import { aiPreferencesApi, type AIAccountPreferences } from '@/apis/preferences'
import { useAuth } from '@/stores/auth'
import { useAppearance } from '@/stores/appearance'
import AIActivity from '@/components/AIActivity.vue'
import AIBackgroundTasks from '@/components/AIBackgroundTasks.vue'
import AIExecutionApproval from '@/components/AIExecutionApproval.vue'
import AIPrivateInputs from '@/components/AIPrivateInputs.vue'
import type { PrivateInput } from '@/apis/privateInputs'
import AIExecutionMode from '@/components/AIExecutionMode.vue'
import AIInputMode from '@/components/AIInputMode.vue'
import AIRunningInputs from '@/components/AIRunningInputs.vue'
import AIReplyCopy from '@/components/AIReplyCopy.vue'
import AIWebSources from '@/components/AIWebSources.vue'
import AIUserBubble from '@/components/AIUserBubble.vue'
import AIMessageRail from '@/components/AIMessageRail.vue'
import { messageAnchorKey } from '@/ai/messageNavigation'
import { matchingChatCommands, moveCommandSelection } from '@/ai/chatCommands'
import AIWorkspaceManager from '@/components/AIWorkspaceManager.vue'
import AIWorkspaceAttachments from '@/components/AIWorkspaceAttachments.vue'
import { snapshotWorkspaceReferences, type WorkspaceAttachment } from '@/ai/workspaceContext'
import { conversationWebSources } from '@/ai/webSources'
import AITurnContent from '@/components/AITurnContent.vue'
import {
  finishLiveReasoning,
  formatActivityDuration,
  isPublicSummaryState,
  tokenRate,
  toolResourceNames,
  turnDuration,
  turnTimeline,
} from '@/ai/activity'
import { updateExecutionSnapshot, type ExecutionSnapshots } from '@/ai/execution'
import AlertDiagnosisContext from '@/components/AlertDiagnosisContext.vue'
import { diagnosticPrompt, diagnosticEvent } from '@/ai/diagnosticPrompt'
import { humanDecisionPending, turnApprovals } from '@/ai/approval'
import AppIcon from '@/components/AppIcon.vue'
import AppDropdown from '@/components/AppDropdown.vue'
import AppDropdownItem from '@/components/AppDropdownItem.vue'
import BrandLogo from '@/components/BrandLogo.vue'
import ModelSettings from '@/components/ModelSettings.vue'
import { rememberReasoningSetting, restoreReasoningSetting, settingIssue, switchSetting, type ReasoningSetting } from '@/ai/reasoning'
import { formError } from '@/utils/forms'
import { containTabFocus, useMediaQuery } from '@/utils/viewport'
import { aiHistoryDrawerKey } from '@/utils/drawerSwipe'

const alertDialog = useAlertDialog()
const props = defineProps<{
  embedded?: boolean
  workspaceContext?: readonly WorkspaceAttachment[]
  workspaceContextError?: string
  workspaceContextOptions?: { target: boolean; selection: boolean }
}>()
const emit = defineEmits<{
  removeWorkspaceContext: [id: string]
  workspaceContextSent: [ids: readonly string[]]
  toggleWorkspaceContext: [kind: 'target' | 'selection']
}>()
const route = inject(routeLocationKey, undefined)
const router = inject(routerKey, undefined)
const alertEventID = ref('')
const routeConversationID = computed(() => {
  const id = route?.params.conversationId
  return !props.embedded && typeof id === 'string' && id !== 'new' ? id : ''
})
const historyDrawer = props.embedded ? undefined : inject(aiHistoryDrawerKey, undefined)
const historyOpen = historyDrawer?.open ?? ref(false)
const historyCovered = computed(() => historyDrawer?.covered.value ?? false)
const desktopHistoryCollapsed = ref(false)
const compact = useMediaQuery('(max-width: 900px)')
const mobileComposer = computed(() => compact.value && !props.embedded)
const draftViewportLimit = ref<string>()
const workbench = ref<HTMLElement>()
const historyPanel = ref<HTMLElement>()
const historyToggle = ref<HTMLButtonElement>()
const historyOverlay = computed(() => props.embedded || compact.value)
const historyVisible = computed(() => historyOverlay.value ? historyOpen.value : !desktopHistoryCollapsed.value)
const historyPanelId = computed(() => props.embedded ? 'copilot-history-panel' : 'ai-history-panel')

function toggleHistory() {
  if (historyOverlay.value) historyOpen.value = !historyOpen.value
  else desktopHistoryCollapsed.value = !desktopHistoryCollapsed.value
}

function historyKeydown(event: KeyboardEvent) {
  if (!historyOverlay.value || !historyOpen.value || historyCovered.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    historyOpen.value = false
  } else if (!props.embedded) containTabFocus(event, historyPanel.value, historyToggle.value)
}

watch([historyOpen, historyCovered], async ([open, covered], [wasOpen]) => {
  if (!historyOverlay.value || covered) return
  await nextTick()
  if (historyCovered.value || historyOpen.value !== open) return
  if (open) {
    const control = props.embedded ? historyPanel.value?.querySelector('input') : historyToggle.value
    control?.focus({ preventScroll: true })
  } else if (wasOpen) historyToggle.value?.focus({ preventScroll: true })
})
watch(compact, () => { historyOpen.value = false })
watch(() => route?.fullPath, () => { historyOpen.value = false })
const { user } = useAuth()
const { effectiveShowAIOutputDetails } = useAppearance()
const models = ref<AIModel[]>([])
const conversations = ref<AIConversation[]>([])
const current = ref<AIConversation>()
const diagnostic = computed(() => current.value?.tool_version === 10 || Boolean(alertEventID.value))
const conversationTitle = computed(() => current.value?.title_generated ? current.value.title.trim() : '')
const showChatHeading = computed(() => conversationTitle.value || current.value?.archived ||
  (current.value && current.value.tool_version < 3) || diagnostic.value)
const selectedModel = ref('')
const turns = ref<AITurn[]>([])
const webSources = computed(() => conversationWebSources(turns.value))
const chatThread = ref<HTMLElement>()
const resourceNames = computed(() => toolResourceNames(turns.value))
const executionMode = ref<ExecutionMode>('request')
const modeVersion = ref<string>()
const modeReadFailed = ref(false)
const needsMode = computed(() => !!current.value && current.value.tool_version >= 3 && !diagnostic.value)
const modeUnknown = computed(() => needsMode.value && !modeVersion.value)
const modeStatus = computed(() => modeReadFailed.value
  ? tr('ai.aiChatView.shenPiFangShiReadFailedZhongShi')
  : tr('ai.aiChatView.ongoingReadShenPiFangShi'))
let executionRead = 0
let modeChannel: BroadcastChannel | undefined
const operations = ref<ExecutionApproval[]>([])
const executionProgress = ref<ExecutionSnapshots>({})
const executionError = ref('')
const executionReconnecting = ref(false)
type DecisionSubmission = {
  conversation: string
  approve: boolean
  status: 'submitting' | 'sent' | 'failed' | 'unknown'
}
const decisionSubmissions = reactive(new Map<string, DecisionSubmission>())
const deciding = computed(() => [...decisionSubmissions.values()].some(submission =>
  submission.conversation === current.value?.id && submission.status === 'submitting',
))
const decisionOutcomeUnknown = computed(() => [...decisionSubmissions.values()].some(submission =>
  submission.conversation === current.value?.id && submission.status === 'unknown',
))
const modeChanging = ref(false)
let executionPoll: ReturnType<typeof setTimeout> | undefined
let executionObserver: AbortController | undefined
let executionReconnect: ReturnType<typeof setTimeout> | undefined

function decisionKey(conversation: string, operation: ExecutionApproval) {
  return `${conversation}:${operation.id}:${operation.digest ?? ''}`
}

function closeExecutionObserver() {
  clearTimeout(executionPoll)
  clearTimeout(executionReconnect)
  executionObserver?.abort()
  executionObserver = undefined
  executionProgress.value = {}
  executionError.value = ''
  executionReconnecting.value = false
}

function observeExecution() {
  clearTimeout(executionReconnect)
  executionObserver?.abort()
  const id = current.value?.id
  if (!id || (current.value?.tool_version ?? 0) < 3 || diagnostic.value || disposed) return
  const observer = new AbortController()
  executionObserver = observer
  const request = selection
  let syncTimer: ReturnType<typeof setTimeout> | undefined
  const syncHead = (head: NonNullable<AIExecutionEvent['head']>) => {
    clearTimeout(syncTimer)
    if (disposed || observer.signal.aborted || request !== selection) return
    const tail = latestTurn.value
    if (head.turn_id === tail?.id && head.status === tail?.status) return
    // The active stream owns its turn. A peer may already have started the next one.
    if (turnObserver || sending.value || stopping.value || loading.value) {
      syncTimer = setTimeout(() => syncHead(head), 500)
      return
    }
    void reloadTurns()
  }
  observer.signal.addEventListener('abort', () => clearTimeout(syncTimer), { once: true })
  let receivedReady = false
  void aiApi.executionEvents(id, observer.signal, (event) => {
    if (disposed || observer.signal.aborted || request !== selection) return
    executionError.value = ''
    executionReconnecting.value = false
    if (event.head) {
      if (event.head.mode_version !== modeVersion.value && !modeChanging.value) void refreshExecution()
      syncHead(event.head)
    }
    if (event.type === 'ready' && !receivedReady) {
      receivedReady = true
      executionProgress.value = {}
    } else if (event.type === 'removed' && event.execution_id) {
      delete executionProgress.value[event.execution_id]
    } else if (event.type === 'execution' && event.execution) {
      executionProgress.value = updateExecutionSnapshot(executionProgress.value, event.execution)
    }
  }).catch((cause) => {
    if (disposed || observer.signal.aborted || request !== selection) return
    if (clearUnreadableConversation(cause, id, 'action')) return
    if (cause instanceof AIStreamError && cause.status && cause.status >= 400 && cause.status < 500) {
      executionProgress.value = {}
      executionError.value = cause.message
      executionReconnecting.value = false
      return
    }
    executionError.value = ''
    executionReconnecting.value = true
    executionReconnect = setTimeout(observeExecution, 2000)
  })
}

async function refreshExecution() {
  clearTimeout(executionPoll)
  const id = current.value?.id
  if (!id || (current.value?.tool_version ?? 0) < 3 || diagnostic.value || disposed || conversationFailed.value) return
  const selected = selection
  const actor = user.value?.id
  const read = ++executionRead
  const isCurrent = () => !disposed && selected === selection && actor === user.value?.id &&
    current.value?.id === id && !conversationFailed.value && read === executionRead
  try {
    const state = await aiApi.execution(id)
    if (!isCurrent()) return
    if (!state.mode_version || !['request', 'review', 'full'].includes(state.mode)) throw new Error()
    executionMode.value = state.mode
    modeVersion.value = state.mode_version
    modeReadFailed.value = false
    operations.value = state.operations
    for (const [key, submission] of decisionSubmissions) {
      if (submission.conversation !== id || submission.status === 'submitting') continue
      const operation = state.operations.find(item => decisionKey(id, item) === key)
      // A definitive rejection can restore the card after a fresh read. A lost
      // response can still commit after a pending snapshot was taken.
      if (operation?.decision === 'pending' && operation.status === 'prepared') {
        if (submission.status === 'failed' && humanDecisionPending(operation)) decisionSubmissions.delete(key)
      } else if (sending.value) {
        // The same stream may still replay an older approval notification.
        submission.status = 'sent'
      } else decisionSubmissions.delete(key)
    }
  } catch (cause) {
    if (!isCurrent() || clearUnreadableConversation(cause, id, 'action')) return
    modeVersion.value = undefined
    modeReadFailed.value = true
  }
  if (active.value || backgroundPending.value || decisionOutcomeUnknown.value)
    executionPoll = setTimeout(refreshExecution, 1500)
}

async function chooseMode(mode: ExecutionMode) {
  if (modeChanging.value || modeUnknown.value || executionMode.value === mode) return
  const id = current.value?.id
  if (!id) {
    executionMode.value = mode
    return
  }
  if (!modeVersion.value) return
  modeChanging.value = true
  try {
    await aiApi.executionMode(id, mode, mode === 'full', modeVersion.value)
    modeChannel?.postMessage(id)
  } catch (cause) {
    if (current.value?.id === id) error.value = formError(cause, tr('ai.aiChatView.shenPiFangShiGengGaiFailed'))
  } finally {
    if (!disposed && current.value?.id === id) await refreshExecution()
    modeChanging.value = false
  }
}

async function decide(operation: ExecutionApproval, approve: boolean, items: PersonalSelection[] = [], registrationPassword?: string) {
  const id = current.value?.id
  if (!id || deciding.value || conversationFailed.value || stopping.value) return
  const key = decisionKey(id, operation)
  if (decisionSubmissions.has(key) || !pendingDecisions.value.some(item => decisionKey(id, item) === key)) return
  const actor = user.value?.id
  const selected = selection
  decisionSubmissions.set(key, { conversation: id, approve, status: 'submitting' })
  try {
    if (operation.action === 'personal_request_access') {
      await aiApi.decidePersonalAccess(id, operation.tool_id, approve, items)
    } else if (approve && operation.request.registration?.needs_credentials) {
      await aiApi.decide(id, operation, true, registrationPassword)
    } else {
      await aiApi.decide(id, operation, approve)
    }
    if (disposed || actor !== user.value?.id) return
    decisionSubmissions.set(key, { conversation: id, approve, status: 'sent' })
  } catch (cause) {
    if (disposed || actor !== user.value?.id) return
    const responseStatus = (cause as { response?: { status?: number } })?.response?.status
    const rejected = responseStatus && responseStatus >= 400 && responseStatus < 500 && responseStatus !== 408
    const status = rejected ? 'failed' : 'unknown'
    decisionSubmissions.set(key, { conversation: id, approve, status })
    if (selected === selection && clearUnreadableConversation(cause, id, 'action')) return
    if (status === 'failed' && selected === selection && current.value?.id === id) {
      error.value = formError(cause, tr('ai.aiChatView.shenPiJueDingSubmitFailed'))
    }
  }
  if (current.value?.id === id) await refreshExecution()
}

function turnOperations(turn: AITurn) {
  return turnApprovals(turn, operations.value).active.filter(operation => !humanDecisionPending(operation))
}

function turnReviewHistory(turn: AITurn) {
  return turnApprovals(turn, operations.value).history
}

function turnToolApprovals(turn: AITurn) {
  return turnApprovals(turn, operations.value).tools
}

const firstDiagnosticEvent = computed(() =>
  diagnostic.value && turns.value[0] ? diagnosticEvent(turns.value[0].input) : undefined,
)
const pendingDecisions = computed(() => {
  const id = current.value?.id
  if (!id) return []
  return operations.value.filter(operation => {
    if (!humanDecisionPending(operation)) return false
    const submission = decisionSubmissions.get(decisionKey(id, operation))
    return !submission || submission.status === 'submitting' && !submission.approve
  }).reverse()
})
function turnPendingToolIds(turn: AITurn) {
  return pendingDecisions.value
    .filter(operation => turn.tools?.some(tool => tool.id === operation.tool_id))
    .map(operation => operation.tool_id)
}
const decisionID = ref<string>()
watch(pendingDecisions, requests => {
  if (!requests.some(request => request.id === decisionID.value)) decisionID.value = requests[0]?.id
}, { immediate: true, flush: 'sync' })
const decisionIndex = computed(() => pendingDecisions.value.findIndex(request => request.id === decisionID.value))
const currentDecision = computed(() => pendingDecisions.value[decisionIndex.value])
const decisionPanel = ref<HTMLElement>()
async function selectPendingDecision(index: number) {
  const request = pendingDecisions.value[index]
  if (!request) return
  decisionID.value = request.id
  await nextTick()
  decisionPanel.value?.querySelector<HTMLElement>('.request-body')?.focus({ preventScroll: true })
}
const expandComposer = ref(false)
watch(decisionID, () => { expandComposer.value = false })
const input = ref('')
const commandListId = useId()
const commandMenu = ref<HTMLElement>()
const draftFocused = ref(false)
const dismissedCommandInput = ref('')
const selectedCommand = ref(0)
const commandNotice = ref('')
const latestTurn = computed(() => turns.value[turns.value.length - 1])
const compacting = computed(() => latestTurn.value?.manual_compaction_status?.status === 'running')
const submittingCompaction = ref(false)
let submittedCommandDraft: { through: string; text: string } | undefined
const chatCommands = [{
  name: '/compact',
  icon: 'compaction',
  get disabled() { return compactCommandBusy.value },
  get label() { return tr('ai.command.compact') },
  get description() {
    return contextMaximum.value && !firstRequest.value
      ? tr(contextEstimated.value ? 'ai.command.compactEstimatedUsage' : 'ai.command.compactUsage',
          { percent: contextUnderOnePercent.value ? '<1%' : `${contextPercent.value}%` })
      : tr('ai.command.compactDescription')
  },
  run: compactConversation,
}]
const commandMatches = computed(() => matchingChatCommands(chatCommands, input.value))
const selectedMatch = computed(() => commandMatches.value[selectedCommand.value])
const exactCommand = computed(() => chatCommands.find(command => command.name === input.value.trim()))
const commandDraftDisabled = computed(() => {
  const candidate = selectedMatch.value ?? matchingChatCommands(chatCommands, input.value.trim())[0]
  return candidate?.disabled === true
})
const commandMenuOpen = computed(() => draftFocused.value && dismissedCommandInput.value !== input.value &&
  !compacting.value && !submittingCompaction.value && commandMatches.value.length > 0)
watch([commandMenu, selectedCommand], ([menu, index]) => {
  const row = menu?.children[index] as HTMLElement | undefined
  if (!menu || !row) return
  if (row.offsetTop < menu.scrollTop) menu.scrollTop = row.offsetTop
  else if (row.offsetTop + row.offsetHeight > menu.scrollTop + menu.clientHeight)
    menu.scrollTop = row.offsetTop + row.offsetHeight - menu.clientHeight
}, { flush: 'post' })
watch(input, () => {
  selectedCommand.value = 0
  dismissedCommandInput.value = ''
  commandNotice.value = ''
}, { flush: 'sync' })
watch(() => current.value?.id, () => { commandNotice.value = '' }, { flush: 'sync' })
const workspaceAttachments = computed(() =>
  (inputSubmitting.value || inputUncertain.value ? pendingInputAttempt?.attachments : undefined)
    ?? props.workspaceContext ?? [],
)
const currentConversationId = computed(() => current.value?.id ?? '')
const reasoning = ref('')
const thinkingBudget = ref(0)
const libraryVisible = ref(false)
const libraryDraft = useLibraryDraft()
const { files: pendingFiles, drag: draggingFiles, progress: uploadProgress } = libraryDraft
const filePicker = ref<HTMLInputElement>()
const pendingFileList = ref<HTMLElement>()
watch(uploadProgress, progress => {
  if (progress) pendingFileList.value?.querySelector('.uploading')?.scrollIntoView({ block: 'nearest' })
}, { flush: 'post' })
const hasMessageDraft = computed(() =>
  !!input.value.trim() || pendingFiles.value.length > 0 ||
  workspaceAttachments.value.some(item => item.reference.kind !== 'target'),
)
const activeModel = computed(() =>
  models.value.find((model) => model.id === selectedModel.value),
)
function validContextReport(report: AIContextReport | undefined, turn: AITurn): report is AIContextReport {
  return !!report && Number.isSafeInteger(report.request_index) && report.request_index > 0 &&
    Number.isSafeInteger(report.context_tokens) && report.context_tokens > 0 &&
    !!report.model_id && !!report.model_version && (!turn.model_id || turn.model_id === report.model_id)
}

function validReading(reading: AIContextReading | undefined, turn: AITurn): reading is AIContextReading {
  return !!reading && reading.model_id === turn.model_id && !!reading.model_version &&
    Number.isSafeInteger(reading.revision) && reading.revision > 0 &&
    Number.isSafeInteger(reading.tokens) && reading.tokens > 0 && typeof reading.estimated === 'boolean'
}

function mergeReading(turn: AITurn, reading?: AIContextReading) {
  if (!validReading(reading, turn)) return
  const current = turn.usage.context_reading
  if (!validReading(current, turn) || (reading.model_version === current.model_version && reading.revision > current.revision))
    turn.usage.context_reading = reading
}

const contextReading = computed(() => {
  const model = activeModel.value
  if (!model) return
  for (let index = turns.value.length - 1; index >= 0; index--) {
    const turn = turns.value[index]
    const estimate = turn.manual_compaction
    if (estimate && Number.isSafeInteger(estimate.context_tokens) && estimate.context_tokens > 0) {
      if (estimate.model_id === model.id && estimate.model_version === model.version)
        return { tokens: estimate.context_tokens, estimated: true }
      return
    }
    const reading = turn.usage?.context_reading
    if (validReading(reading, turn)) {
      const changed = reading.model_id !== model.id || reading.model_version !== model.version
      if (changed && turn.status !== 'completed') return
      return { tokens: reading.tokens, estimated: changed || reading.estimated }
    }
    const report = turn.usage?.context_report
    if (validContextReport(report, turn)) {
      const changed = report.model_id !== model.id || report.model_version !== model.version
      if (changed && turn.status !== 'completed') return
      return { tokens: report.context_tokens, estimated: changed }
    }
    if (turn.status !== 'running' && turn.model_id && turn.model_id !== model.id) return
  }
})
const legacyContextTokens = computed(() => {
  const turn = [...turns.value].reverse().find(turn => turn.status === 'completed')
  if (!turn || turn.model_id !== selectedModel.value || turn.manual_compaction || turn.usage?.context_reading || turn.usage?.context_report) return
  const tokens = turn.usage?.context_tokens
  if (tokens !== undefined && Number.isSafeInteger(tokens) && tokens > 0) return tokens
})
const firstRequest = computed(() => !contextReading.value && !turns.value.some(turn => turn.status === 'completed'))
const contextEncoder = new TextEncoder()
function textTokens(text: string) {
  return Math.ceil(contextEncoder.encode(text).length / 4)
}
const draftTokens = computed(() => {
  // Commands don't deliver attachments. An implicit workspace target alone isn't a pending message.
  if (commandMatches.value.length || (contextReading.value && !hasMessageDraft.value)) return 0
  return textTokens(input.value) +
    (workspaceAttachments.value.length ? textTokens(JSON.stringify(workspaceAttachments.value)) : 0) +
    (activeModel.value?.supports_images ? pendingFiles.value
      .filter(file => inlineImage(file.type, file.size)).slice(0, 4)
      .reduce((sum, file) => sum + visionEstimate(activeModel.value!.protocol, file.width, file.height, activeModel.value!.model), 0) : 0)
})
const contextEstimated = computed(() => contextReading.value?.estimated !== false || draftTokens.value > 0)
const contextTokens = computed(() => {
  if (contextReading.value) return contextReading.value.tokens + draftTokens.value
  const last = turns.value[turns.value.length - 1]
  const previous =
    last?.model_id === selectedModel.value && legacyContextTokens.value !== undefined
      ? legacyContextTokens.value
      : turns.value
          .filter((turn) => turn.status === 'completed')
          .reduce(
            (sum, turn) =>
              sum +
              textTokens(turn.input + turn.output + turn.reasoning_summary + JSON.stringify(turn.tools ?? [])) +
              (turn.images?.length ?? 0) * visionEstimate(activeModel.value?.protocol ?? ''),
            0,
          )
  return previous + draftTokens.value
})
const contextMaximum = computed(() => activeModel.value?.max_context_tokens ?? 0)
const contextPercent = computed(() =>
  contextMaximum.value
    ? Math.min(
        100,
        Math.round(
          (contextTokens.value * 100) / contextMaximum.value,
        ),
      )
    : 0,
)
const contextHeading = computed(() => !contextEstimated.value ? tr('ai.aiChatView.shangXiaWenShiYongLiang')
  : firstRequest.value ? tr('ai.aiChatView.shangXiaWenShiYongLiangGaoGuSuan') : tr('ai.aiChatView.shangXiaWenShiYongLiangGuSuan'))
const contextUnderOnePercent = computed(() => contextTokens.value > 0 && contextPercent.value === 0)
const contextDetailsID = useId()
const contextControl = ref<HTMLElement>()
const contextDetailsMode = ref<'hover' | 'focus' | 'pinned'>()
const contextViewport = ref<Record<string, string>>()

function enterContextDetails(event: PointerEvent) {
  if (event.pointerType === 'mouse' && !contextDetailsMode.value) contextDetailsMode.value = 'hover'
}

function leaveContextDetails() {
  if (contextDetailsMode.value === 'hover') contextDetailsMode.value = undefined
}

function focusContextDetails(event: FocusEvent) {
  if ((event.currentTarget as HTMLElement).matches(':focus-visible')) contextDetailsMode.value = 'focus'
}

function toggleContextDetails() {
  contextDetailsMode.value = contextDetailsMode.value === 'pinned' ? undefined : 'pinned'
}

watch(() => Boolean(contextDetailsMode.value), (open, _, onCleanup) => {
  if (!open) return
  const viewport = window.visualViewport
  const trackViewport = () => {
    const anchor = contextControl.value?.getBoundingClientRect()
    if (!anchor) return
    const start = viewport?.offsetLeft ?? 0
    const width = viewport?.width ?? document.documentElement.clientWidth
    const center = anchor.left + anchor.width / 2
    contextViewport.value = {
      '--context-space-left': `${center - start}px`,
      '--context-space-right': `${start + width - center}px`,
      '--context-viewport-width': `${width}px`,
    }
  }
  const dismissOutside = (event: PointerEvent) => {
    if (!contextControl.value?.contains(event.target as Node)) contextDetailsMode.value = undefined
  }
  const dismissOnEscape = (event: KeyboardEvent) => {
    if (event.key !== 'Escape') return
    event.preventDefault()
    event.stopPropagation()
    contextDetailsMode.value = undefined
  }
  trackViewport()
  window.addEventListener('resize', trackViewport)
  viewport?.addEventListener('resize', trackViewport)
  viewport?.addEventListener('scroll', trackViewport)
  window.addEventListener('pointerdown', dismissOutside, true)
  window.addEventListener('keydown', dismissOnEscape, true)
  onCleanup(() => {
    window.removeEventListener('resize', trackViewport)
    viewport?.removeEventListener('resize', trackViewport)
    viewport?.removeEventListener('scroll', trackViewport)
    window.removeEventListener('pointerdown', dismissOutside, true)
    window.removeEventListener('keydown', dismissOnEscape, true)
  })
})
const latestTurnCache = computed(() => turns.value[turns.value.length - 1]?.usage?.cache_stats)
const conversationCache = computed(() => {
  for (let i = turns.value.length - 1; i >= 0; i--) {
    const stats = turns.value[i].conversation_cache
    if (stats) return stats
  }
  return undefined
})

const turnCacheRate = computed(() => cacheRate(latestTurnCache.value))
const totalCacheRate = computed(() => cacheRate(conversationCache.value))

function cacheRate(stats?: AICacheStats) {
  if (!stats?.reported_requests || !(Number(stats.input_tokens) > 0)) return ''
  const percent = 100 * Number(stats.read_tokens) / Number(stats.input_tokens)
  const label = percent > 0 && percent < 0.1
    ? '<0.1%'
    : `${percent.toLocaleString(locale.value, { maximumFractionDigits: 1 })}%`
  return stats.legacy_unknown || stats.reported_requests < stats.requests
    ? tr('ai.aiChatView.jinYiShangBaoRequest', { label })
    : label
}
const menuConversation = ref('')
const mutating = ref(false)
const search = ref('')
const showArchived = ref(false)
const { vReveal, fadeOut, cancelFade } = useReveal()
const conversationView = ref(0)
const loading = ref(false)
const modelsLoading = ref(false)
// The thread is readable while input and execution metadata are still loading.
const threadLoaded = ref(false)
const chatReady = computed(() => !props.embedded && (!loading.value || threadLoaded.value))
const modelsFailed = ref(false)
const historyLoading = ref(false)
const historyFailed = ref(false)
const historyAppendFailed = ref(false)
const nextHistoryCursor = ref('')
const historyList = ref<HTMLElement>()
const conversationFailed = ref(false)
const sending = ref(false)
const stopping = ref(false)
const errorNotice = ref<string | { key: MessageKey; status?: number }>('')
const error = computed({
  get: () => typeof errorNotice.value === 'string' ? errorNotice.value : tr(errorNotice.value.key, { status: errorNotice.value.status }),
  set: (text: string) => { errorNotice.value = text },
})
const inputMode = ref<RunningInputMode>('steer')
const inputPreferences = ref<AIAccountPreferences>({ running_input_mode: 'steer', version: '0' })
const inputPreferencesReady = ref(false)
const inputPreferenceSaving = ref(false)
const userMessages = ref<AIUserMessage[]>([])
const inputSubmitting = ref(false)
const inputUncertain = ref(false)
const canFoldDecisionInput = computed(() => !!currentDecision.value && !inputUncertain.value && !hasMessageDraft.value)
const decisionInputFolded = computed(() => canFoldDecisionInput.value && !expandComposer.value)
const inputError = ref('')
let inputReadFailed = false
let snapshotReadFailed = false

function retryableRead(cause: unknown) {
  if (!isAxiosError(cause)) return false
  const status = cause.response?.status
  return !status || status >= 500 || status === 408 || status === 429
}

const cancellingInput = ref('')
let inputModeChosen = false
let pendingInputAttempt: { conversationID: string; data: AIRunningInput; attachments: readonly WorkspaceAttachment[] } | undefined
let inputPoll: ReturnType<typeof setTimeout> | undefined
let inputRequest = 0
let inputController = new AbortController()
let preferenceRequest = 0
let preferenceController = new AbortController()
const scrollPane = ref<HTMLElement>()
const { scrollToEnd, showJump, jumpToEnd } = useChatScroll(scrollPane, chatThread)
const composerArea = ref<HTMLElement>()
const composerBox = ref<HTMLElement>()
let turnObserver: AbortController | undefined
let stream: AbortController | undefined
const stopObservation = Symbol('stop observation')
let poll: ReturnType<typeof setTimeout> | undefined
let pollRequest = 0
let titlePoll: ReturnType<typeof setTimeout> | undefined
let historySearchTimer: ReturnType<typeof setTimeout> | undefined
let historyExtended = false
let historyAppending = false
let historyRequest = 0
let disposed = false
let selection = 0
const newChatLabel = computed(() => tr('ai.aiChatView.xinLiaoTian'))
const searchUntitledLabel = computed(() => search.value.trim() ? newChatLabel.value : undefined)

function historyTitle(item: AIConversation) {
  return item.title_generated === false ? newChatLabel.value : item.title
}

const filtered = computed(() =>
  conversations.value.filter((item) =>
    historyTitle(item).toLowerCase().includes(search.value.trim().toLowerCase()),
  ),
)

function measureTitleScroll(event: Event) {
  const row = event.currentTarget as HTMLElement
  const title = row.querySelector<HTMLElement>('.history-title')!
  const text = title.firstElementChild as HTMLElement
  const menu = row.querySelector<HTMLElement>('.history-more')!
  const distance = Math.max(0, text.getBoundingClientRect().width - title.clientWidth + menu.offsetWidth + 8)
  const speed = 24
  const brakingTime = 0.5
  // Constant deceleration covers half the distance of cruising for the same time.
  const cruise = Math.max(0, distance - speed * brakingTime / 2)
  row.style.setProperty('--history-cruise-offset', `${-cruise}px`)
  row.style.setProperty('--history-cruise-time', `${cruise / speed}s`)
}

const active = computed(
  () => sending.value || turns.value.some((turn) => turn.status === 'running'),
)
const backgroundPending = computed(
  () => turns.value[turns.value.length - 1]?.background_pending === true,
)
const runningTurn = computed(() => [...turns.value].reverse().find(turn => turn.status === 'running'))
const observedTurn = computed(() => runningTurn.value ?? (compacting.value ? latestTurn.value : undefined))
const missingQueuedTurn = computed(() => userMessages.value.some(message =>
  message.mode === 'queue' && message.status === 'included' &&
  message.applied_turn_id && !turns.value.some(turn => turn.id === message.applied_turn_id),
))
const visibleInputs = computed(() => userMessages.value.filter(message => {
  if (message.status === 'cancelled') return showArchived.value || current.value?.archived
  if (message.status !== 'included') return true
  if (message.mode === 'queue') return !turns.value.some(turn => turn.id === message.applied_turn_id)
  return !turns.value.some(turn => turn.segments?.some(segment => segment.message_id === message.id))
}))
// Use the final scrollport as soon as the thread is visible, even while mode and inputs load.
const showComposerOverlap = computed(() => chatReady.value && !conversationFailed.value &&
  turns.value.length > 0 && !showArchived.value && !current.value?.archived && !decisionInputFolded.value &&
  !visibleInputs.value.length && !currentDecision.value &&
  !error.value && !inputError.value && !executionError.value && !decisionOutcomeUnknown.value && !modelsFailed.value)
const sendLabel = computed(() => inputUncertain.value ? tr('ai.aiChatView.heShiFaSongResult')
  : active.value ? (inputMode.value === 'steer' ? tr('ai.aiChatView.faSongYinDao') : tr('ai.aiChatView.jiaRuDuiLie')) : tr('ai.aiChatView.faSongXiaoXi'))
const hasPendingInput = computed(() => userMessages.value.some(message => message.status === 'pending'))
const compactCommandBusy = computed(() => active.value || stopping.value || inputSubmitting.value ||
  inputUncertain.value || hasPendingInput.value || missingQueuedTurn.value)
const stopAvailable = computed(() => active.value || backgroundPending.value || hasPendingInput.value || missingQueuedTurn.value)
const stopLabel = computed(() => hasPendingInput.value ? tr('ai.aiChatView.tingZhiHuiFuYuPendingXiaoXi')
  : active.value || missingQueuedTurn.value ? tr('ai.aiChatView.tingZhiHuiFu') : tr('ai.aiChatView.tingZhiHouTaiRenWu'))
const showStop = computed(() => stopAvailable.value && !hasMessageDraft.value && !inputUncertain.value)
const composerActionLabel = computed(() => showStop.value ? stopLabel.value : sendLabel.value)
const currentSetting = computed(() => ({ reasoning: reasoning.value, thinking_budget: thinkingBudget.value }))
const reasoningIssue = computed(() => settingIssue(activeModel.value, currentSetting.value))
const composerActionDisabled = computed(() => {
  if (compacting.value || submittingCompaction.value || commandDraftDisabled.value) return true
  if (showStop.value) return stopping.value || !current.value
  if (!inputUncertain.value && (!active.value || inputMode.value === 'queue') &&
    (modeChanging.value || modeUnknown.value)) return true
  return (!hasMessageDraft.value && !inputUncertain.value) ||
    (!!props.workspaceContextError && !inputUncertain.value) ||
    stopping.value ||
    inputSubmitting.value ||
    (!active.value && (hasPendingInput.value || missingQueuedTurn.value) && !inputUncertain.value) ||
    (active.value && !runningTurn.value && !inputUncertain.value) ||
    !activeModel.value ||
    modelsFailed.value ||
    conversationFailed.value ||
    loading.value
})
const canEditContext = computed(() => !loading.value && !conversationFailed.value &&
  !showArchived.value && !current.value?.archived && !stopping.value &&
  !(historyOverlay.value && historyOpen.value) &&
  !inputSubmitting.value && !inputUncertain.value && (!sending.value || !!runningTurn.value))
const canAddFiles = computed(() => consoleRuntime.showAIImageAttachments && !active.value && canEditContext.value && !!activeModel.value)
const privateInputs = ref<InstanceType<typeof AIPrivateInputs>>()
const supportsPrivateInputs = computed(() => consoleRuntime.showAIModeControls && !diagnostic.value &&
  (!current.value || current.value.tool_version === 12))
const canAddPrivate = computed(() => supportsPrivateInputs.value && canEditContext.value &&
  !active.value && !!activeModel.value && !modeChanging.value && !modeUnknown.value)
const canOpenAttachments = computed(() => canAddPrivate.value || canAddFiles.value || (!!props.workspaceContextOptions && canEditContext.value))

function snapshotMessage() {
  try {
    if (props.workspaceContextError) throw new Error(props.workspaceContextError)
    const attachments = workspaceAttachments.value
    return { content: input.value, attachments, references: snapshotWorkspaceReferences(input.value, attachments) }
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : tr('ai.aiChatView.xiaoXiContentChaoChuXianZhi')
    return undefined
  }
}

defineExpose({ currentConversationId, refreshConversation })

function setSetting(value: ReasoningSetting) {
  reasoning.value = value.reasoning
  thinkingBudget.value = value.thinking_budget
}

function chooseSetting(value: ReasoningSetting) {
  setSetting(value)
  rememberReasoningSetting(user.value?.id, activeModel.value, value)
}

function resetInputObservation() {
  inputReadFailed = false
  snapshotReadFailed = false
  clearTimeout(inputPoll)
  inputRequest++
  inputController.abort()
  inputController = new AbortController()
  userMessages.value = []
  pendingInputAttempt = undefined
  inputUncertain.value = false
  inputSubmitting.value = false
  cancellingInput.value = ''
  inputError.value = ''
}

function mergeUserMessage(message: AIUserMessage) {
  const previous = userMessages.value.find(item => item.id === message.id)
  if (previous) {
    if (previous.status !== 'pending' && message.status === 'pending') return
    Object.assign(previous, message)
  } else {
    userMessages.value.push(message)
  }
}

function scheduleInputs() {
  clearTimeout(inputPoll)
  if (disposed || !current.value || conversationFailed.value) return
  if (active.value || missingQueuedTurn.value || userMessages.value.some(message => message.status === 'pending'))
    inputPoll = setTimeout(refreshInputs, 1500)
}

async function refreshInputs() {
  clearTimeout(inputPoll)
  const id = current.value?.id
  if (!id || disposed || conversationFailed.value) return
  const request = ++inputRequest
  const selected = selection
  try {
    const messages = await aiApi.inputs(id, inputController.signal)
    if (disposed || selected !== selection || request !== inputRequest) return
    inputReadFailed = false
    if (inputError.value === tr('ai.aiChatView.yunXingZhongXiaoXiStatusSessionHeShi')) inputError.value = ''
    for (const message of messages) mergeUserMessage(message)
    if (missingQueuedTurn.value && !sending.value && !poll) schedulePoll()
    scheduleInputs()
  } catch (cause) {
    if (disposed || selected !== selection || request !== inputRequest || isCancel(cause)) return
    if (clearUnreadableConversation(cause, id, 'conversation')) return
    const retry = retryableRead(cause)
    if ((!retry || inputReadFailed) && !inputError.value)
      inputError.value = tr('ai.aiChatView.yunXingZhongXiaoXiStatusSessionHeShi')
    if (retry) {
      inputReadFailed = true
      inputPoll = setTimeout(refreshInputs, 1500)
    }
  }
}

async function loadInputPreferences() {
  const actor = user.value?.id
  if (!actor || actor === '0') return
  const request = ++preferenceRequest
  try {
    const value = await aiPreferencesApi.get(preferenceController.signal)
    if (disposed || actor !== user.value?.id || request !== preferenceRequest) return
    inputPreferences.value = value
    inputPreferencesReady.value = true
    if (!inputModeChosen && !inputSubmitting.value && !inputUncertain.value) inputMode.value = value.running_input_mode
  } catch (cause) {
    if (!disposed && actor === user.value?.id && request === preferenceRequest && !isCancel(cause))
      inputError.value = tr('ai.aiChatView.defaultFaSongFangShiReadYongYinDao')
  }
}

function chooseInputMode(mode: RunningInputMode) {
  inputMode.value = mode
  inputModeChosen = true
}

async function saveInputDefault() {
  if (inputPreferenceSaving.value || !inputPreferencesReady.value) return
  const actor = user.value?.id
  const request = ++preferenceRequest
  const value = { running_input_mode: inputMode.value, version: inputPreferences.value.version }
  inputPreferenceSaving.value = true
  try {
    const saved = await aiPreferencesApi.update(value, preferenceController.signal)
    if (disposed || actor !== user.value?.id || request !== preferenceRequest) return
    inputPreferences.value = saved
    inputModeChosen = false
    inputError.value = ''
  } catch (cause) {
    if (disposed || actor !== user.value?.id || request !== preferenceRequest || isCancel(cause)) return
    void alertDialog(formError(cause), tr('ai.aiChatView.saveFaSongFangShiFailed'))
    if ((cause as { response?: { status?: number } }).response?.status === 409) await loadInputPreferences()
  } finally {
    if (actor === user.value?.id) inputPreferenceSaving.value = false
  }
}

async function sendRunningInput() {
  if (!current.value || inputSubmitting.value || stopping.value || conversationFailed.value || loading.value) return
  if (pendingFiles.value.length) {
    void alertDialog(tr('ai.library.running'), tr('ai.library.title'))
    return
  }
  if (!pendingInputAttempt) {
    if (!runningTurn.value || !hasMessageDraft.value) return
    if (inputMode.value === 'queue' && (modeChanging.value || modeUnknown.value)) return
    const draft = snapshotMessage()
    if (!draft) return
    pendingInputAttempt = {
      conversationID: current.value.id,
      attachments: draft.attachments,
      data: {
        request_id: crypto.randomUUID(), target_turn_id: runningTurn.value.id, mode: inputMode.value,
        content: draft.content, references: draft.references.length ? draft.references : undefined,
        expected_mode_version: inputMode.value === 'queue' && needsMode.value ? modeVersion.value : undefined,
      },
    }
  }
  const attempt = pendingInputAttempt
  const selected = selection
  inputSubmitting.value = true
  inputError.value = ''
  try {
    const message = await aiApi.sendInput(attempt.conversationID, attempt.data, inputController.signal)
    if (disposed || selected !== selection || current.value?.id !== attempt.conversationID) return
    mergeUserMessage(message)
    emit('workspaceContextSent', attempt.attachments.map(item => item.id))
    input.value = ''
    pendingInputAttempt = undefined
    inputUncertain.value = false
    inputMode.value = inputPreferences.value.running_input_mode
    inputModeChosen = false
    await refreshInputs()
  } catch (cause) {
    if (disposed || selected !== selection || isCancel(cause)) return
    const response = (cause as { response?: { status?: number; data?: { code?: string } } }).response
    if (clearUnreadableConversation(cause, attempt.conversationID, 'action')) return
    if (!response || response.data?.code === 'input_outcome_unknown' || response.status === 503) {
      inputUncertain.value = true
      inputError.value = tr('ai.aiChatView.xiaoXiJieShouQingKuangYuanXiaoXi')
    } else {
      pendingInputAttempt = undefined
      inputUncertain.value = false
      inputError.value = response.data?.code === 'input_target_finished'
        ? tr('ai.aiChatView.benLunYiJieShuXiaoXiFaSong')
        : formError(cause, tr('ai.aiChatView.xiaoXiWeiFaSong'))
      if (response.data?.code === 'execution_mode_changed') await refreshExecution()
      if (response.data?.code === 'input_target_finished' && !sending.value) {
        const result = await aiApi.turns(attempt.conversationID)
        if (!disposed && selected === selection) replaceTurns(result)
      }
    }
  } finally {
    if (selected === selection) {
      inputSubmitting.value = false
      scheduleInputs()
    }
  }
}

async function cancelRunningInput(message: AIUserMessage) {
  if (!current.value || cancellingInput.value) return
  const id = current.value.id
  const selected = selection
  cancellingInput.value = message.id
  try {
    await aiApi.cancelInput(id, message.id)
    if (selected !== selection || disposed) return
    mergeUserMessage({ ...message, status: 'cancelled' })
    inputError.value = ''
    await refreshInputs()
  } catch (cause) {
    if (selected !== selection || disposed) return
    if (!clearUnreadableConversation(cause, id, 'action')) {
      inputError.value = formError(cause, tr('ai.aiChatView.cancelXiaoXiWeiWanChengHeShiStatus'))
      await refreshInputs()
    }
  } finally {
    if (selected === selection) cancellingInput.value = ''
  }
}

function chooseModel(model: AIModel) {
  if (active.value || inputSubmitting.value || hasPendingInput.value || missingQueuedTurn.value || model.id === selectedModel.value) return
  const setting = current.value
    ? switchSetting(activeModel.value, model, currentSetting.value).setting
    : restoreReasoningSetting(user.value?.id, model)
  selectedModel.value = model.id
  setSetting(setting)
}

async function loadModels() {
  const actor = user.value?.id
  modelsLoading.value = true
  modelsFailed.value = false
  try {
    const available = await aiApi.models()
    if (disposed || actor !== user.value?.id) return
    models.value = available
    if (!current.value && !selectedModel.value) {
      selectedModel.value = available[0]?.id ?? ''
      setSetting(restoreReasoningSetting(actor, available[0]))
    }
  } catch {
    if (!disposed && actor === user.value?.id) modelsFailed.value = true
  } finally {
    if (!disposed && actor === user.value?.id) modelsLoading.value = false
  }
}

async function load() {
  const modelsReady = loadModels()
  void loadHistory()
  await Promise.all([modelsReady, selectRequestedConversation(modelsReady)])
}

interface PendingChat {
  route: RouteLocationNormalized
  request: AbortController
  item?: AIConversation
  turns?: AITurn[]
  error?: unknown
}
let pendingChat: PendingChat | undefined

async function selectRequestedConversation(modelsReady?: Promise<void>, prepared?: PendingChat) {
  if (props.embedded || !route) return
  const id = routeConversationID.value
  resetConversation()
  const requestedSelection = selection
  const actor = user.value?.id
  const isCurrent = () => !disposed && requestedSelection === selection && actor === user.value?.id
  if (!id) {
    const event = route.query.alert_event
    if (typeof event !== 'string' || !/^[1-9]\d{0,18}$/.test(event)) return
    if (showArchived.value) void loadArchiveHistory(false)
    alertEventID.value = event
    loading.value = true
    await modelsReady
    if (!isCurrent()) return
    loading.value = false
    if (modelsFailed.value) return
    input.value = diagnosticPrompt(event, Intl.DateTimeFormat().resolvedOptions().timeZone)
    await send()
    return
  }
  loading.value = true
  try {
    if (prepared && !prepared.item) throw prepared.error
    const item = prepared?.item ?? await aiApi.conversation(id)
    if (!isCurrent()) return
    if (Boolean(item.archived) !== showArchived.value) {
      void loadArchiveHistory(Boolean(item.archived))
    }
    await select(item, prepared)
  } catch {
    if (isCurrent()) {
      conversationFailed.value = true
      error.value = tr('ai.aiChatView.sessionBuCunZaiHuoCurrentQuanChaKan')
    }
  } finally {
    if (isCurrent()) loading.value = false
  }
}

function invalidateHistory() {
  historyRequest++
  historyLoading.value = false
  historyAppending = false
}

async function refreshConversations(append = false) {
  if (historySearchTimer !== undefined || historyAppending) return
  if (append ? historyLoading.value || !nextHistoryCursor.value : historyAppendFailed.value) return
  const request = ++historyRequest
  const actor = user.value?.id
  const isCurrent = () => !disposed && request === historyRequest && actor === user.value?.id
  historyLoading.value = true
  historyAppending = append
  try {
    const cursor = append ? nextHistoryCursor.value : undefined
    const page = await aiApi.conversations(showArchived.value, cursor, search.value.trim() || undefined, searchUntitledLabel.value)
    if (!isCurrent()) return
    if (append || !historyExtended) nextHistoryCursor.value = page.next_cursor ?? ''
    if (append || historyExtended) {
      const first = append ? conversations.value : page.items
      const second = append ? page.items : conversations.value
      const ids = new Set(first.map(item => item.id))
      conversations.value = [...first, ...second.filter(item => !ids.has(item.id))]
    } else {
      conversations.value = page.items
    }
    if (append) historyExtended = true
    historyFailed.value = false
    historyAppendFailed.value = false
    const updated = page.items.find(item => item.id === current.value?.id)
    if (updated && current.value) {
      current.value.title = updated.title
      current.value.title_generated = updated.title_generated
    }
  } catch (cause) {
    if (isCurrent()) {
      historyFailed.value = true
      historyAppendFailed.value = append
    }
    throw cause
  } finally {
    if (isCurrent()) {
      historyLoading.value = false
      historyAppending = false
    }
  }
}

async function loadHistory(append = false) {
  try {
    await refreshConversations(append)
    scheduleTitles()
    return true
  } catch {
    return false
  }
}

function loadHistoryNearEnd() {
  const list = historyList.value
  if (!list || !list.clientHeight || !historyVisible.value || historyLoading.value || historyFailed.value || !nextHistoryCursor.value) return
  if (list.scrollHeight - list.scrollTop - list.clientHeight <= 96) {
    void loadHistory(true)
  }
}

watch([historyVisible, nextHistoryCursor, historyLoading], loadHistoryNearEnd, { flush: 'post' })

function resetHistory() {
  clearTimeout(historySearchTimer)
  historySearchTimer = undefined
  clearTimeout(titlePoll)
  invalidateHistory()
  conversations.value = []
  nextHistoryCursor.value = ''
  historyExtended = false
  historyFailed.value = false
  historyAppendFailed.value = false
}

function loadArchiveHistory(archived: boolean) {
  showArchived.value = archived
  search.value = ''
  resetHistory()
  return loadHistory()
}

watch([search, searchUntitledLabel], () => {
  resetHistory()
  historyLoading.value = true
  historySearchTimer = setTimeout(() => {
    historySearchTimer = undefined
    historyLoading.value = false
    void loadHistory()
  }, 200)
}, { flush: 'sync' })

function clearUnreadableConversation(cause: unknown, id: string, scope: 'conversation' | 'action') {
  const response = (cause as { response?: { status?: number; data?: { code?: string } } })?.response
  const status = cause instanceof AIStreamError ? cause.status : response?.status
  const code = cause instanceof AIStreamError ? cause.code : response?.data?.code
  const denied = status === 401 || scope === 'conversation' && status === 403 && ['context_revoked', 'access_denied'].includes(code ?? '')
  const missing = scope === 'conversation' && status === 404 && code === 'not_found'
  if ((!denied && !missing) || current.value?.id !== id) return false
  selection++
  invalidateHistory()
  pollRequest++
  clearTimeout(poll)
  clearTimeout(titlePoll)
  clearTimeout(executionPoll)
  closeTurnObserver()
  stream?.abort()
  closeExecutionObserver()
  resetCommand()
  resetInputObservation()
  turns.value = []
  operations.value = []
  current.value.title = tr('ai.aiChatView.sessionUnavailable')
  for (const item of conversations.value) {
    if (item.id === id) {
      item.title = current.value.title
      item.title_generated = true
    }
  }
  conversationFailed.value = true
  loading.value = false
  return true
}

async function toggleArchive() {
  if (active.value || inputSubmitting.value || inputUncertain.value || mutating.value || loading.value) return
  const history = loadArchiveHistory(!showArchived.value)
  await Promise.all([history, newConversation()])
}

async function startConversation() {
  if (showArchived.value) await toggleArchive()
  else await newConversation()
}

async function openConversation(item: AIConversation) {
  if (sending.value || inputSubmitting.value || inputUncertain.value) return
  if (!props.embedded && router && (pendingChat || routeConversationID.value !== item.id)) {
    await router.push({ name: 'ai-chat', params: { conversationId: item.id } })
  } else {
    await select(item)
  }
}

async function select(item: AIConversation, prepared?: PendingChat) {
  if (sending.value || inputSubmitting.value || inputUncertain.value) return
  const request = ++selection
  clearTimeout(poll)
  closeTurnObserver()
  closeExecutionObserver()
  resetCommand()
  resetInputObservation()
  current.value = item
  historyOpen.value = false
  operations.value = []
  executionMode.value = 'request'
  modeVersion.value = undefined
  modeReadFailed.value = false
  selectedModel.value = item.model_id
  input.value = ''
  libraryDraft.reset()
  inputMode.value = inputPreferences.value.running_input_mode
  inputModeChosen = false
  reasoning.value = item.reasoning ?? ''
  thinkingBudget.value = item.thinking_budget ?? 0
  error.value = ''
  conversationFailed.value = false
  turns.value = []
  threadLoaded.value = false
  loading.value = true
  try {
    if (prepared && !prepared.turns) throw prepared.error
    const result = prepared?.turns ?? await aiApi.turns(item.id)
    if (request !== selection || disposed) return
    replaceTurns(result)
    threadLoaded.value = true
    // Position long histories before the first frame, without waiting for secondary requests.
    if (!props.embedded) void scrollToEnd()
    if (compacting.value || runningTurn.value?.sequence !== undefined) schedulePoll()
    observeExecution()
    await Promise.all([refreshInputs(), refreshExecution()])
    if (request !== selection || conversationFailed.value || disposed) return
    reasoning.value = item.reasoning ?? ''
    thinkingBudget.value = item.thinking_budget ?? 0
    await scrollToEnd(Boolean(props.embedded))
    if (request === selection) revealLibraryTurn()
    schedulePoll()
  } catch (cause) {
    if (request === selection && !disposed) {
      clearUnreadableConversation(cause, item.id, 'conversation')
      conversationFailed.value = true
    }
  } finally {
    if (request === selection) loading.value = false
  }
}

function scheduleTitles(attempt = 0) {
  clearTimeout(titlePoll)
  if (
    disposed ||
    showArchived.value ||
    attempt >= 16 ||
    !conversations.value.some((item) => !item.title_generated)
  )
    return
  titlePoll = setTimeout(async () => {
    try {
      await refreshConversations()
      if (disposed) return
      scheduleTitles(attempt + 1)
    } catch {
      /* Title refresh never changes the chat result. */
    }
  }, 2000)
}

async function newConversation(replace = false) {
  if (active.value || inputSubmitting.value || inputUncertain.value) return
  if (!props.embedded && router && (pendingChat || routeConversationID.value || route?.query.alert_event)) {
    const location = { name: 'ai-chat', params: { conversationId: 'new' } }
    await (replace ? router.replace(location) : router.push(location))
  } else {
    resetConversation()
  }
}

function resetConversation() {
  loading.value = false
  threadLoaded.value = false
  historyOpen.value = false
  selection++
  clearTimeout(poll)
  closeTurnObserver()
  closeExecutionObserver()
  resetCommand()
  resetInputObservation()
  current.value = undefined
  alertEventID.value = ''
  clearTimeout(executionPoll)
  operations.value = []
  executionMode.value = 'request'
  modeVersion.value = undefined
  modeReadFailed.value = false
  turns.value = []
  input.value = ''
  libraryDraft.reset()
  error.value = ''
  conversationFailed.value = false
  inputMode.value = inputPreferences.value.running_input_mode
  inputModeChosen = false
  if (!models.value.some((model) => model.id === selectedModel.value))
    selectedModel.value = models.value[0]?.id ?? ''
  setSetting(restoreReasoningSetting(user.value?.id, activeModel.value))
}

function newestContextReport(turn: AITurn, current?: AIContextReport, incoming?: AIContextReport) {
  if (!validContextReport(current, turn)) return validContextReport(incoming, turn) ? incoming : undefined
  if (validContextReport(incoming, turn) && incoming.model_version === current.model_version &&
    incoming.model_id === current.model_id && incoming.request_index > current.request_index) return incoming
  return current
}

function retainTurnContext(snapshot: AITurn, previous?: AITurn) {
  if (previous?.id !== snapshot.id) return
  if (previous.manual_compaction_activity && snapshot.manual_compaction_activity?.duration_ms === undefined)
    snapshot.manual_compaction_activity = previous.manual_compaction_activity
  mergeReading(snapshot, previous.usage?.context_reading)
  const report = newestContextReport(snapshot, previous.usage?.context_report, snapshot.usage?.context_report)
  if (report) snapshot.usage.context_report = report
  if (!snapshot.manual_compaction && previous.manual_compaction) snapshot.manual_compaction = previous.manual_compaction
}

function replaceTurns(snapshot: AITurn[]) {
  snapshotReadFailed = false
  const oldTail = latestTurn.value
  const previous = new Map(turns.value.map(turn => [turn.id, turn]))
  for (const turn of snapshot) retainTurnContext(turn, previous.get(turn.id))
  turns.value = snapshot
  if (error.value === tr('ai.aiChatView.cannotRefreshYunXingStatusQingAgainOpenSession')) error.value = ''
  updateCompactionFeedback(oldTail, latestTurn.value)
}

// A concurrent GET can replace the row while its SSE stream is still open.
function displayedTurnForEvent(id: string, event: AIEvent) {
  if ((event.turn_id && event.turn_id !== id) || (event.turn && event.turn.id !== id)) return
  const tail = turns.value[turns.value.length - 1]
  const turn = tail?.id === id ? tail : turns.value.find(item => item.id === id)
  if (!turn || (turn.status !== 'running' && event.type !== 'done')) return
  if (event.sequence !== undefined) {
    if (turn.sequence !== undefined && event.sequence <= turn.sequence) return
    turn.sequence = event.sequence
  }
  return turn
}

function applyDisplayEvent(running: AITurn, event: AIEvent) {
  if (event.context_reading || event.type === 'context_usage' || event.type === 'cache_usage') {
    if (event.turn_id && event.turn_id !== running.id) return
    mergeReading(running, event.context_reading ?? event.cache_usage?.context_reading)
    if (event.type === 'context_usage') return
  }
  if (event.type === 'cache_usage' && event.cache_usage) {
    if (event.cache_usage.context_report && (!event.turn_id || event.turn_id === running.id)) {
      const report = newestContextReport(running, running.usage.context_report, event.cache_usage.context_report)
      if (report) running.usage.context_report = report
    }
    if (event.cache_usage.turn.requests < (running.usage.cache_stats?.requests ?? 0)) return
    running.usage.cache_stats = event.cache_usage.turn
    running.conversation_cache = event.cache_usage.conversation
    return
  }
  if (isPublicSummaryState(event.summary_state)) running.summary_state = event.summary_state
  if (event.phase) {
    if (running.phase === 'reasoning' && running.phase !== event.phase && running.segments)
      finishLiveReasoning(running.segments)
    running.phase = event.phase
  }
  if (event.type === 'thinking') {
    if (running.status === 'running' && running.phase === 'reasoning' && event.text)
      running.public_thinking = (running.public_thinking ?? '') + event.text
    return
  }
  if (running.public_thinking && !(event.type === 'phase' && event.phase === 'reasoning'))
    delete running.public_thinking
  if (event.type === 'thinking_done' && running.phase === 'reasoning') {
    running.phase = 'waiting'
  } else if (event.type === 'summary_done') {
    const part = running.segments?.slice().reverse().find(segment => segment.summary_state)
    if (part) {
      part.summary_state = 'done'
      finishLiveReasoning([part])
    }
  } else if (event.type === 'web_sources' && event.web_sources?.length) {
    running.segments ??= []
    running.segments.push({ type: 'web_sources', web_sources: event.web_sources })
  } else if (event.type === 'compacting') {
    running.compacting = true
  } else if (event.type === 'compacted') {
    running.compacting = false
    running.segments ??= []
    running.segments.push({ type: 'compacted' })
  } else if (event.text && (event.type === 'text' || event.type === 'reasoning')) {
    if (event.type === 'reasoning' && !isPublicSummaryState(event.summary_state)) return
    if (event.type === 'text') running.output += event.text
    else running.reasoning_summary += event.text
    running.segments ??= []
    const last = running.segments[running.segments.length - 1]
    if (last?.type === event.type && !last.duration_ms && last.summary_state !== 'done') {
      last.text = (last.text ?? '') + event.text
      last.summary_state = event.summary_state
    } else {
      finishLiveReasoning(running.segments)
      running.segments.push({
        type: event.type,
        text: event.text,
        summary_state: event.summary_state,
        started_at_ms:
          event.type === 'reasoning' && event.summary_state !== 'done' ? Date.now() : undefined,
      })
    }
  }
}

function closeTurnObserver() {
  turnObserver?.abort()
  turnObserver = undefined
}

function discardLiveThinking(turn: AITurn) {
  const segments = turn.segments
  const last = segments?.[segments.length - 1]
  const liveSummary = last?.type === 'reasoning' &&
    (last.summary_state === 'streaming' || last.summary_state === 'done')
  const hadThinking = !!turn.public_thinking || liveSummary
  delete turn.public_thinking
  if (liveSummary) {
    last.summary_state = 'partial'
    turn.summary_state = 'partial'
  }
  return hadThinking
}

async function resumeTurn(id: string, turn: AITurn, after: number, canReconnect = true) {
  const controller = new AbortController()
  turnObserver = controller
  const selected = selection
  const actor = user.value?.id
  const currentObserver = () => !disposed && turnObserver === controller && actor === user.value?.id &&
    selected === selection && current.value?.id === id
  let retrySnapshot = false
  let reconnect = false
  let readingSnapshot = false
  try {
    await observeAITurn(id, turn.id, after, controller.signal, event => {
      if (!currentObserver()) return
      const visible = displayedTurnForEvent(turn.id, event)
      if (!visible) return
      turn = visible
      canReconnect = true
      applyDisplayEvent(turn, event)
      void scrollToEnd(false)
    })
    if (!currentObserver()) return
    readingSnapshot = true
    // Keep the published title in place while replacing this scroll position with the authorized snapshot.
    if (turn.status === 'running') delete turn.public_thinking
    const snapshot = await aiApi.turns(id, controller.signal)
    if (!currentObserver()) return
    replaceTurns(snapshot)
    void refreshInputs()
    void refreshExecution()
    void scrollToEnd(false)
  } catch (cause) {
    if (!currentObserver() || clearUnreadableConversation(cause, id, readingSnapshot ? 'conversation' : 'action')) return
    const hadThinking = turn.status === 'running' && discardLiveThinking(turn)
    reconnect = canReconnect && !readingSnapshot && !hadThinking && !(cause instanceof AIStreamError)
    retrySnapshot = !reconnect
  } finally {
    controller.abort()
    if (currentObserver()) {
      turnObserver = undefined
      if (reconnect) {
        poll = setTimeout(() => {
          poll = undefined
          const visible = observedTurn.value
          if (visible?.id === turn.id && !disposed && selected === selection && actor === user.value?.id &&
            !turnObserver && !sending.value && !stopping.value) {
            void resumeTurn(id, visible, compacting.value ? 0 : visible.sequence ?? after, false)
          }
        }, 400)
      } else {
        schedulePoll(retrySnapshot)
      }
    }
  }
}

function schedulePoll(retrySnapshot = false) {
  if (turnObserver) return
  clearTimeout(poll)
  poll = undefined
  pollRequest++
  if (disposed || !current.value || conversationFailed.value || sending.value || stopping.value) return
  const turn = observedTurn.value
  const after = compacting.value ? 0 : turn?.sequence
  if (!retrySnapshot && turn && after !== undefined) {
    void resumeTurn(current.value.id, turn, after)
    return
  }
  if (retrySnapshot || active.value || backgroundPending.value || missingQueuedTurn.value)
    poll = setTimeout(() => reloadTurns(), 2000)
}

async function reloadTurns() {
  const id = current.value?.id
  if (!id || disposed || sending.value || stopping.value || conversationFailed.value || turnObserver) return
  clearTimeout(poll)
  poll = undefined
  const refresh = ++pollRequest
  const selected = selection
  const actor = user.value?.id
  const isCurrent = () => !disposed && selected === selection && refresh === pollRequest &&
    actor === user.value?.id && current.value?.id === id && !sending.value && !stopping.value
  try {
    const result = await aiApi.turns(id)
    if (!isCurrent()) return
    const changedTurn = latestTurn.value?.id !== result[result.length - 1]?.id
    replaceTurns(result)
    if (changedTurn) {
      void refreshExecution()
      void refreshConversations().catch(() => {})
    }
    void refreshInputs()
    void scrollToEnd(false)
    schedulePoll()
  } catch (cause) {
    if (!isCurrent() || clearUnreadableConversation(cause, id, 'conversation')) return
    const retry = retryableRead(cause)
    if ((!retry || snapshotReadFailed) && !error.value)
      error.value = tr('ai.aiChatView.cannotRefreshYunXingStatusQingAgainOpenSession')
    if (retry) {
      snapshotReadFailed = true
      schedulePoll(true)
    }
  }
}

function refreshConversation() {
  if (!loading.value && !submittingCompaction.value) void reloadTurns()
}

function resetCommand() {
  submittingCompaction.value = false
  submittedCommandDraft = undefined
  commandNotice.value = ''
}

const compactionErrors: Record<string, MessageKey> = {
  compaction_interrupted: 'ai.command.compactionInterrupted',
  model_request_failed: 'ai.command.compactionModelFailed',
  model_response_incomplete: 'ai.command.compactionIncomplete',
  ai_limit_exceeded: 'ai.command.compactionLimit',
  configuration_changed: 'ai.command.compactionModelChanged',
  access_denied: 'ai.command.compactionDenied',
  model_proxy_failed: 'ai.command.compactionProxyFailed',
  invalid_arguments: 'ai.command.compactionInvalid',
}

function updateCompactionFeedback(previous?: AITurn, currentTurn?: AITurn) {
  const old = previous?.manual_compaction_status
  const state = currentTurn?.manual_compaction_status
  if (previous?.id === currentTurn?.id && old?.status === state?.status && old?.compacted === state?.compacted &&
    old?.error_code === state?.error_code && submittedCommandDraft === undefined) return
  if (old?.status === 'failed' && error.value === tr(compactionErrors[old.error_code ?? ''] ?? 'ai.command.failed'))
    error.value = ''
  if (state && error.value === tr('ai.command.compactionUnconfirmed')) error.value = ''
  commandNotice.value = ''
  if (state?.status === 'running') return
  if (state?.status === 'completed') {
    if (submittedCommandDraft && submittedCommandDraft.through === currentTurn?.id &&
      input.value === submittedCommandDraft.text) input.value = ''
    if (!state.compacted) commandNotice.value = tr('ai.command.nothingToCompact')
  } else if (state?.status === 'failed') {
    error.value = tr(compactionErrors[state.error_code ?? ''] ?? 'ai.command.failed')
  }
  submittedCommandDraft = undefined
}

async function compactConversation() {
  if (compacting.value || submittingCompaction.value || loading.value || conversationFailed.value || showArchived.value || current.value?.archived) return
  dismissedCommandInput.value = input.value
  error.value = ''
  if (compactCommandBusy.value) {
    error.value = tr('ai.command.busy')
    return
  }
  const conversation = current.value
  if (!conversation || !turns.value.length) {
    input.value = ''
    commandNotice.value = tr('ai.command.nothingToCompact')
    return
  }
  const { id } = conversation
  const request = selection
  const actor = user.value?.id
  const isCurrent = () => !disposed && request === selection && actor === user.value?.id && current.value?.id === id
  const draft = input.value
  let nothingToCompact = false
  submittingCompaction.value = true
  closeTurnObserver()
  clearTimeout(poll)
  pollRequest++
  try {
    const receipt = await aiApi.compact(id)
    if (!isCurrent()) return
    nothingToCompact = receipt.status === 'completed' && !receipt.compacted
    if (!nothingToCompact && receipt.through_turn_id)
      submittedCommandDraft = { through: receipt.through_turn_id, text: draft }
  } catch (cause) {
    if (!isCurrent() || clearUnreadableConversation(cause, id, 'action')) return
    const status = (cause as { response?: { status?: number } }).response?.status
    error.value = status && status >= 400 && status < 500
      ? formError(cause, tr('ai.command.failed'))
      : tr('ai.command.compactionUnconfirmed')
  } finally {
    if (isCurrent()) {
      await reloadTurns()
      if (isCurrent()) {
        submittingCompaction.value = false
        if (nothingToCompact) {
          if (input.value === draft) input.value = ''
          commandNotice.value = tr('ai.command.nothingToCompact')
        }
      }
    }
  }
}

async function createChat(actor: string | undefined, selected: number, selectedMode: ExecutionMode) {
  const diagnosticEvent = alertEventID.value
  if (diagnosticEvent && router) {
    // Consume before creation as well: an uncertain creation response must
    // not cause another automatic creation when this page is refreshed.
    await router.replace({ name: 'ai-chat', params: { conversationId: 'new' } })
  }
  const item = await aiApi.create(selectedModel.value, diagnosticEvent || undefined)
  if (disposed || actor !== user.value?.id || selected !== selection) return
  item.model_name =
    models.value.find((model) => model.id === item.model_id)?.name ?? 'AI'
  current.value = item
  conversations.value.unshift(item)
  if (!props.embedded && router) {
    alertEventID.value = ''
    await router.replace({ name: 'ai-chat', params: { conversationId: item.id } })
    if (disposed || actor !== user.value?.id || selected !== selection) return
  }
  if (needsMode.value) {
    let expectedVersion = '1'
    if (selectedMode !== 'request') {
      await aiApi.executionMode(item.id, selectedMode, selectedMode === 'full', expectedVersion)
      const state = await aiApi.execution(item.id)
      if (state.mode !== selectedMode || !state.mode_version)
        throw new ChatDisplayError('ai.aiChatView.shenPiFangShiYiBianAgainFaSong')
      expectedVersion = state.mode_version
    }
    modeVersion.value = expectedVersion
  }
  observeExecution()
  return item
}

async function privateConversation() {
  if (current.value) return current.value.id
  if (!canAddPrivate.value) return
  sending.value = true
  try {
    const item = await createChat(user.value?.id, selection, executionMode.value)
    return item?.id
  } finally {
    sending.value = false
  }
}

const attachedPrivate = ref<PrivateInput>()
watch(currentConversationId, () => { attachedPrivate.value = undefined })

function attachPrivate(item?: PrivateInput) {
  if (!item || canAddPrivate.value) attachedPrivate.value = item
}

async function send() {
  if (inputSubmitting.value || compacting.value || submittingCompaction.value || commandDraftDisabled.value) return
  const command = dismissedCommandInput.value !== input.value ? selectedMatch.value ?? exactCommand.value : exactCommand.value
  if (command) {
    await command.run()
    return
  }
  if (active.value || inputUncertain.value) {
    if (!modelsFailed.value && !showArchived.value && !current.value?.archived) await sendRunningInput()
    return
  }
  if (hasPendingInput.value || missingQueuedTurn.value) return
  if (modeChanging.value || modeUnknown.value) return
  if (
    !hasMessageDraft.value ||
    active.value ||
    stopping.value ||
    !activeModel.value ||
    modelsFailed.value ||
    conversationFailed.value ||
    showArchived.value ||
    current.value?.archived ||
    loading.value
  )
    return
  if (reasoningIssue.value) {
    void alertDialog(reasoningIssue.value, tr('ai.aiChatView.siKaoSettingsUnavailable'))
    return
  }
  const draft = input.value
  const privateItem = attachedPrivate.value
  const selectedMode = executionMode.value
  let expectedVersion = needsMode.value ? modeVersion.value : undefined
  const actor = user.value?.id
  const selected = selection
  const message = snapshotMessage()
  if (!message) return
  const attachments = [...pendingFiles.value]
  closeTurnObserver()
  clearTimeout(poll)
  pollRequest++
  sending.value = true
  error.value = ''
  const controller = new AbortController()
  stream = controller
  let started = false
  let retrySnapshot = false
  let running: AITurn | undefined
  try {
    if (attachments.some(item => !item.id)) {
      try {
        await libraryDraft.upload()
      } catch (cause) {
        if (!disposed && selected === selection && actor === user.value?.id && !isCancel(cause))
          void alertDialog(libraryError(cause), tr('ai.library.title'))
        return
      }
      if (disposed || actor !== user.value?.id || selected !== selection) return
    }
    if (!current.value) {
      await createChat(actor, selected, selectedMode)
      if (disposed || actor !== user.value?.id || selected !== selection || !current.value) return
      expectedVersion = needsMode.value ? modeVersion.value : undefined
    }
    const id = current.value.id
    if (privateItem) {
      const { id: ref, host_id, kind, purpose } = privateItem
      message.content += `\n[private_input_ref=${ref} host_id=${host_id} kind=${kind} input_purpose=${JSON.stringify(purpose)}]`
      attachedPrivate.value = undefined
    }
    input.value = ''
    libraryDraft.reset()
    await sendAIMessage(
      id,
      message.content,
      controller.signal,
      (event) => {
        if (controller.signal.aborted || disposed || actor !== user.value?.id || selected !== selection || current.value?.id !== id) return
        if (running) {
          if (event.type === 'start') return
          const visible = displayedTurnForEvent(running.id, event)
          if (!visible) return
          running = visible
          applyDisplayEvent(running, event)
        }
        if (event.type === 'approval' && event.approval) {
          const operation = event.approval
          const submission = decisionSubmissions.get(decisionKey(id, operation))
          if (!(operation.decision === 'pending' && submission?.status === 'sent')) {
            const index = operations.value.findIndex(item => item.id === operation.id)
            if (index < 0) operations.value.unshift(operation)
            else operations.value[index] = operation
          }
          clearTimeout(executionPoll)
          executionPoll = setTimeout(refreshExecution, 1500)
        } else if (event.type === 'start' && event.turn) {
          started = true
          emit('workspaceContextSent', message.attachments.map(item => item.id))
          turns.value.push(event.turn)
          running = turns.value[turns.value.length - 1]
          void refreshInputs()
        } else if (event.type === 'user_message' && event.message) {
          const message = event.message
          mergeUserMessage(message)
          if (running && message.mode === 'steer' && message.status === 'included') {
            running.user_messages ??= []
            const previous = running.user_messages.find(item => item.id === message.id)
            if (previous) Object.assign(previous, message)
            else running.user_messages.push(message)
            running.segments ??= []
            if (!running.segments.some(segment => segment.message_id === message.id)) {
              finishLiveReasoning(running.segments)
              running.segments.push({ type: 'user_message', message_id: message.id })
            }
          }
        } else if (event.type === 'tool' && event.tool && running) {
          running.tools ??= []
          const existing = running.tools.find(
            (tool) => tool.id === event.tool!.id,
          )
          if (existing) Object.assign(existing, event.tool)
          else {
            running.tools.push(event.tool)
            running.segments ??= []
            finishLiveReasoning(running.segments)
            running.segments.push({ type: 'tool', tool_id: event.tool.id })
          }
        } else if (event.type === 'done' && event.turn && running) {
          const index = turns.value.findIndex(turn => turn.id === running!.id)
          if (index >= 0) {
            retainTurnContext(event.turn, turns.value[index])
            turns.value[index] = event.turn
          }
        }
        void scrollToEnd(false)
      },
      {
        model_id: selectedModel.value,
        reasoning: reasoning.value,
        thinking_budget: thinkingBudget.value,
        images: [],
        library_ids: attachments.length ? attachments.map(file => file.id!) : undefined,
        references: message.references.length ? message.references : undefined,
        expected_mode_version: expectedVersion,
      },
    )
    if (disposed || actor !== user.value?.id || selected !== selection) return
    current.value.model_id = selectedModel.value
    current.value.model_name = activeModel.value?.name ?? 'AI'
    current.value.reasoning = reasoning.value
    current.value.thinking_budget = thinkingBudget.value
  } catch (cause) {
    if (controller.signal.reason === stopObservation || disposed || actor !== user.value?.id || selected !== selection) return
    if (running) discardLiveThinking(running)
    const response = isAxiosError(cause) ? cause.response : undefined
    const code = cause instanceof AIStreamError ? cause.reasonCode ?? cause.code : response?.data?.code
    const status = cause instanceof AIStreamError ? cause.status : response?.status
    // After start the server owns this turn. Recover it with GET, never resend the message.
    const interrupted = started && cause instanceof ChatDisplayError &&
      cause.key === 'ai.ai.connectionYiZhongDuanQingChaDongZhongShi'
    if (!interrupted)
      errorNotice.value = { key: cause instanceof ChatDisplayError ? cause.key : chatErrorKey(code, status), status }
    if (cause instanceof AIStreamError && current.value)
      clearUnreadableConversation(cause, current.value.id, 'action')
    if (!started && !conversationFailed.value) {
      input.value = draft
      attachedPrivate.value = privateItem
      pendingFiles.value = attachments.map(file => ({ ...file, preview: undefined }))
    }
    if (current.value && !conversationFailed.value) {
      const id = current.value.id
      try {
        const result = await aiApi.turns(id)
        if (current.value?.id === id && !conversationFailed.value) replaceTurns(result)
      } catch (cause) {
        if (!clearUnreadableConversation(cause, id, 'conversation') && interrupted &&
          selected === selection && current.value?.id === id && !disposed) {
          retrySnapshot = retryableRead(cause)
          snapshotReadFailed = retrySnapshot
          if (!retrySnapshot) error.value = tr('ai.aiChatView.cannotRefreshYunXingStatusQingAgainOpenSession')
        }
      }
    }
  } finally {
    sending.value = false
    stream = undefined
    if (!disposed) {
      if (!stopping.value) schedulePoll(retrySnapshot || controller.signal.reason === stopObservation)
      void refreshInputs()
      void refreshExecution()
      try {
        await refreshConversations()
        scheduleTitles()
      } catch {
        /* retain local history */
      }
    }
  }
}

async function stop() {
  if (!current.value || stopping.value) return
  const id = current.value.id
  const request = selection
  stopping.value = true
  closeTurnObserver()
  const observed = runningTurn.value
  // Stop controls the admitted run. Detach its sender so a late delta cannot reopen the discarded block.
  const thinkingStream = observed && discardLiveThinking(observed) ? stream : undefined
  thinkingStream?.abort(stopObservation)
  clearTimeout(poll)
  pollRequest++
  let needsSnapshot = true
  let scope: 'conversation' | 'action' = 'action'
  try {
    await aiApi.stop(id)
    if ((!sending.value || thinkingStream) && !disposed && request === selection) {
      scope = 'conversation'
      const result = await aiApi.turns(id)
      if (!disposed && request === selection) replaceTurns(result)
    }
    needsSnapshot = false
  } catch (cause) {
    if (!disposed && request === selection && !clearUnreadableConversation(cause, id, scope)) {
      void alertDialog(formError(cause, tr('ai.backgroundTasks.unconfirmed')), tr('ai.aiChatView.tingZhiHuiFu'))
    }
  } finally {
    stopping.value = false
    if (!disposed && request === selection && current.value?.id === id) await refreshInputs()
    schedulePoll(needsSnapshot)
  }
}

async function conversationAction(command: string, item: AIConversation) {
  if (
    sending.value ||
    inputSubmitting.value ||
    inputUncertain.value ||
    mutating.value ||
    (current.value?.id === item.id && active.value)
  )
    return
  const actor = user.value?.id
  if (command === 'rename') {
    let title: string
    try {
      const answer = await promptDialog(tr('ai.aiChatView.sessionName'), tr('ai.aiChatView.zhongMingMing'), {
        inputValue: historyTitle(item),
        inputValidator: (value: string) =>
          (value.trim().length > 0 && Array.from(value.trim()).length <= 120) ||
          tr('ai.aiChatView.enter1120GeZiFu'),
        confirmButtonText: tr('ai.aiChatView.save'),
        cancelButtonText: tr('ai.aiChatView.cancel'),
      })
      title = answer.value.trim()
    } catch {
      return
    }
    mutating.value = true
    try {
      await aiApi.update(item.id, { title })
      invalidateHistory()
      const renamed = conversations.value.find(entry => entry.id === item.id) ?? item
      renamed.title = title
      renamed.title_generated = true
      if (current.value?.id === item.id) {
        current.value.title = title
        current.value.title_generated = true
      }
    } catch (cause) {
      if (!disposed && actor === user.value?.id) {
        void alertDialog(formError(cause), tr('ai.aiChatView.zhongMingMingSession'))
      }
    } finally {
      mutating.value = false
    }
    return
  }
  if (command === 'delete') {
    try {
      await confirmDialog(tr('ai.aiChatView.yongJiuDeleteGaiSessionJiTianJiLu'), tr('ai.aiChatView.deleteSession'), {
        type: 'warning',
        tone: 'danger',
        confirmButtonText: tr('ai.aiChatView.delete'),
        cancelButtonText: tr('ai.aiChatView.cancel'),
      })
    } catch {
      return
    }
  }
  mutating.value = true
  try {
    if (command === 'archive') await aiApi.update(item.id, { archived: true })
    else if (command === 'restore') await aiApi.update(item.id, { archived: false })
    else if (command === 'delete') {
      try {
        await aiApi.remove(item.id)
      } catch (cause) {
        const data = (cause as { response?: { data?: { code?: string, guard?: string } } }).response?.data
        if (data?.code !== 'workspace_pinned' || !data.guard) throw cause
        const agreed = await confirmDialog(tr('settings.ws.deleteChat'), tr('ai.aiChatView.deleteSession'), {
          tone: 'danger', closeOnClickModal: false, confirmButtonText: tr('ai.aiChatView.delete'),
        }).then(() => true, () => false)
        if (!agreed || disposed || actor !== user.value?.id) return
        await aiApi.remove(item.id, data.guard)
      }
    }
    else return
    invalidateHistory()
    conversations.value = conversations.value.filter(
      (entry) => entry.id !== item.id,
    )
    if (current.value?.id === item.id) {
      if (command === 'restore') current.value.archived = false
      else await newConversation(true)
    }
  } catch (cause) {
    if (!disposed && actor === user.value?.id) {
      const title = command === 'archive' ? tr('ai.aiChatView.guiDangSession') : command === 'restore' ? tr('ai.aiChatView.restoreSession') : tr('ai.aiChatView.deleteSession')
      void alertDialog(formError(cause), title)
    }
  } finally {
    mutating.value = false
  }
}

const contextArc = computed(() => {
  const maximum = activeModel.value?.max_context_tokens ?? 0
  if (!maximum || firstRequest.value || contextTokens.value <= 0) return 0
  return Math.max(4, Math.min(100, (contextTokens.value * 100) / maximum))
})

function imageURL(image: AIImage) {
  return image.id
    ? `/api/ai/images/${encodeURIComponent(image.id)}`
    : `data:${image.media_type};base64,${image.data}`
}

function addFiles(files: File[], references: LibraryFile[] = []) {
  if (!canAddFiles.value) return
  const issue = libraryDraft.add(files, references)
  if (issue) void alertDialog(issue, tr('ai.library.title'))
  else libraryVisible.value = false
}
function chooseFiles(event: Event) {
  const target = event.target as HTMLInputElement
  addFiles(Array.from(target.files ?? []))
  target.value = ''
}
function pasteFiles(event: ClipboardEvent) {
  if (!consoleRuntime.showAIImageAttachments) return
  const files = Array.from(event.clipboardData?.files ?? [])
  if (!files.length) {
    for (const item of Array.from(event.clipboardData?.items ?? [])) {
      const file = item.kind === 'file' && item.getAsFile()
      if (file) files.push(file)
    }
  }
  if (!files.length) return
  event.preventDefault()
  if (!canAddFiles.value) void alertDialog(tr('ai.library.running'), tr('ai.library.title'))
  else addFiles(files)
}
function dragOver(event: DragEvent) {
  if (!event.dataTransfer?.types.includes('Files')) return
  event.preventDefault()
  draggingFiles.value = canAddFiles.value
  event.dataTransfer.dropEffect = draggingFiles.value ? 'copy' : 'none'
}
function dragLeave(event: DragEvent) {
  if (!workbench.value?.contains(event.relatedTarget as Node | null)) draggingFiles.value = false
}
function dropFiles(event: DragEvent) {
  draggingFiles.value = false
  if (!event.dataTransfer?.files.length) return
  event.preventDefault()
  addFiles(Array.from(event.dataTransfer.files))
}
function openLibrary() {
  historyOpen.value = false
  libraryVisible.value = true
}

let libraryTarget: LibraryFile | undefined
function revealLibraryTurn() {
  const target = libraryTarget
  libraryTarget = undefined
  if (!target || current.value?.id !== target.conversation_id) return
  // Older deliveries only have a conversation reference. The tool result identifies the card.
  const card = scrollPane.value?.querySelector<HTMLElement>(`[data-delivery-id="${CSS.escape(target.id)}"]`)
  if (card) {
    card.scrollIntoView({ block: 'center' })
    return
  }
  if (!target.turn_id) return
  const row = Array.from(scrollPane.value?.querySelectorAll<HTMLElement>('[data-turn-id]') ?? [])
    .find(element => element.dataset.turnId === target.turn_id)
  row?.scrollIntoView({ block: 'center' })
}
async function openLibraryConversation(file: LibraryFile) {
  if (!file.conversation_id || !router) return
  libraryTarget = file
  libraryVisible.value = false
  if (file.conversation_id === current.value?.id) revealLibraryTurn()
  else if (await router.push({ name: 'ai-chat', params: { conversationId: file.conversation_id } }))
    libraryTarget = undefined
}

function deletedLibraryFiles(ids: string[]) {
  for (let i = pendingFiles.value.length - 1; i >= 0; i--) {
    const id = pendingFiles.value[i].id
    if (id && ids.includes(id)) libraryDraft.remove(i)
  }
  for (const turn of turns.value) {
    for (const file of turn.attachments ?? []) if (ids.includes(file.id)) file.deleted = true
    for (const image of turn.images ?? []) if (image.id && ids.includes(image.id)) image.deleted = true
    for (const tool of turn.tools ?? []) {
      if (tool.name !== 'workspace_export' && tool.name !== 'asset_export_file') continue
      const file = (tool.result as { attachment?: LibraryFile } | undefined)?.attachment
      if (file && ids.includes(file.id)) file.deleted = true
    }
  }
}
function keydown(event: KeyboardEvent) {
  if (event.isComposing || event.keyCode === 229) return
  if (commandMenuOpen.value && !event.shiftKey && !event.altKey) {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      selectedCommand.value = moveCommandSelection(selectedCommand.value,
        event.key === 'ArrowDown' ? 1 : -1, commandMatches.value.length)
      return
    }
    if (event.key === 'Escape') {
      event.preventDefault()
      event.stopPropagation()
      dismissedCommandInput.value = input.value
      return
    }
    if (event.key === 'Enter') {
      event.preventDefault()
      if (!event.repeat && !commandDraftDisabled.value) void selectedMatch.value?.run()
      return
    }
  }
  if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) {
    event.preventDefault()
    void send()
  }
}

function refreshInputPreferencesOnFocus() {
  if (!inputPreferenceSaving.value) void loadInputPreferences()
  void refreshExecution()
  refreshConversation()
}

watch([mobileComposer, workbench], ([enabled, area], _, cleanup) => {
  if (!enabled || !area || !window.visualViewport) return
  const viewport = window.visualViewport
  const updateDraftLimit = () => {
    draftViewportLimit.value = `${viewport.height / 4}px`
    if (viewport.scale === 1) {
      const available = viewport.height + viewport.offsetTop - area.getBoundingClientRect().top
      area.style.setProperty('--ai-visual-height', `${Math.max(0, available)}px`)
    } else {
      area.style.removeProperty('--ai-visual-height')
    }
  }
  updateDraftLimit()
  viewport.addEventListener('resize', updateDraftLimit)
  viewport.addEventListener('scroll', updateDraftLimit)
  cleanup(() => {
    viewport.removeEventListener('resize', updateDraftLimit)
    viewport.removeEventListener('scroll', updateDraftLimit)
    area.style.removeProperty('--ai-visual-height')
  })
}, { flush: 'post' })

watch([scrollPane, composerArea, composerBox], ([pane, footer, composer], _, cleanup) => {
  if (props.embedded || !pane || !footer || !pane.parentElement) return
  const main = pane.parentElement
  const readingHeight = () => pane.clientHeight - (parseFloat(getComputedStyle(pane).scrollPaddingBlockEnd) || 0)
  let viewportHeight = readingHeight()
  const update = () => {
    // A taller composer can shorten the viewport before the observer runs.
    const lostHeight = Math.max(0, viewportHeight - readingHeight())
    const atEnd = pane.scrollHeight - pane.clientHeight - pane.scrollTop <= lostHeight + 2
    const gutter = `${pane.offsetWidth - pane.clientWidth}px`
    const footerBounds = footer.getBoundingClientRect()
    const height = `${footerBounds.height}px`
    if (main.style.getPropertyValue('--ai-scrollbar-width') !== gutter)
      main.style.setProperty('--ai-scrollbar-width', gutter)
    if (main.style.getPropertyValue('--ai-composer-height') !== height)
      main.style.setProperty('--ai-composer-height', height)
    if (composer?.offsetHeight) {
      // The scrollport ends at the footer edge when overlap is active.
      const footerGap = Math.max(0, footerBounds.bottom - composer.getBoundingClientRect().bottom)
      const inset = `${footerGap}px`
      if (main.style.getPropertyValue('--ai-composer-bottom-inset') !== inset)
        main.style.setProperty('--ai-composer-bottom-inset', inset)
    }
    if (atEnd) pane.scrollTop = pane.scrollHeight
    viewportHeight = readingHeight()
  }
  // The folded approval form uses v-show. Wait for its DOM update before
  // measuring the restored composer, ahead of the next paint.
  const stopOverlap = watch(showComposerOverlap, async (overlap) => {
    if (!overlap) return
    await nextTick()
    if (pane === scrollPane.value && footer === composerArea.value) update()
  })
  const observer = new ResizeObserver(update)
  observer.observe(pane)
  observer.observe(footer, { box: 'border-box' })
  if (composer) observer.observe(composer, { box: 'border-box' })
  update()
  cleanup(() => {
    stopOverlap()
    observer.disconnect()
    main.style.removeProperty('--ai-scrollbar-width')
    main.style.removeProperty('--ai-composer-height')
    main.style.removeProperty('--ai-composer-bottom-inset')
  })
}, { flush: 'post' })

watch(() => user.value?.id, () => {
  libraryVisible.value = false
  libraryTarget = undefined
  libraryDraft.reset()
  input.value = ''
  if (!current.value) setSetting(restoreReasoningSetting(user.value?.id, activeModel.value))
  decisionSubmissions.clear()
  resetCommand()
  closeTurnObserver()
  stream?.abort()
  preferenceRequest++
  preferenceController.abort()
  preferenceController = new AbortController()
  inputPreferences.value = { running_input_mode: 'steer', version: '0' }
  inputPreferencesReady.value = false
  inputPreferenceSaving.value = false
  inputMode.value = 'steer'
  inputModeChosen = false
  resetInputObservation()
  void loadInputPreferences()
}, { flush: 'sync' })

if (!props.embedded && router) {
  const blocked = () => sending.value || inputSubmitting.value || inputUncertain.value
  function cancelPendingChat() {
    if (!pendingChat) return
    pendingChat.request.abort()
    pendingChat = undefined
    cancelFade()
  }
  onBeforeRouteLeave(cancelPendingChat)
  const unregister = router.afterEach((to, from, failure) => {
    if (failure && (pendingChat?.route === to || to.fullPath === from.fullPath)) cancelPendingChat()
  })
  onBeforeUnmount(unregister)
  onBeforeRouteUpdate(async (to, from) => {
    cancelPendingChat()
    const id = String(to.params.conversationId)
    const newDiagnosis = id === 'new' && to.query.alert_event && to.query.alert_event !== from.query.alert_event
    if (from.params.conversationId === id && !newDiagnosis) return true
    if (from.params.conversationId === 'new' && to.params.conversationId === current.value?.id) return true
    if (blocked()) return false

    // Keep the current thread readable until both the destination and its messages are ready.
    historyOpen.value = false
    const actor = user.value?.id
    const next: PendingChat = { route: to, request: new AbortController() }
    pendingChat = next
    if (id !== 'new') {
      try {
        next.item = await aiApi.conversation(id)
        if (next !== pendingChat || disposed) return
        if (actor !== user.value?.id) return false
        next.turns = await aiApi.turns(id, next.request.signal)
      } catch (cause) {
        next.error = cause
      }
    }
    if (next !== pendingChat || disposed) return
    if (blocked() || actor !== user.value?.id) return false
    // Fade the live pane in sequence. Overlapping snapshots double the text and
    // can stretch when a late approval or input changes the available height.
    await fadeOut(false)
    if (next !== pendingChat || disposed) return
    return !blocked() && actor === user.value?.id
  })
}

onMounted(() => {
  if (typeof BroadcastChannel !== 'undefined') {
    modeChannel = new BroadcastChannel('opscairn-ai-execution-mode')
    modeChannel.onmessage = ({ data }) => {
      if (current.value?.id === data) {
        modeVersion.value = undefined
        void refreshExecution()
      }
    }
  }
  const ready = load()
  if (!props.embedded && route) {
    watch([routeConversationID, () => route.query.alert_event], ([id, event], [previousID]) => {
      const prepared = pendingChat
      pendingChat = undefined
      // Replacing /new with the ID of the conversation just created keeps the same view.
      if (id && current.value?.id === id) return
      if (id !== previousID || event) {
        conversationView.value++
        void selectRequestedConversation(event && modelsLoading.value ? ready : undefined, prepared)
      }
    })
  }
  void loadInputPreferences()
  window.addEventListener('focus', refreshInputPreferencesOnFocus)
  window.addEventListener('online', refreshConversation)
})
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(historySearchTimer)
  clearTimeout(titlePoll)
  clearTimeout(executionPoll)
  closeExecutionObserver()
  resetCommand()
  modeChannel?.close()
  resetInputObservation()
  preferenceController.abort()
  window.removeEventListener('focus', refreshInputPreferencesOnFocus)
  window.removeEventListener('online', refreshConversation)
  selection++
  clearTimeout(poll)
  closeTurnObserver()
  stream?.abort()
})
</script>

<template>
  <section ref="workbench" class="ai-workbench" :class="{ embedded, 'history-overlay': historyOverlay }"
    @dragover="dragOver" @dragleave="dragLeave" @drop="dropFiles">
    <div v-if="draggingFiles" class="file-drop"><AppIcon name="upload" :size="24" />{{ tr('ai.library.drop') }}</div>
    <AILibrary v-if="libraryVisible" :can-attach="canAddFiles" :busy="active"
      :can-navigate="!embedded && !active && !loading && !inputSubmitting && !inputUncertain"
      @close="libraryVisible = false" @attach="addFiles([], $event)" @open="openLibraryConversation" @deleted="deletedLibraryFiles" />
    <button
      v-if="compact && !embedded"
      class="history-backdrop"
      :class="{ 'is-open': historyOpen }"
      :inert="!historyOpen || historyCovered"
      :aria-label="tr('ai.aiChatView.guanBiSessionListZheZhao')"
      tabindex="-1"
      @click="historyOpen = false"
      @touchmove.prevent
    />
    <aside
      :id="historyPanelId"
      ref="historyPanel"
      class="chat-history"
      :class="{ 'is-closed': !historyVisible }"
      :inert="!historyVisible || historyCovered"
      :role="compact && !embedded ? 'dialog' : undefined"
      :aria-modal="compact && !embedded && historyOpen && !historyCovered ? true : undefined"
      :aria-owns="compact && !embedded && historyOpen && !historyCovered ? 'ai-history-toggle' : undefined"
      :aria-label="tr('ai.aiChatView.benRenAiSession')"
      @keydown="historyKeydown"
    >
      <div v-if="!embedded" class="history-heading">
        <button
          type="button"
          class="new-chat-row"
          :disabled="loading || active || inputSubmitting || inputUncertain"
          @click="startConversation"
        >
          <AppIcon name="compose" :size="18" />
          {{ newChatLabel }}
        </button>
        <button v-if="consoleRuntime.showAIImageAttachments" class="library-button" type="button" @click="openLibrary">
          <AppIcon name="folder" :size="18" />{{ tr('ai.library.title') }}
        </button>
      </div>
      <el-input
        v-model="search"
        :placeholder="tr('ai.aiChatView.searchSession')"
        clearable
        :aria-label="tr('ai.aiChatView.searchSession')"
      />
      <div ref="historyList" class="history-list" :aria-busy="historyLoading" @scroll.passive="loadHistoryNearEnd">
        <div
          v-for="item in filtered"
          :key="item.id"
          class="history-row"
          :class="{
            selected: current?.id === item.id,
            'menu-open': menuConversation === item.id,
          }"
          @pointerenter="measureTitleScroll"
          @focusin="measureTitleScroll"
        >
          <button
            class="history-item"
            :disabled="sending"
            :title="historyTitle(item)"
            @click="openConversation(item)"
          >
            <span class="history-title">
              <span class="history-title-text">{{ historyTitle(item) }}</span>
            </span>
          </button>
          <AppDropdown
            align="start"
            class="history-menu"
            @visible-change="menuConversation = $event ? item.id : ''"
            @command="conversationAction($event, item)"
          >
            <template #trigger="{ trigger }">
              <button
                v-bind="trigger"
                type="button"
                class="history-more"
                :disabled="
                  sending || mutating || (current?.id === item.id && active)
                "
                :aria-label="tr('ai.aiChatView.sessionAction', { title: historyTitle(item) })"
                @click.stop
              >
                <AppIcon name="more" :size="18" />
              </button>
            </template>
            <AppDropdownItem command="rename"
              ><AppIcon name="edit" :size="17" />{{ tr('ai.aiChatView.zhongMingMing') }}</AppDropdownItem
            >
            <AppDropdownItem :command="showArchived ? 'restore' : 'archive'">
              <AppIcon name="archive" :size="17" />
              {{ showArchived ? tr('ai.aiChatView.restore') : tr('ai.aiChatView.guiDang') }}
            </AppDropdownItem>
            <AppDropdownItem
              command="delete"
              divided
              class="oc-action-danger"
              ><AppIcon name="trash" :size="17" />{{ tr('ai.aiChatView.delete') }}</AppDropdownItem
            >
          </AppDropdown>
        </div>
        <div v-if="historyFailed && !historyLoading" class="history-empty" role="alert">
          {{ tr('ai.aiChatView.sessionListLoadFailed') }}<el-button link @click="loadHistory(historyAppendFailed)">{{ tr('ai.aiChatView.retry') }}</el-button>
        </div>
        <p v-else-if="historyLoading && !conversations.length" class="history-empty" role="status">{{ tr('ai.aiChatView.loadingSession') }}</p>
        <p v-else-if="!filtered.length" class="history-empty">
          {{ search ? tr('ai.aiChatView.meiYouPiPeiDeSession') : showArchived ? tr('ai.aiChatView.zanWuGuiDangSession') : tr('ai.aiChatView.zanWuLiShiSession') }}
        </p>
      </div>
      <button
        class="history-archive-toggle"
        :aria-pressed="showArchived"
        :disabled="active || inputSubmitting || inputUncertain || mutating || loading"
        @click="toggleArchive"
      >
        <AppIcon name="archive" :size="17" />
        {{ showArchived ? tr('ai.aiChatView.returnSession') : tr('ai.aiChatView.yiGuiDang') }}
      </button>
    </aside>
    <div class="chat-main" :class="{ 'chat-with-composer-overlap': showComposerOverlap }">
      <Teleport defer :to="embedded ? '#workspace-copilot-tools' : '#ai-page-tools'">
        <div class="chat-toolbar" :class="{ 'copilot-toolbar': embedded, 'docked-history': !historyOverlay && historyVisible }" @keydown="historyKeydown">
          <div class="embedded-chat-actions">
            <button
              ref="historyToggle"
              :id="embedded ? undefined : 'ai-history-toggle'"
              type="button"
              class="chat-icon-button"
              :disabled="embedded && loading && !current"
              :aria-label="historyVisible ? tr('ai.aiChatView.shouQiSessionList') : tr('ai.aiChatView.openSessionList')"
              :title="historyVisible ? tr('ai.aiChatView.shouQiSessionList') : tr('ai.aiChatView.openSessionList')"
              :aria-controls="historyPanelId"
              :aria-expanded="historyVisible"
              @click="toggleHistory"
            >
              <template v-if="mobileComposer">
                <AppIcon name="history" :size="18" />
                {{ tr('ai.aiChatView.conversations') }}
              </template>
              <AppIcon v-else :name="historyVisible ? 'sidebarOpen' : 'sidebar'" :size="20" />
            </button>
            <button
              v-if="embedded || !compact"
              type="button"
              class="chat-icon-button new-chat-shortcut"
              :inert="!embedded && historyVisible"
              :disabled="loading || active || inputSubmitting || inputUncertain"
              :aria-label="newChatLabel"
              :title="newChatLabel"
              @click="startConversation"
            >
              <AppIcon name="compose" :size="20" />
            </button>
          </div>
          <div v-if="showChatHeading" class="chat-heading">
            <strong v-if="conversationTitle" class="conversation-name" :title="conversationTitle">{{ conversationTitle }}</strong>
            <span v-if="current?.archived">{{ tr('ai.aiChatView.yiGuiDang') }}</span>
            <span v-if="current && current.tool_version < 3">{{ tr('ai.aiChatView.jiuSession') }}</span>
            <span v-if="diagnostic">{{ tr('ai.aiChatView.zhiDuPaiZhang') }}</span>
          </div>
          <AIWorkspaceManager v-if="current && !diagnostic" :key="current.id" :chat="current.id" :active="active" />
        </div>
      </Teleport>
      <div
        ref="scrollPane"
        v-reveal:content.change="{ key: conversationView, ready: chatReady }"
        v-loading="loading && !chatReady"
        :element-loading-background="embedded ? undefined : 'transparent'"
        class="chat-scroll"
        tabindex="-1"
        :inert="historyOverlay && historyOpen"
      >
        <div v-if="!loading && modelsFailed && !current" class="chat-empty" role="alert">
          <p>{{ tr('ai.aiChatView.modelListLoadFailed') }}</p>
          <el-button @click="loadModels">{{ tr('ai.aiChatView.retry') }}</el-button>
        </div>
        <div v-else-if="!loading && conversationFailed" class="chat-empty" role="alert">
          <p>{{ tr('ai.aiChatView.sessionLoadFailed') }}</p>
          <el-button @click="current ? select(current) : selectRequestedConversation()">{{ tr('ai.aiChatView.againJiaZaiSession') }}</el-button>
        </div>
        <div v-else-if="!turns.length && (!loading || chatReady)" class="chat-empty">
          <BrandLogo class="assistant-mark" variant="icon" />
          <h1>{{ modelsLoading || models.length ? tr('ai.aiChatView.youShenMeYunWeiWenYaoTaoLun') : tr('ai.aiChatView.zanWuAvailableModel') }}</h1>
          <RouterLink
            v-if="!modelsLoading && !models.length && user?.role === 'admin'"
            to="/ai/models"
          >
            {{ tr('ai.aiChatView.configModel') }}
          </RouterLink>
          <p v-else-if="!modelsLoading && !models.length">{{ tr('ai.aiChatView.qingLianXiManageYuanEnableModel') }}</p>
          <consoleRuntime.AssistantSuggestions
            v-if="consoleRuntime.AssistantSuggestions && models.length"
            :embedded="Boolean(embedded)"
            @choose="input = $event"
          />
        </div>
        <div v-else :key="current?.id" ref="chatThread" class="chat-thread">
          <template v-for="turn in turns" :key="turn.id">
            <div class="turn" :data-turn-id="turn.id">
              <p v-if="turn.source === 'execution'" class="execution-notice">
                {{ turn.input }}
              </p>
              <AIUserBubble v-else class="message" :data-message-anchor="messageAnchorKey(turn.id)" :text="turn.input" :references="turn.references">
                <template v-if="firstDiagnosticEvent && turn === turns[0]" #default>
                  <AlertDiagnosisContext :event-id="firstDiagnosticEvent" :prompt="turn.input" />
                </template>
                <template v-if="turn.images?.length || turn.attachments?.length" #attachments>
                  <div class="message-images">
                    <template v-for="image in turn.images" :key="image.id">
                      <span v-if="image.deleted" class="deleted-file">{{ tr('ai.library.deleted') }}</span>
                      <a v-else :href="imageURL(image)" target="_blank" rel="noopener">
                        <img :src="imageURL(image)" :alt="tr('ai.aiChatView.sessionImage')" loading="lazy" />
                      </a>
                    </template>
                    <template v-for="file in turn.attachments" :key="file.id">
                      <span v-if="file.deleted" class="deleted-file">{{ tr('ai.library.deleted') }}</span>
                      <a v-else-if="inlineImage(file.media_type, file.size_bytes)" :href="imageURL(file)"
                        target="_blank" rel="noopener" :title="file.name">
                        <img :src="imageURL(file)" :alt="file.name" loading="lazy" />
                      </a>
                      <a v-else class="file-chip" :href="aiLibraryApi.download(file.id)" :download="file.name" :title="file.name">
                        <AppIcon name="file" :size="16" /><bdi>{{ file.name }}</bdi><small>{{ bytes(file.size_bytes) }}</small>
                        <AppIcon name="download" :size="15" />
                      </a>
                    </template>
                  </div>
                </template>
              </AIUserBubble>
              <article class="message assistant-message">
                <div class="assistant-content">
                  <AITurnContent
                    :web-sources="webSources.get(turn.id)"
                    :turn="turn"
                    :conversation-id="current?.id"
                    :actor-id="user?.id"
                    :resource-names="resourceNames"
                    :execution-progress="executionProgress"
                    :tool-approvals="turnToolApprovals(turn)"
                    :pending-tool-ids="turnPendingToolIds(turn)"
                    @file-access-denied="(cause, conversation) => clearUnreadableConversation(cause, conversation, 'action')"
                  >
                    <template v-if="turnReviewHistory(turn).length" #process>
                      <AIExecutionApproval
                        v-for="operation in turnReviewHistory(turn)"
                        :key="operation.id"
                        :operation="operation"
                        :busy="deciding"
                      />
                    </template>
                  </AITurnContent>
                </div>
                <AIExecutionApproval
                  v-for="operation in turnOperations(turn)"
                  :key="operation.id"
                  :operation="operation"
                  :busy="deciding"
                  @decide="decide"
                />
                <p v-if="turn.error && turn.error_code !== 'turn_stopped'" class="turn-error">{{ turnErrorText(turn) }}</p>
                <footer
                  v-if="turn.status !== 'running' && (turn.output || effectiveShowAIOutputDetails || turn.status === 'cancelled')"
                  class="message-footer"
                >
                  <AIWebSources :turn="turn" :web-sources="webSources.get(turn.id)" />
                  <AIReplyCopy v-if="turn.output" :turn="turn" />
                  <template v-if="effectiveShowAIOutputDetails">
                    <span v-if="turn.status === 'completed' && turnDuration(turn) && !turnTimeline(turn).foldable">{{ tr('ai.aiChatView.yongShi', { turnDuration: turnDuration(turn) }) }}</span>
                    <template v-if="turn.usage.reported">
                      <span
                        :title="
                          turn.usage.input_includes_cache
                            ? tr('ai.aiChatView.inputYiBaoHanHuanCunToken')
                            : tr('ai.aiChatView.inputBuHanHuanCunReadXieRuToken')
                        "
                      >
                        {{ tr('ai.aiChatView.input', { date: turn.usage.input_tokens.toLocaleString(locale) }) }}
                      </span>
                      <span>
                        {{ tr('ai.aiChatView.output', { date: turn.usage.output_tokens.toLocaleString(locale) }) }}
                      </span>
                      <span v-if="turn.usage.cache_read_reported">
                        {{ tr('ai.aiChatView.huanCunRead', { date: turn.usage.cache_read_tokens.toLocaleString(locale) }) }}
                      </span>
                      <span v-if="turn.usage.cache_write_reported">
                        {{ tr('ai.aiChatView.huanCunXieRu', { date: turn.usage.cache_write_tokens.toLocaleString(locale) }) }}
                      </span>
                      <span v-if="tokenRate(turn)" :title="tr('ai.aiChatView.outputTokenModelRequestZongHaoBuJiSuan')">
                        {{ tokenRate(turn) }} tok/s
                      </span>
                    </template>
                    <span
                      v-if="
                        turn.usage.reported &&
                        (turn.usage.reported_requests ?? 0) <
                          (turn.usage.model_requests ?? 0)
                      "
                    >
                      {{ tr('ai.aiChatView.buFenRequestWeiReturnYongLiang') }}
                    </span>
                    <span v-if="turn.usage.cache_miss_reported">
                      {{ tr('ai.aiChatView.huanCunWeiMingZhong', { date: turn.usage.cache_miss_tokens.toLocaleString(locale) }) }}
                    </span>
                  </template>
                  <span v-if="turn.status === 'cancelled'">{{ tr('ai.aiChatView.yiTingZhi') }}</span>
                </footer>
              </article>
            </div>
            <article
              v-if="turn.manual_compaction_activity || turn.manual_compaction_status?.status === 'running'"
              class="manual-compaction-turn assistant-message"
              :data-through-turn-id="turn.id"
            >
              <span v-if="formatActivityDuration(turn.manual_compaction_activity?.duration_ms)" class="compaction-duration">
                {{ tr('ai.aiTurnContent.yiYongShi', { duration: formatActivityDuration(turn.manual_compaction_activity?.duration_ms) }) }}
              </span>
              <AIActivity
                :segment="{ type: turn.manual_compaction_activity ? 'compacted' : 'compacting', sourceIndex: 0, tools: [] }"
                :compaction-label="turn.manual_compaction_activity ? tr('ai.aiActivity.conversationOptimized') : undefined"
                :resource-names="resourceNames"
                :execution-progress="executionProgress"
                :active="!turn.manual_compaction_activity"
              />
            </article>
          </template>
        </div>
      </div>
      <AIMessageRail
        v-if="current && scrollPane && chatThread && turns.length && !loading && !conversationFailed && !(historyOverlay && historyOpen)"
        :key="current.id"
        :turns="turns"
        :pane="scrollPane"
        :thread="chatThread"
      />
      <AIJumpToEnd
        v-if="current && chatThread && !loading && !conversationFailed && !(historyOverlay && historyOpen)"
        :visible="showJump"
        :running="!!runningTurn"
        @jump="jumpToEnd"
      />
      <div v-if="visibleInputs.length && !conversationFailed && !loading" class="running-input-area" :inert="historyOverlay && historyOpen">
        <AIRunningInputs
          :messages="visibleInputs"
          :cancelling="cancellingInput"
          :read-only="showArchived || current?.archived"
          @cancel="cancelRunningInput"
        />
      </div>
      <div v-if="!showArchived && !current?.archived" ref="composerArea" class="composer-area" :inert="historyOverlay && historyOpen">
        <div v-if="modelsFailed && current" role="alert">
          {{ tr('ai.aiChatView.modelListLoadFailed') }}<el-button link @click="loadModels">{{ tr('ai.aiChatView.retry') }}</el-button>
        </div>
        <el-alert
          v-if="error || inputError || executionError"
          :title="error || inputError || executionError"
          type="error"
          :closable="true"
          @close="error ? error = '' : inputError ? inputError = '' : executionError = ''"
        />
        <el-alert v-if="decisionOutcomeUnknown" :title="tr('ai.aiChatView.shenPiJueDingSubmitResultOngoingHeShi')" type="warning" :closable="false" />
        <div v-if="currentDecision" ref="decisionPanel" class="pending-decisions" :class="{ 'room-for-review': decisionInputFolded }">
          <AIExecutionApproval
            :key="currentDecision.id"
            :operation="currentDecision"
            :busy="deciding"
            @decide="decide"
          >
            <template v-if="pendingDecisions.length > 1" #queue>
              <div class="approval-queue" role="group" :aria-label="tr('ai.aiChatView.qieHuanDaiShenPiRequest')">
                <button type="button" :aria-label="tr('ai.aiChatView.shangYiXiangRequest')" :title="tr('ai.aiChatView.shangYiXiangRequest')"
                  :disabled="decisionIndex === 0" @click="selectPendingDecision(decisionIndex - 1)">
                  <AppIcon name="chevronLeft" :size="14" />
                </button>
                <span aria-live="polite">{{ decisionIndex + 1 }} / {{ pendingDecisions.length }}</span>
                <button type="button" :aria-label="tr('ai.aiChatView.xiaYiXiangRequest')" :title="tr('ai.aiChatView.xiaYiXiangRequest')"
                  :disabled="decisionIndex === pendingDecisions.length - 1" @click="selectPendingDecision(decisionIndex + 1)">
                  <AppIcon name="chevronLeft" :size="14" class="next-request" />
                </button>
              </div>
            </template>
          </AIExecutionApproval>
        </div>
        <div v-if="canFoldDecisionInput" class="approval-input-actions">
          <el-button :aria-expanded="expandComposer" @click="expandComposer = !expandComposer">
            {{ expandComposer ? tr('ai.aiChatView.shouQiInput') : tr('ai.aiChatView.buChongXiaoXi') }}
          </el-button>
          <el-button v-if="showStop && !expandComposer" :disabled="composerActionDisabled" @click="stop">{{ stopLabel }}</el-button>
        </div>
        <div v-if="modelsLoading || models.length || turns.length || loading || hasMessageDraft || inputUncertain"
          v-show="!decisionInputFolded" ref="composerBox" class="composer">
          <div v-if="commandMenuOpen" :id="commandListId" role="listbox"
            :aria-label="tr('ai.command.list')" class="chat-command-menu" ref="commandMenu">
            <button v-for="(command, index) in commandMatches" :id="`${commandListId}-${index}`" :key="command.name"
              type="button" role="option" tabindex="-1" :aria-selected="selectedCommand === index"
              :disabled="command.disabled"
              @pointerdown.prevent @pointermove="selectedCommand = index" @click="command.run()">
              <AppIcon :name="command.icon" :size="16" />
              <strong>{{ command.label }}</strong>
              <span>{{ command.disabled ? tr('ai.command.busy') : command.description }}</span>
            </button>
          </div>
          <AIBackgroundTasks
            v-if="current && !decisionInputFolded && !executionError"
            :key="current.id"
            :conversation="current.id"
            :snapshots="executionProgress"
            :reconnecting="executionReconnecting"
          />
          <AIPrivateInputs
            v-if="supportsPrivateInputs && !current?.archived"
            ref="privateInputs"
            :conversation="currentConversationId"
            :ensure-conversation="privateConversation"
            :active="active"
            :attached="attachedPrivate?.id"
            @attach="attachPrivate"
          />
          <AIWorkspaceAttachments
            v-if="workspaceAttachments.length"
            :attachments="workspaceAttachments"
            :disabled="!canEditContext"
            @remove="emit('removeWorkspaceContext', $event)"
          />
          <p v-if="workspaceContextError && canEditContext" class="workspace-context-error" role="status">
            {{ workspaceContextError }}
          </p>
          <div v-if="pendingFiles.length" ref="pendingFileList" class="pending-files">
            <div
              v-for="(file, index) in pendingFiles"
              :key="index"
              :class="[file.preview ? 'pending-image' : 'file-chip', { uploading: uploadProgress?.file === file }]"
              :title="file.name"
            >
              <img v-if="file.preview" :src="file.preview" :alt="file.name" />
              <span v-if="!file.preview || uploadProgress?.file === file" class="draft-file-icon">
                <svg class="draft-paper" viewBox="0 0 32 38" aria-hidden="true">
                  <path d="M5.5 1.5H20l10 10V33a3.5 3.5 0 0 1-3.5 3.5h-21A3.5 3.5 0 0 1 2 33V5a3.5 3.5 0 0 1 3.5-3.5Z" />
                  <path d="M20 1.5v7a3 3 0 0 0 3 3h7" />
                </svg>
                <svg
                  v-if="uploadProgress?.file === file"
                  class="upload-ring"
                  viewBox="0 0 36 36"
                  role="progressbar"
                  :aria-label="file.name"
                  :aria-valuenow="uploadProgress.percent"
                >
                  <title>{{ uploadProgress.percent }}%</title>
                  <circle class="upload-track" cx="18" cy="18" r="16" />
                  <circle cx="18" cy="18" r="16" pathLength="100" :stroke-dasharray="`${uploadProgress.percent} 100`" />
                </svg>
              </span>
              <span v-if="!file.preview" class="draft-file-details">
                <bdi>{{ file.name }}</bdi>
                <small>{{ bytes(file.size) }}</small>
              </span>
              <button
                v-if="uploadProgress?.file === file"
                type="button"
                :title="tr('files.fileUploadConfirmation.cancelShangChuan')"
                :aria-label="tr('files.fileUploadConfirmation.cancelShangChuan') + ' ' + file.name"
                @click="libraryDraft.cancel"
              >
                <AppIcon name="close" :size="15" />
              </button>
              <button v-else type="button" :disabled="active || inputSubmitting || inputUncertain"
                :aria-label="tr('settings.aiWorkspace.remove') + ' ' + file.name" @click="libraryDraft.remove(index)">
                <AppIcon name="close" :size="15" />
              </button>
            </div>
          </div>
          <div
            class="composer-draft"
            :class="{ 'auto-size': !embedded, 'mobile-draft': mobileComposer }"
            :data-draft="embedded ? undefined : input"
            :style="mobileComposer ? { '--draft-viewport-limit': draftViewportLimit } : undefined"
          >
            <textarea
              v-model="input"
              :aria-label="tr('ai.aiChatView.xiaoXiContent')"
              :placeholder="tr(compact ? 'ai.aiChatView.messagePlaceholder' : 'ai.aiChatView.inputXiaoXiCtrlEnterFaSong')"
              :disabled="loading || conversationFailed || stopping"
              :readonly="!!uploadProgress || compacting || submittingCompaction || inputSubmitting || inputUncertain"
              aria-autocomplete="list"
              :aria-controls="commandMenuOpen ? commandListId : undefined"
              :aria-activedescendant="commandMenuOpen ? `${commandListId}-${selectedCommand}` : undefined"
              @focus="draftFocused = true"
              @blur="draftFocused = false"
              maxlength="64000"
              :rows="embedded ? 3 : 1"
              @keydown="keydown"
              @paste="pasteFiles"
            />
          </div>
          <div class="composer-toolbar">
            <input
              v-if="consoleRuntime.showAIImageAttachments"
              ref="filePicker"
              type="file"
              multiple
              hidden
              @change="chooseFiles"
            />
            <AppDropdown v-if="consoleRuntime.showAIImageAttachments || workspaceContextOptions"
              side="top"
              align="start"
              :disabled="!canOpenAttachments"
            >
              <template #trigger="{ trigger }">
                <el-button v-bind="trigger"
                  circle
                  class="attachment-control"
                  :disabled="!canOpenAttachments"
                  :aria-label="tr('ai.aiChatView.tianJiaFuJian')"
                  :title="tr('ai.aiChatView.tianJiaFuJian')"
                >
                  <AppIcon name="plus" :size="16" />
                </el-button>
              </template>
              <AppDropdownItem v-if="consoleRuntime.showAIImageAttachments" :disabled="!canAddFiles" @click="filePicker?.click()">
                {{ tr('files.personalFilePane.shangChuanFile') }}
              </AppDropdownItem>
              <AppDropdownItem v-if="consoleRuntime.showAIImageAttachments" :disabled="!canAddFiles" @click="openLibrary">
                {{ tr('ai.library.title') }}
              </AppDropdownItem>
              <AppDropdownItem v-if="supportsPrivateInputs" :disabled="!canAddPrivate" @click="privateInputs?.open()">
                {{ tr('ai.private.title') }}
              </AppDropdownItem>
              <template v-if="workspaceContextOptions">
                <AppDropdownItem divided role="menuitemcheckbox" @click="emit('toggleWorkspaceContext', 'target')"
                  :aria-checked="workspaceContextOptions.target" :disabled="!canEditContext">
                  {{ tr('ai.aiChatView.ziDongFuShangCurrentMuBiao') }}
                  <AppIcon v-if="workspaceContextOptions.target" name="check" :size="14" />
                </AppDropdownItem>
                <AppDropdownItem role="menuitemcheckbox" @click="emit('toggleWorkspaceContext', 'selection')"
                  :aria-checked="workspaceContextOptions.selection" :disabled="!canEditContext">
                  {{ tr('ai.aiChatView.ziDongFuShangXuanQu') }}
                  <AppIcon v-if="workspaceContextOptions.selection" name="check" :size="14" />
                </AppDropdownItem>
              </template>
            </AppDropdown>
            <div v-if="!diagnostic" class="mode-slot" :class="{ pending: modeUnknown }">
              <AIExecutionMode
                :key="current?.id ?? 'draft'"
                :mode="executionMode"
                :next-turn="!modeUnknown && !!runningTurn?.execution_mode && runningTurn.execution_mode !== executionMode"
                :disabled="modeUnknown || !consoleRuntime.showAIModeControls || modeChanging || (sending && !runningTurn) || (current && current.tool_version < 3)"
                @change="chooseMode"
              />
              <button v-if="modeUnknown" type="button" class="mode-status" :title="modeStatus"
                :aria-label="modeStatus" :disabled="!modeReadFailed" @click="refreshExecution">
                <AppIcon :name="modeReadFailed ? 'refresh' : 'more'" :size="16" />
                <span>{{ modeReadFailed ? tr('ai.aiChatView.retry') : tr('common.collectionState.loading') }}</span>
              </button>
            </div>
            <AIInputMode
              v-if="consoleRuntime.showAIModeControls"
              :mode="inputMode"
              :default-mode="inputPreferencesReady ? inputPreferences.running_input_mode : undefined"
              :disabled="inputSubmitting || inputUncertain || stopping"
              :saving="inputPreferenceSaving"
              :save-disabled="!inputPreferencesReady"
              @change="chooseInputMode"
              @save-default="saveInputDefault"
            />
            <span class="composer-spacer" />
            <div
              ref="contextControl"
              class="context-control"
              :style="contextViewport"
              @pointerenter="enterContextDetails"
              @pointerleave="leaveContextDetails"
            >
              <button
                class="context-indicator"
                :class="{ 'near-limit': contextPercent >= 90 }"
                :aria-label="contextHeading"
                :aria-describedby="contextDetailsID"
                type="button"
                @focus="focusContextDetails"
                @blur="contextDetailsMode = undefined"
                @click="toggleContextDetails"
              >
                <svg viewBox="0 0 24 24" aria-hidden="true">
                  <circle class="context-track" cx="12" cy="12" r="8" />
                  <circle
                    v-if="contextArc > 0"
                    class="context-arc"
                    cx="12"
                    cy="12"
                    r="8"
                    pathLength="100"
                    :stroke-dasharray="`${contextArc} 100`"
                  />
                  <circle
                    v-else
                    class="context-empty-mark"
                    cx="12"
                    cy="4"
                    r="1.7"
                  />
                </svg>
              </button>
              <div v-show="contextDetailsMode" :id="contextDetailsID" class="context-details" role="tooltip">
                <span class="context-heading">{{ contextHeading }}</span>
                <template v-if="contextMaximum">
                  <span>{{ tr('ai.aiChatView.yiYongShengYu', { description: contextUnderOnePercent ? '<1%' : `${contextPercent}%`, description2: contextUnderOnePercent ? '>99%' : `${100 - contextPercent}%` }) }}</span>
                  <span>{{ tr('ai.aiChatView.yiYongTokens', { date: contextTokens.toLocaleString(locale), date2: contextMaximum.toLocaleString(locale) }) }}</span>
                </template>
                <span v-else>{{ tr('ai.aiChatView.weiConfigZuiDaShangXiaWen') }}</span>
                <div v-if="turnCacheRate || totalCacheRate" class="context-cache">
                  <span v-if="turnCacheRate">{{ tr('ai.aiChatView.benLunHuanCunReadBiLi') }} <strong>{{ turnCacheRate }}</strong></span>
                  <span v-if="totalCacheRate">{{ tr('ai.aiChatView.sessionLeiJiHuanCunReadBiLi') }} <strong>{{ totalCacheRate }}</strong></span>
                </div>
              </div>
            </div>
            <div class="composer-end">
              <ModelSettings
                :models="models"
                :compact-icon="embedded"
                :model-id="selectedModel"
                :setting="currentSetting"
                :disabled="active || compacting || submittingCompaction || inputSubmitting || hasPendingInput || missingQueuedTurn || loading"
                @model="chooseModel"
                @setting="chooseSetting"
              />
              <div class="composer-actions">
                <button
                  type="button"
                  class="send-control"
                  :class="{ 'stop-control': showStop }"
                  :disabled="composerActionDisabled"
                  :aria-label="composerActionLabel"
                  :aria-description="commandDraftDisabled ? tr('ai.command.busy') : reasoningIssue || undefined"
                  :title="showStop ? composerActionLabel : punctuation.withParentheses(composerActionLabel, 'Ctrl / ⌘ + Enter')"
                  @click="showStop ? stop() : send()"
                >
                  <span v-if="showStop" class="stop-square" />
                  <AppIcon v-else name="arrowUp" :size="21" />
                </button>
              </div>
            </div>
          </div>
        </div>
        <p v-if="commandNotice && !compacting && !decisionInputFolded" role="status" class="composer-note">
          {{ commandNotice }}
        </p>
        <p v-else-if="models.length && !decisionInputFolded" class="composer-note">
          {{ tr('ai.aiChatView.aiKeNengHuiChuCuoZhongYaoInformation') }}
        </p>
      </div>
    </div>
  </section>
</template>

<style scoped>
.assistant-message > .execution-card {
  margin-top: 14px;
}

.composer-spacer {
  flex: 1;
}
.context-control {
  position: relative;
  display: inline-grid;
  flex: none;
}
.context-indicator {
  display: inline-grid;
  place-items: center;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--oc-secondary);
  cursor: help;
}
.context-indicator svg {
  width: 16px;
  height: 16px;
}
.context-track,
.context-arc {
  fill: none;
  stroke-width: 3;
}
.context-track {
  stroke: #dadce1;
}
.context-arc {
  stroke: #707887;
  stroke-linecap: round;
  transform: rotate(-90deg);
  transform-origin: center;
}
.context-empty-mark {
  fill: #8f96a2;
}
.near-limit .context-arc {
  stroke: #d28c32;
}
.context-details {
  --context-available-width: calc(var(--context-viewport-width, 100vw) - 24px);
  position: absolute;
  z-index: 2;
  left: 50%;
  bottom: calc(100% + 8px);
  transform: translateX(clamp(
    calc(12px - var(--context-space-left, 100vw)),
    -50%,
    calc(var(--context-space-right, 100vw) - 12px - 100%)
  ));
  box-sizing: border-box;
  display: grid;
  gap: 5px;
  width: max-content;
  min-width: min(232px, var(--context-available-width));
  max-width: min(280px, var(--context-available-width));
  padding: 12px 16px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-dialog);
  background: color-mix(in srgb, var(--oc-surface) 88%, var(--oc-hover));
  color: var(--oc-text);
  box-shadow: 0 5px 20px rgb(0 0 0 / 14%);
  font: inherit;
  font-size: 14px;
  line-height: 1.45;
  text-align: center;
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}
.context-details::after {
  position: absolute;
  inset-inline: 0;
  inset-block-start: 100%;
  height: 8px;
  content: '';
}
.context-heading,
.context-cache {
  color: var(--oc-secondary);
}
.context-heading {
  font-size: 13px;
}
.context-cache {
  display: grid;
  gap: 3px;
  margin-top: 3px;
  font-size: 12px;
}
.context-cache strong {
  color: var(--oc-text);
  font-weight: 600;
}
.attachment-control.el-button {
  border: 0;
  background: transparent;
  color: var(--oc-secondary);
}
.attachment-control.el-button:disabled {
  color: #bfc3cc;
}
.send-control {
  display: grid;
  place-items: center;
  flex-shrink: 0;
  width: 36px;
  height: 36px;
  padding: 0;
  border: 2px solid transparent;
  border-radius: 50%;
  background-color: color-mix(in srgb, #8752ed var(--wallpaper-strong, 100%), transparent);
  background-clip: padding-box;
  color: color-mix(in srgb, #fff var(--wallpaper-accent-ink, 100%), var(--oc-text));
  cursor: pointer;
  transition: background 0.15s;
}
.send-control:hover {
  background-color: color-mix(in srgb, #7440d9 var(--wallpaper-strong, 100%), transparent);
}
.send-control:disabled {
  background-color: color-mix(in srgb, #e6e7ec var(--wallpaper-strong, 100%), transparent);
  color: #a4a7b1;
  cursor: default;
}
.stop-control {
  background-color: color-mix(in srgb, #252832 var(--wallpaper-strong, 100%), transparent);
}
.stop-control:hover {
  background-color: color-mix(in srgb, #424650 var(--wallpaper-strong, 100%), transparent);
}
.stop-square {
  width: 12px;
  height: 12px;
  border-radius: 2px;
  background: currentColor;
}
.message-images,.pending-files {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-top: 8px;
}
.message-images a:not(.file-chip) { max-width: min(240px, 100%); }
.message-images img {
  display: block;
  max-width: 100%;
  max-height: 180px;
  border-radius: 8px;
}
.pending-files { gap: 14px; padding: 6px; margin: 0 0 8px; max-height: min(150px, 20dvh); overflow: auto; }
.file-chip {
  display: flex;
  align-items: center;
  gap: 7px;
  color: var(--oc-secondary);
  font-size: 13px;
  max-width: min(330px, 100%);
  box-sizing: border-box;
  background: var(--oc-surface);
  border: 1px solid var(--oc-border);
  border-radius: 9px;
  padding: 6px 8px;
  text-decoration: none;
}
.file-chip bdi { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.file-chip > :is(svg,small,button) { flex-shrink: 0; }
.draft-file-details {
  display: grid;
  min-width: 0;
}
.draft-file-details bdi { color: var(--oc-text); font-weight: 500; }
.draft-file-details small { font-size: 12px; color: var(--oc-muted); }
.draft-file-icon {
  position: relative;
  flex: none;
  width: 32px;
  height: 38px;
  color: #303030;
}
.draft-paper {
  display: block;
  width: 100%;
  height: 100%;
  fill: #f3f3f3;
  stroke: #888;
  stroke-width: 1.5;
  stroke-linejoin: round;
}
.draft-paper path + path { fill: #d9d9d9; }
.upload-ring {
  position: absolute;
  width: 18px;
  height: 18px;
  left: 7px;
  top: 13px;
  fill: none;
  stroke: currentColor;
  stroke-width: 4;
  stroke-linecap: round;
  transform: rotate(-90deg);
}
.upload-track { opacity: .2; }
@media (prefers-reduced-motion: no-preference) {
  .upload-ring circle { transition: stroke-dasharray 180ms linear; }
}
.pending-image .draft-file-icon {
  position: absolute;
  inset: 0;
  margin: auto;
}
.pending-image {
  position: relative;
  border-radius: 10px;
}
.pending-image img {
  display: block;
  width: 80px;
  height: 80px;
  object-fit: cover;
  border-radius: inherit;
}
.pending-image::after {
  content: '';
  position: absolute;
  inset: 0;
  border: 1px solid color-mix(in srgb, var(--oc-text) 18%, transparent);
  border-radius: inherit;
  pointer-events: none;
}
.pending-image:focus-within::after {
  background: rgb(0 0 0 / 6%);
}
.pending-image button {
  position: absolute;
  z-index: 1;
  top: -5px;
  right: -5px;
  display: grid;
  place-items: center;
  width: 18px;
  height: 18px;
  padding: 0;
  border: 0;
  background: #858585;
  color: white;
  border-radius: 50%;
  cursor: pointer;
}
.pending-image button:hover {
  background: #606060;
}
.pending-image button:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 2px;
}
@media (hover: hover) and (pointer: fine) {
  .pending-image:not(.uploading):not(:hover):not(:focus-within) button {
    opacity: 0;
    pointer-events: none;
  }
  .pending-image:hover::after {
    background: rgb(0 0 0 / 6%);
  }
}
@media (any-pointer: coarse) {
  .pending-image button {
    width: 26px;
    height: 26px;
  }
}
.file-chip button { display: grid; place-items: center; width: 24px; height: 24px; border-radius: 5px; border: none; background: transparent; color: inherit; cursor: pointer; }
.file-chip button:hover:enabled,a.file-chip:hover { color: var(--oc-primary); background: var(--oc-hover); }
.file-chip button:disabled { opacity: .4; cursor: default; }
.deleted-file { color: var(--oc-muted); font-size: 12px; }
.file-drop {
  position: absolute;
  z-index: 10;
  inset: 12px;
  border: 2px dashed var(--oc-primary);
  border-radius: var(--oc-radius-dialog);
  background: color-mix(in srgb, var(--oc-surface) 94%, transparent);
  color: var(--oc-primary);
  pointer-events: none;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
}
.ai-workbench {
  position: relative;
  display: flex;
  height: 100%;
  min-height: 0;
  overflow: hidden;
  background: var(--oc-surface);
}
.chat-history {
  width: var(--ai-history-width, 232px);
  flex-shrink: 0;
  padding: 18px 12px;
  display: flex;
  flex-direction: column;
  gap: 14px;
  border-right: 1px solid var(--oc-border);
  background: #fafbfd;
  transition: margin-inline-start var(--oc-sidebar-motion), visibility 0s;
}
.chat-history.is-closed {
  visibility: hidden;
  transition-delay: 0s, var(--oc-sidebar-duration);
}
.ai-workbench:not(.history-overlay) .chat-history.is-closed {
  margin-inline-start: calc(0px - var(--ai-history-width));
}
.history-overlay .chat-history {
  transition-property: transform, visibility;
}
.history-overlay .chat-history.is-closed {
  transform: translateX(-100%);
}
.history-heading {
  display: grid;
  gap: 2px;
}
:is(.new-chat-row,.library-button) {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 9px;
  min-height: 36px;
  padding: 0 10px;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-text);
  font: inherit;
  font-size: 13px;
  font-weight: 500;
  text-align: left;
  cursor: pointer;
}
:is(.new-chat-row,.library-button):hover:not(:disabled) {
  background: var(--oc-hover);
}
.new-chat-row:disabled {
  color: var(--oc-muted);
  cursor: default;
}
.chat-icon-button {
  display: grid;
  place-items: center;
  flex: 0 0 auto;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  cursor: pointer;
}
.chat-icon-button:hover:not(:disabled) {
  color: var(--oc-text);
  background: var(--oc-hover);
}
.chat-icon-button:disabled {
  opacity: 0.4;
  cursor: default;
}
.history-list {
  flex: 1;
  overflow-y: auto;
}
.history-archive-toggle {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 7px 10px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  font-size: 13px;
  text-align: left;
  cursor: pointer;
}
.history-archive-toggle:hover:not(:disabled) {
  background: var(--oc-hover);
}
.history-archive-toggle:disabled {
  opacity: 0.5;
  cursor: default;
}
.history-row {
  --history-more-width: 28px;
  position: relative;
  display: flex;
  align-items: center;
  min-height: 36px;
  margin-bottom: 2px;
  border-radius: 7px;
}
.history-row:hover,
.history-row:focus-within,
.history-row.menu-open {
  background: var(--oc-hover);
}
.history-row.selected {
  background: var(--oc-selected);
}
.history-item {
  flex: 1;
  min-width: 0;
  height: 36px;
  padding: 0 10px;
  border: 0;
  text-align: left;
  background: transparent;
  color: var(--oc-text);
  cursor: pointer;
}
.history-title {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 13px;
}
.history-more {
  display: grid;
  place-items: center;
  width: var(--history-more-width);
  height: 28px;
  margin-right: 4px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  color: var(--oc-secondary);
  background: transparent;
  cursor: pointer;
}
.history-more:hover {
  background: var(--oc-border);
}
@media (hover: hover) {
  .history-menu {
    position: absolute;
    inset-inline-end: 0;
    opacity: 0;
    pointer-events: none;
  }
  .history-title {
    container-type: inline-size;
    mask-image: linear-gradient(
      to right,
      black calc(100% - var(--history-more-width) - 8px),
      transparent calc(100% - var(--history-more-width) + 4px)
    );
    mask-size: calc(100% + var(--history-more-width) + 8px) 100%;
    mask-position: left;
    mask-repeat: no-repeat;
  }
  .history-row:is(:hover, :has(:focus-visible), .menu-open) .history-menu {
    opacity: 1;
    pointer-events: auto;
  }
  .history-row:is(:hover, :has(:focus-visible), .menu-open) .history-title {
    mask-position: right;
    text-overflow: clip;
  }
  .history-row:is(:hover, :has(:focus-visible), .menu-open) .history-title-text {
    --history-scroll-end: min(0px, calc(100cqi - 100% - var(--history-more-width) - 8px));
    display: block;
    width: max-content;
    transform: translateX(var(--history-scroll-end));
  }
}
@media (hover: hover) and (prefers-reduced-motion: no-preference) {
  .history-menu {
    transition: opacity 120ms ease-out;
  }
  .history-title {
    transition: mask-position 120ms ease-out;
  }
  .history-row:is(:hover, :has(:focus-visible), .menu-open) .history-title-text {
    animation:
      history-title-cruise var(--history-cruise-time, 0s) linear 500ms both,
      history-title-brake 500ms cubic-bezier(0.33333, 0.66667, 0.66667, 1)
        calc(500ms + var(--history-cruise-time, 0s)) forwards;
  }
}
@keyframes history-title-cruise {
  from {
    transform: translateX(0);
  }
  to {
    transform: translateX(var(--history-cruise-offset, 0px));
  }
}
@keyframes history-title-brake {
  from {
    transform: translateX(var(--history-cruise-offset, 0px));
  }
  to {
    transform: translateX(var(--history-scroll-end));
  }
}
@media (hover: none) {
  .history-item {
    height: auto;
    min-height: 36px;
  }
  .history-title {
    white-space: normal;
    overflow-wrap: anywhere;
    line-height: 1.5;
  }
}
.history-empty {
  font-size: 11px;
  color: var(--oc-muted);
}
.history-empty {
  font-size: 11px;
  color: var(--oc-muted);
}
.history-empty {
  text-align: center;
}
.chat-main {
  position: relative;
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.ai-workbench:not(.embedded) {
  height: min(100%, var(--ai-visual-height, 100%));
}
.ai-workbench:not(.embedded) .chat-main {
  --ai-content-inset: 32px;
}
.chat-toolbar {
  display: flex;
  align-items: center;
}
.chat-toolbar:not(.copilot-toolbar) .embedded-chat-actions {
  padding: 0 8px;
}
.new-chat-shortcut {
  margin-inline-start: 2px;
  overflow: clip;
  transition: opacity var(--oc-sidebar-fade);
}
.new-chat-shortcut[inert] {
  opacity: 0;
}
.chat-heading {
  min-width: 0;
  display: flex;
  gap: 8px;
  align-items: center;
  overflow: hidden;
}
.chat-heading > span {
  flex-shrink: 0;
  font-size: 12px;
  color: var(--oc-secondary);
  white-space: nowrap;
}
.conversation-name {
  min-width: 0;
  color: var(--oc-text);
  overflow: hidden;
  font-size: 14px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.chat-toolbar:not(.copilot-toolbar) .conversation-name {
  padding-left: 14px;
  border-left: 1px solid var(--oc-border);
}
@media (width > 900px) {
  .chat-toolbar:not(.copilot-toolbar) .embedded-chat-actions {
    /* Follow the history edge until the two toolbar buttons need the space. */
    width: 0;
    min-width: max-content;
    transition: width var(--oc-sidebar-motion);
  }
  .chat-toolbar.docked-history .embedded-chat-actions {
    width: var(--ai-history-width);
  }
  .chat-toolbar:not(.copilot-toolbar) .chat-heading {
    /* The history border occupies the last pixel inside the panel. */
    margin-inline-start: -1px;
  }
}
.chat-scroll {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
}
.chat-empty {
  min-height: 100%;
  padding: 70px 24px 40px;
  text-align: center;
  color: var(--oc-secondary);
}
.assistant-mark {
  width: 44px;
}
.chat-empty h1 {
  margin: 24px 0 14px;
  font-size: 23px;
  font-weight: 500;
  color: var(--oc-text);
}
.chat-empty p,
.chat-empty a {
  font-size: 13px;
}
.capability-note {
  color: var(--oc-muted);
}
.chat-thread {
  max-width: 900px;
  margin: 0 auto;
  padding: 28px 36px;
}
.ai-workbench:not(.embedded) .chat-thread {
  padding-inline: var(--ai-content-inset);
}
.turn,
.manual-compaction-turn {
  margin-bottom: 36px;
}
.manual-compaction-turn {
  display: grid;
  gap: 14px;
}
.compaction-duration {
  color: var(--oc-muted);
  font-size: 13px;
  line-height: 1.8;
}
.message {
  margin-bottom: 26px;
}
.execution-notice {
  margin: 0 0 26px;
  color: var(--oc-secondary);
  font-size: 12px;
  line-height: 1.7;
  overflow-wrap: anywhere;
}
.assistant-message {
  padding-left: 4px;
}
html.personal-page-wallpaper .assistant-message {
  padding: 14px 16px;
  border-radius: var(--oc-radius-dialog);
  background-color: var(--wallpaper-reading-surface);
}

html.personal-page-wallpaper .composer {
  background-color: var(--wallpaper-control-surface);
}

.assistant-content {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.turn-error {
  color: var(--el-color-danger);
  font-size: 12px;
}
.message-footer {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 6px;
  color: var(--oc-muted);
  font-size: 11px;
}
@media (hover: hover) and (pointer: fine) {
  .assistant-message:not(:hover):not(:focus-within) .reply-copy-control:not(.copy-feedback) {
    opacity: 0;
  }
}
.composer-area {
  width: 100%;
  max-width: 900px;
  padding: 12px 32px 8px;
  margin: 0 auto;
}
.ai-workbench:not(.embedded) .composer-area {
  position: relative;
  inset-inline-end: calc(var(--ai-scrollbar-width, 0px) / 2);
  width: calc(100% - var(--ai-scrollbar-width, 0px));
  padding-block-start: 0;
}
@supports (backdrop-filter: blur(1px)) or (-webkit-backdrop-filter: blur(1px)) {
  @media (forced-colors: none) {
    .chat-with-composer-overlap > .chat-scroll {
      /* Extend the scrollport behind the composer and reserve the same space at the end. */
      margin-block-end: calc(-1 * var(--ai-composer-height, 0px));
      padding-block-end: var(--ai-composer-height, 0px);
      scroll-padding-block-end: var(--ai-composer-height, 0px);
      /* Keep the existing fade across the width and cut only below the composer. */
      clip-path: inset(0 0 var(--ai-composer-bottom-inset, var(--ai-composer-height, 0px)));
      mask-image: linear-gradient(to bottom, #000 calc(100% - var(--ai-composer-height, 0px)),
        rgb(0 0 0 / 60%) calc(100% - var(--ai-composer-height, 0px) + 18px), transparent);
    }
    .chat-with-composer-overlap > .composer-area .composer {
      --ai-composer-tint: min(var(--wallpaper-strong, 100%), 85%);
      background-color: color-mix(in srgb, var(--wallpaper-paper, var(--oc-surface)) var(--ai-composer-tint), transparent);
      z-index: 0;
    }
    .chat-with-composer-overlap .composer::before {
      position: absolute;
      z-index: -1;
      inset: 0;
      border-radius: inherit;
      content: '';
      pointer-events: none;
      -webkit-backdrop-filter: blur(9px);
      backdrop-filter: blur(9px);
    }
  }
}
.running-input-area {
  width: 100%;
  max-width: 900px;
  padding: 10px 32px 0;
  margin: 0 auto;
}
.composer-area > .el-alert {
  margin-bottom: 10px;
}
.composer-area:has(.pending-decisions),
.pending-decisions {
  display: flex;
  flex-direction: column;
  min-height: 0;
}
.pending-decisions {
  margin-bottom: 8px;
}
.room-for-review {
  --approval-max-height: min(68dvh, 540px);
}
.approval-queue {
  display: flex;
  align-items: center;
  gap: 3px;
  margin-inline-end: auto;
  color: var(--oc-muted);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}
.approval-queue button {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: var(--oc-radius-control);
  color: var(--oc-secondary);
  background: transparent;
  cursor: pointer;
}
.approval-queue button:hover:not(:disabled) {
  background: var(--oc-hover);
}
.approval-queue button:disabled {
  opacity: .35;
  cursor: default;
}
.next-request {
  transform: rotate(180deg);
}
.mode-slot {
  position: relative;
  display: flex;
  flex: none;
}
.mode-slot.pending :deep(.execution-mode) {
  visibility: hidden;
}
.mode-status {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 0 5px;
  border: 0;
  border-radius: var(--oc-radius-control);
  color: var(--oc-secondary);
  background: transparent;
  font: inherit;
  font-size: 12px;
}
.mode-status span {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.mode-status:not(:disabled) {
  cursor: pointer;
  text-decoration: underline;
}
.composer-note {
  margin: 9px 0 0;
  text-align: center;
  font-size: 11px;
  color: var(--oc-muted);
}
.composer {
  position: relative;
  container-name: ai-composer;
  container-type: inline-size;
  border: 1px solid var(--oc-border);
  border-radius: 18px;
  padding: 14px;
  box-shadow: 0 2px 8px #25324706;
}
.chat-command-menu {
  position: absolute;
  z-index: 5;
  inset-inline: -1px;
  inset-block-end: calc(100% + 4px);
  max-height: min(32dvh, 280px);
  overflow-y: auto;
  overscroll-behavior: contain;
  padding: 4px;
  border: 1px solid var(--oc-border);
  border-radius: 14px;
  background: var(--wallpaper-paper, var(--oc-surface));
  box-shadow: 0 4px 16px #0002;
}
.chat-command-menu button {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 8px 10px;
  border: 0;
  border-radius: 10px;
  text-align: start;
  font: inherit;
  color: var(--oc-text);
  background: transparent;
  cursor: pointer;
}
.chat-command-menu button[aria-selected="true"] {
  background: var(--wallpaper-selected, var(--oc-selected));
}
.chat-command-menu button:disabled {
  color: var(--oc-muted);
  cursor: not-allowed;
}
.chat-command-menu :is(svg, strong) {
  flex-shrink: 0;
}
.chat-command-menu span {
  min-width: 0;
  overflow-wrap: anywhere;
  font-size: 12px;
  color: var(--oc-secondary);
}
.composer:focus-within {
  border-color: #98b5e0;
}
.composer textarea {
  width: 100%;
  min-height: 60px;
  max-height: 200px;
  resize: none;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--oc-text);
  font-size: 14px;
  line-height: 1.7;
}
.composer-draft {
  display: contents;
}
.composer-draft.auto-size {
  display: grid;
  grid-template: minmax(0, auto) / minmax(0, 1fr);
  font-size: 14px;
  line-height: 1.7;
  max-height: calc(3lh + 4px);
}
.composer-draft.mobile-draft {
  font-size: 16px;
  max-height: clamp(calc(1lh + 4px), min(25dvh, var(--draft-viewport-limit, 25dvh)), calc(5lh + 4px));
}
.composer-draft.auto-size > textarea,
.composer-draft.auto-size::after {
  grid-area: 1 / 1;
  box-sizing: border-box;
  min-width: 0;
  max-height: inherit;
  padding: 2px;
  font: inherit;
  white-space: pre-wrap;
  overflow-wrap: break-word;
}
.composer-draft.auto-size > textarea {
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior-y: contain;
}
.composer-draft.auto-size::after {
  /* The space preserves a new last line before the user types on it. */
  content: attr(data-draft) ' ';
  visibility: hidden;
  overflow: hidden;
  pointer-events: none;
}
.composer-toolbar {
  display: flex;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 8px;
}
.composer-end {
  display: flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  margin-left: auto;
}
.composer-actions {
  display: flex;
  flex-shrink: 0;
}
.composer-toolbar > :deep(.app-dropdown),
.composer-toolbar :deep(.input-mode-trigger) {
  flex-shrink: 0;
}
.composer-toolbar :deep(.model-name) {
  min-width: 0;
}
.composer-spacer {
  min-width: 0;
}

@container ai-composer (max-width: 680px) {
  .composer-toolbar {
    gap: 4px;
  }
  .composer-toolbar :deep(.execution-mode-chevron),
  .composer-toolbar :deep(.current-setting.provider-default) {
    display: none;
  }
  .composer-toolbar :deep(.execution-mode) {
    justify-content: center;
    padding: 5px;
  }
  .composer-toolbar :deep(.model-trigger) {
    max-width: 200px;
    padding: 6px 4px;
    gap: 4px;
  }
  .composer-spacer {
    flex: 1 1 0;
  }
}
@container ai-composer (max-width: 480px) {
  .mode-status span,
  .composer-toolbar :deep(.execution-mode-copy),
  .composer-toolbar :deep(.current-setting) {
    display: none;
  }
  .composer-toolbar :deep(.model-trigger) {
    max-width: 180px;
  }
  .send-control {
    width: 32px;
    height: 32px;
  }
}
@container ai-composer (max-width: 420px) {
  .composer-toolbar :deep(.input-mode-copy),
  .composer-toolbar :deep(.input-mode-chevron) {
    display: none;
  }
  .composer-toolbar :deep(.input-mode-trigger) {
    justify-content: center;
    padding: 5px;
  }
}
@container ai-composer (max-width: 260px) {
  .composer-toolbar {
    flex-wrap: wrap;
  }
  .composer-spacer {
    display: none;
  }
}

.embedded {
  position: relative;
  --ai-user-max-width: 100%;
  --ai-user-padding: 9px 12px;
}
.copilot-toolbar {
  gap: 8px;
}
.copilot-toolbar .chat-icon-button[aria-expanded="true"] {
  color: var(--oc-primary);
  background: var(--oc-hover);
}
.copilot-toolbar .chat-heading {
  gap: 6px;
}
.copilot-toolbar .conversation-name {
  font-size: 12px;
}
.embedded-chat-actions {
  display: flex;
  flex-shrink: 0;
}
.embedded .chat-history {
  position: absolute;
  z-index: 3;
  inset: 0;
  width: 100%;
  padding: 12px;
  border-right: 0;
  background: var(--oc-surface);
}
.embedded .chat-thread {
  padding: 18px 12px;
}
.embedded .chat-empty {
  padding: 38px 14px 24px;
}
.embedded .chat-empty h1 {
  font-size: 17px;
}
.embedded .composer-area,
.embedded .running-input-area {
  padding: 8px 10px;
}
.embedded .composer {
  padding: 10px;
  border-radius: 12px;
}
.embedded .composer-toolbar {
  justify-content: flex-start;
  gap: 4px;
}
.embedded .composer-end :deep(.model-trigger) {
  background: transparent;
}
@container ai-composer (max-width: 380px) {
  .embedded .composer-end :deep(.model-trigger) {
    flex: 0 0 auto;
    justify-content: center;
    width: 30px;
    height: 30px;
  }
  .embedded .composer-end :deep(.model-trigger > :not(.compact-model-icon)) {
    display: none;
  }
  .embedded .composer-end :deep(.compact-model-icon) {
    display: block;
  }
}
.workspace-context-error {
  margin: 0 0 6px;
  color: var(--el-color-danger);
  font-size: 12px;
}
.embedded .composer textarea {
  min-height: 50px;
  font-size: 13px;
}
.embedded .composer-note {
  margin-top: 6px;
  font-size: 10px;
}
.embedded .message-footer {
  gap: 8px;
}

@media (max-width: 1000px) {
  .ai-workbench:not(.embedded) .chat-main {
    --ai-content-inset: 18px;
  }
  .chat-thread {
    padding: 24px;
  }
  .composer-area {
    padding: 12px 18px;
  }
  .running-input-area {
    padding: 10px 18px 0;
  }
}
@media (max-width: 900px) {
  .ai-workbench:not(.embedded) .chat-main {
    --ai-content-inset: 12px;
  }
  .history-backdrop {
    position: absolute;
    inset: 0;
    z-index: 9;
    border: 0;
    background: rgb(15 23 42 / 35%);
    touch-action: none;
    opacity: 0;
    visibility: hidden;
    transition: opacity var(--oc-sidebar-fade), visibility 0s linear var(--oc-sidebar-duration);
  }
  .history-backdrop.is-open {
    opacity: 1;
    visibility: visible;
    transition-delay: 0s;
  }
  .ai-workbench:not(.embedded) .chat-history {
    position: absolute;
    inset: 0 auto 0 0;
    z-index: 10;
    width: min(320px, calc(100% - 32px));
    padding: 12px 16px calc(16px + env(safe-area-inset-bottom));
    background: var(--oc-surface);
    box-shadow: 8px 0 32px rgb(15 23 42 / calc(0.12 * var(--drawer-shadow-strength, 1)));
  }
  .ai-workbench:not(.embedded) .chat-history.is-closed {
    --drawer-shadow-strength: 0;
  }
  .chat-history {
    min-height: 0;
  }
  .history-list {
    min-height: 0;
    overscroll-behavior: contain;
  }
  .history-row {
    --history-more-width: 40px;
  }
  .history-item {
    height: auto;
    min-height: 44px;
    padding-top: 10px;
    padding-bottom: 10px;
  }
  .history-more,
  .history-archive-toggle {
    min-width: 40px;
    min-height: 44px;
  }
  .chat-toolbar:not(.copilot-toolbar) .embedded-chat-actions {
    padding: 0 2px;
  }
  #ai-history-toggle {
    display: flex;
    width: auto;
    gap: 6px;
    padding: 0 8px;
    font-size: 14px;
    white-space: nowrap;
  }
  .chat-toolbar:not(.copilot-toolbar) .conversation-name {
    padding-left: 8px;
  }
  :is(.new-chat-row,.library-button) {
    min-height: 44px;
  }
  .chat-icon-button {
    width: 44px;
    height: 44px;
  }
  .chat-scroll {
    overscroll-behavior: contain;
  }
  .ai-workbench:not(.embedded) .chat-scroll {
    overscroll-behavior-x: auto;
  }
  .chat-thread {
    padding: 20px 14px;
  }
  .composer-area {
    padding: 10px 12px calc(8px + env(safe-area-inset-bottom));
  }
  .running-input-area {
    padding: 8px 12px 0;
  }
  .composer {
    padding: 12px;
  }
  .composer textarea {
    font-size: 16px;
  }
  .composer-toolbar {
    gap: 4px;
    flex-wrap: wrap;
  }
  .send-control {
    width: 40px;
    height: 40px;
    border-width: 4px;
  }
  .chat-empty {
    padding: 42px 18px 24px;
  }
  .chat-empty h1 {
    font-size: 18px;
  }
  .turn-error {
    overflow-wrap: anywhere;
  }
  .message-images img {
    max-width: 100%;
  }
}
.approval-input-actions { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
</style>
