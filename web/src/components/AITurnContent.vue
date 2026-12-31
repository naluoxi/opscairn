<script setup lang="ts">
import { tr } from '@/i18n'
import { bytes } from '@/apis/monitoring'
import { computed, ref } from 'vue'
import type { AIWebSource, AITurn, ExecutionApproval } from '@/apis/ai'
import { activitySegments, turnDuration, turnTimeline } from '@/ai/activity'
import { credentialDownloadURL, turnCredentialArtifacts } from '@/ai/credentialArtifact'
import { turnFileChanges } from '@/ai/fileChanges'
import { turnWorkspaceFiles } from '@/ai/workspaceTools'
import { workspaceDownloadURL } from '@/consoleRuntime'
import { turnMemoryChanges } from '@/ai/memoryChanges'
import { turnWebSources } from '@/ai/webSources'
import { messageAnchorKey } from '@/ai/messageNavigation'
import type { ExecutionSnapshots } from '@/ai/execution'
import AIActivity from './AIActivity.vue'
import AIMessage from './AIMessage.vue'
import AIUserBubble from './AIUserBubble.vue'
import AIFileChanges from './AIFileChanges.vue'
import AIMemoryChanges from './AIMemoryChanges.vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  turn: AITurn
  webSources?: AIWebSource[]
  resourceNames: Record<string, string>
  executionProgress: ExecutionSnapshots
  toolApprovals?: ExecutionApproval[]
  pendingToolIds?: string[]
  conversationId?: string
  actorId?: string
}>()
const emit = defineEmits<{ fileAccessDenied: [cause: unknown, conversation: string] }>()
const activity = computed(() => activitySegments(props.turn))
const sources = computed(() => props.webSources ?? turnWebSources(props.turn))
const timeline = computed(() => turnTimeline(props.turn, activity.value))
const duration = computed(() => turnDuration(props.turn))
const processOpened = ref(props.turn.status === 'running')
const last = computed(() => activity.value[activity.value.length - 1])
const tail = computed(() => {
  const parts = props.turn.segments
  return parts?.length ? parts[parts.length - 1] : last.value
})
const phase = computed(() => {
  if (props.turn.status !== 'running') return
  if (props.turn.phase) return props.turn.phase
  if (last.value?.publicThinking) return 'reasoning'
  if (tail.value?.type === 'tool' && last.value?.tools.some(tool => tool.status === 'running')) return 'tool'
  if (tail.value?.type === 'reasoning') return 'reasoning'
  return tail.value?.type === 'text' ? 'output' : 'waiting'
})
const activeGroup = computed(() => {
  if (phase.value === 'tool' || phase.value === 'reasoning' || phase.value === 'waiting' || phase.value === 'output') {
    const group = last.value
    if (group && (group.type === 'tool' || group.type === 'thinking' || group.type === 'reasoning')) return group
  }
})
const phaseLabel = computed(() => {
  if (activeGroup.value || props.pendingToolIds?.length || last.value?.type === 'compacting') return ''
  switch (phase.value) {
    case 'waiting':
    case 'reasoning': return tr('ai.aiTurnContent.siKaoZhong')
    case 'tool': return tr('ai.aiTurnContent.ongoingExecuteGongJu')
    case 'output': return tail.value?.type === 'text' ? '' : tr('ai.aiTurnContent.ongoingHuiFu')
    default: return ''
  }
})
const artifacts = computed(() => props.turn.status === 'running' ? [] : turnCredentialArtifacts(props.turn, props.executionProgress))
const workspaceFiles = computed(() => turnWorkspaceFiles(props.turn))
const fileChanges = computed(() => turnFileChanges(props.turn))
const memoryChanges = computed(() => turnMemoryChanges(props.turn))

function userMessage(id?: string) {
  return props.turn.user_messages?.find(message => message.id === id)
}

function openProcess(event: Event) {
  if ((event.currentTarget as HTMLDetailsElement).open) processOpened.value = true
}
</script>

