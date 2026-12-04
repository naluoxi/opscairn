<script setup lang="ts">
import { tr } from '@/i18n'
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { aiApi, type AIFileChange } from '@/apis/ai'
import { fileChangeAssetLabel } from '@/ai/fileChanges'
import {
  createFileUndoController,
  fileUndoMessage,
  fileUndoPending,
  type FileUndoState,
} from '@/ai/fileUndo'
import AIFileDiff from './AIFileDiff.vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ changes: AIFileChange[]; conversationId?: string; actorId?: string }>()
const emit = defineEmits<{ accessDenied: [cause: unknown, conversation: string] }>()
const opened = ref(new Set<string>())
const undoOpened = ref(new Set<string>())
const undoStates = ref<Record<string, FileUndoState>>({})
const mounted = ref(false)
const canOperate = ref(false)
let ownerConversation = props.conversationId
let ownerActor = props.actorId

function storage() {
  try {
    return typeof window === 'undefined' ? undefined : window.sessionStorage
  } catch {
    return undefined
  }
}

const undo = createFileUndoController({
  api: aiApi,
  storage: storage(),
  active: () => mounted.value && canOperate.value,
  changed(source, state) {
    const next = { ...undoStates.value }
    if (state) next[source] = state
    else delete next[source]
    undoStates.value = next
  },
  denied: (cause, conversation) => emit('accessDenied', cause, conversation),
  async recover(conversation, source, signal) {
    const turns = await aiApi.turns(conversation, signal)
    return turns.flatMap(turn => turn.file_changes ?? [])
      .find(change => change.operation_id === source)?.undo
  },
})

watch(() => [props.actorId, props.conversationId] as const, ([actor, conversation]) => {
  if (conversation !== ownerConversation) {
    ownerConversation = conversation
    ownerActor = actor
  } else if (!ownerActor && actor) ownerActor = actor
  canOperate.value = !!actor && actor === ownerActor
  undo.scope(canOperate.value ? actor : undefined, conversation)
  undoOpened.value.clear()
  if (canOperate.value) undo.synchronize(props.changes)
}, { immediate: true, flush: 'sync' })
watch(() => props.changes, changes => {
  if (canOperate.value) undo.synchronize(changes)
}, { deep: true })
onMounted(() => {
  mounted.value = true
  if (canOperate.value) undo.synchronize(props.changes)
})
onBeforeUnmount(() => undo.dispose())

function state(change: AIFileChange) {
  return undoStates.value[change.operation_id]
}

function pending(change: AIFileChange) {
  return state(change)?.submitting || fileUndoPending(state(change)?.operation)
}

function uncertain(change: AIFileChange) {
  return state(change)?.uncertain || state(change)?.operation?.status === 'unknown'
}

function message(change: AIFileChange) {
  const current = state(change)
  if (current?.error) return current.error
  if (current?.operation?.status === 'failed') return fileUndoMessage(current.operation.code)
  if (current?.operation?.status === 'cancelled') return tr('ai.aiFileChanges.cheXiaoYiCancel')
  return ''
}

function queryAvailable(change: AIFileChange) {
  return uncertain(change) || !!message(change) && !!state(change)?.requestID
}

function toggleInverse(change: AIFileChange) {
  if (undoOpened.value.has(change.operation_id)) undoOpened.value.delete(change.operation_id)
  else {
    undoOpened.value.add(change.operation_id)
    if (!state(change)?.operation?.file_diff) void undo.query(change.operation_id)
  }
}

function toggle(operationId: string, event: Event) {
  if ((event.target as HTMLDetailsElement).open) opened.value.add(operationId)
  else opened.value.delete(operationId)
}
</script>

<template>
  <section v-if="changes.length" class="file-changes" :aria-label="tr('ai.aiFileChanges.benLunFileEdit')">
    <p class="changes-heading">{{ tr('ai.aiFileChanges.fileEdit', { count: changes.length }) }}</p>
    <details
      v-for="change in changes"
      :key="change.operation_id"
      class="file-change"
      @toggle="toggle(change.operation_id, $event)"
    >
      <summary>
        <AppIcon name="chevronDown" :size="13" class="change-chevron" />
        <span class="change-asset">{{ fileChangeAssetLabel(change, changes) }}</span>
        <span class="change-path">{{ change.path }}</span>
        <span v-if="change.net_known" class="change-counts" :aria-label="tr('ai.aiFileChanges.jingXingShuBianHua')">
          <span class="added">+{{ change.added ?? 0 }}</span>
          <span class="removed">-{{ change.removed ?? 0 }}</span>
        </span>
        <span v-else class="chain-interrupted">{{ tr('ai.aiFileChanges.versionLianZhongDuan') }}</span>
        <span v-if="conversationId && canOperate" class="undo-controls" aria-live="polite" :aria-busy="!!pending(change)">
          <span v-if="uncertain(change)" class="undo-uncertain">{{ tr('ai.aiFileChanges.unconfirmed') }}</span>
          <button
            v-else
            type="button"
            class="undo-button"
            :disabled="!actorId || !!pending(change) || !!state(change)?.querying || state(change)?.operation?.status === 'completed'"
            :aria-label="tr('ai.aiFileChanges.cheXiaoBenLunDuiDeEdit', { path: change.path })"
            :title="tr('ai.aiFileChanges.cheXiaoBenLunEdit')"
            @click.stop.prevent="undo.start(change.operation_id)"
            @keydown.stop
          >{{ state(change)?.operation?.status === 'completed' ? tr('ai.aiFileChanges.yiCheXiao') : pending(change) ? tr('ai.aiFileChanges.cheXiaoZhong') : tr('ai.aiFileChanges.cheXiao') }}</button>
          <button
            v-if="queryAvailable(change)"
            type="button"
            class="undo-button"
            :disabled="!!state(change)?.querying || !!state(change)?.submitting"
            :aria-label="tr('ai.aiFileChanges.queryDeCheXiaoResult', { path: change.path })"
            @click.stop.prevent="undo.query(change.operation_id)"
            @keydown.stop
          >{{ state(change)?.querying ? tr('ai.aiFileChanges.queryZhong') : tr('ai.aiFileChanges.query') }}</button>
        </span>
        <span v-if="message(change)" class="undo-error" role="alert">{{ message(change) }}</span>
      </summary>
      <AIFileDiff v-if="opened.has(change.operation_id)" :diff="change" :show-path="false" />
      <div
        v-if="opened.has(change.operation_id) && (state(change)?.operation?.file_diff || state(change)?.operation?.status === 'completed')"
        class="undo-result"
      >
        <button
          type="button"
          class="undo-diff-toggle"
          :aria-expanded="undoOpened.has(change.operation_id)"
          @click="toggleInverse(change)"
        >{{ tr('ai.aiFileChanges.cheXiaoChaYi') }}</button>
        <AIFileDiff
          v-if="undoOpened.has(change.operation_id) && state(change)?.operation?.file_diff"
          :diff="state(change)!.operation!.file_diff!"
          :show-path="false"
        />
        <p v-else-if="undoOpened.has(change.operation_id) && state(change)?.querying" class="undo-loading">{{ tr('ai.aiFileChanges.ongoingReadCheXiaoChaYi') }}</p>
      </div>
    </details>
  </section>
</template>

<style scoped>
.file-changes {
  min-width: 0;
  font-size: 12px;
}
.changes-heading {
  margin: 0 0 7px;
  color: var(--oc-muted);
}
.file-change + .file-change {
  margin-top: 5px;
}
summary {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 5px 8px;
  min-width: 0;
  color: var(--oc-secondary);
  line-height: 1.8;
  cursor: pointer;
  list-style: none;
}
summary::-webkit-details-marker {
  display: none;
}
.change-chevron {
  align-self: center;
  flex-shrink: 0;
  transform: rotate(-90deg);
}
.file-change[open] .change-chevron {
  transform: rotate(0);
}
.change-asset,
.chain-interrupted {
  color: var(--oc-muted);
  overflow-wrap: anywhere;
}
.change-path {
  min-width: 0;
  overflow-wrap: anywhere;
  font-family: var(--oc-mono);
}
.change-counts {
  display: inline-flex;
  gap: 6px;
  margin-left: auto;
  font-family: var(--oc-mono);
}
.added {
  color: var(--el-color-success);
}
.removed {
  color: var(--el-color-danger);
}
.chain-interrupted {
  margin-left: auto;
}
.undo-controls {
  display: inline-flex;
  align-items: center;
  flex-shrink: 0;
  gap: 6px;
}
.undo-button {
  padding: 1px 7px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-text);
  font: inherit;
  font-size: 11px;
  cursor: pointer;
}
.undo-button:hover:enabled {
  background: var(--oc-button-hover-bg);
}
.undo-button:disabled {
  cursor: default;
  opacity: 0.55;
}
.undo-uncertain {
  color: var(--el-color-warning);
}
.undo-error {
  flex-basis: 100%;
  color: var(--el-color-danger);
  font-size: 11px;
}
.undo-result {
  margin-top: 8px;
}
.undo-diff-toggle {
  margin-bottom: 7px;
  padding: 0;
  border: 0;
  color: var(--oc-muted);
  background: transparent;
  font: inherit;
  cursor: pointer;
}
.undo-loading {
  color: var(--oc-muted);
}
</style>