<template>
  <details
    v-if="timeline.process.length"
    :class="timeline.foldable ? 'turn-process' : 'live-timeline'"
    :open="!timeline.foldable"
    @toggle="openProcess"
  >
    <summary :hidden="!timeline.foldable" class="process-heading" @click="processOpened = true">
      <span>{{ duration ? tr('ai.aiTurnContent.yiYongShi', { duration }) : tr('ai.aiTurnContent.chaKanGuoCheng') }}</span>
      <AppIcon name="chevronDown" :size="15" class="process-chevron" />
    </summary>
    <div class="process-clip">
      <div v-if="!timeline.foldable || processOpened" class="process-content">
        <template v-for="segment in timeline.process" :key="segment.sourceIndex">
          <AIUserBubble
            v-if="segment.type === 'user_message' && userMessage(segment.message_id)"
            :text="userMessage(segment.message_id)!.content"
            :references="userMessage(segment.message_id)!.references"
            :data-message-anchor="messageAnchorKey(turn.id, segment.message_id)"
            :aria-label="tr('ai.aiTurnContent.niDeYinDao')"
          />
          <AIActivity
            v-else-if="segment.type !== 'text' && segment.type !== 'user_message'"
            :segment="segment"
            :resource-names="resourceNames"
            :execution-progress="executionProgress"
            :tool-approvals="toolApprovals"
            :pending-tool-ids="pendingToolIds"
            :conversation-id="conversationId"
            :active="segment === activeGroup"
            :phase="phase"
          />
          <AIMessage v-else-if="segment.type === 'text'" :content="segment.text ?? ''" />
        </template>
        <slot v-if="timeline.foldable" name="process" />
      </div>
    </div>
  </details>
  <AIMessage v-if="timeline.reply" :content="timeline.reply.text ?? ''" :sources="sources" :streaming="turn.status === 'running'" />
  <span v-if="phaseLabel" class="phase-label ai-activity-shimmer">{{ phaseLabel }}</span>
  <details v-if="!timeline.foldable && $slots.process" class="turn-process">
    <summary class="process-heading">
      <span>{{ tr('ai.aiTurnContent.shenPiJiLu') }}</span>
      <AppIcon name="chevronDown" :size="15" class="process-chevron" />
    </summary>
    <div class="process-content"><slot name="process" /></div>
  </details>
  <AIFileChanges
    :changes="fileChanges"
    :conversation-id="conversationId"
    :actor-id="actorId"
    @access-denied="(cause, conversation) => emit('fileAccessDenied', cause, conversation)"
  />
  <AIMemoryChanges :changes="memoryChanges" />
  <div v-if="conversationId && (artifacts.length || workspaceFiles.length)" class="credential-artifacts">
    <template v-for="file in workspaceFiles" :key="'workspace-' + file.id">
      <span v-if="file.deleted">{{ tr('ai.library.deleted') }}</span>
      <a v-else class="delivery" :data-delivery-id="file.id" :href="workspaceDownloadURL(conversationId, file.id)" :download="file.name"
        :aria-label="tr('ai.aiTurnContent.xiaZai', { label: file.name })" :title="file.name">
        <AppIcon name="file" :size="17" />
        <bdi>{{ file.name }}</bdi>
        <small v-if="file.size !== undefined">{{ bytes(file.size) }}</small>
        <AppIcon name="download" :size="16" />
      </a>
    </template>
    <a
      v-for="artifact in artifacts"
      :key="artifact.id"
      :href="credentialDownloadURL(conversationId, artifact.id)"
      download
    >{{ tr('ai.aiTurnContent.xiaZai', { label: artifact.label }) }}</a>
  </div>
</template>

<style scoped>
.live-timeline .process-content {
  margin-top: 0;
}
.phase-label {
  width: fit-content;
  color: var(--oc-muted);
  font-size: 13px;
  line-height: 1.8;
}
.process-heading {
  display: flex;
  align-items: center;
  gap: 9px;
  color: var(--oc-muted);
  font-size: 13px;
  line-height: 1.8;
  cursor: pointer;
  list-style: none;
}
.process-heading:hover {
  color: var(--oc-secondary);
}
.process-heading[hidden] {
  display: none;
}
.process-heading::-webkit-details-marker {
  display: none;
}
.process-chevron {
  transform: rotate(-90deg);
}
details[open] > .process-heading .process-chevron {
  transform: rotate(0);
}
.process-clip {
  display: flow-root;
  min-block-size: 0;
}
@media (prefers-reduced-motion: no-preference) {
  @supports selector(details::details-content) and (transition-behavior: allow-discrete) {
    details:has(> .process-clip)::details-content {
      display: grid;
      grid-template-rows: 0fr;
      transition: grid-template-rows 200ms ease, content-visibility 200ms allow-discrete;
    }
    details[open]:has(> .process-clip)::details-content {
      grid-template-rows: 1fr;
    }
    .process-clip {
      overflow: clip;
    }
    .turn-process:has(> .process-clip) > .process-heading .process-chevron {
      transition: transform 200ms ease;
    }
  }
}
.process-content {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 14px;
  margin-top: 14px;
}
.credential-artifacts {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 16px;
  font-size: 13px;
}
.credential-artifacts a {
  color: var(--oc-primary);
  text-decoration: none;
}
.credential-artifacts .delivery {
  display: flex;
  align-items: center;
  gap: 9px;
  box-sizing: border-box;
  max-width: min(370px, 100%);
  padding: 10px 12px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
}
.delivery bdi { color: var(--oc-text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.delivery small { color: var(--oc-secondary); }
.delivery > :not(bdi) { flex-shrink: 0; }
.delivery:hover { background: var(--oc-hover); }
.credential-artifacts a:not(.delivery):hover {
  text-decoration: underline;
}
</style>
