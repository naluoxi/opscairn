<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref, watch } from 'vue'
import AIChatView from '@/views/AIChatView.vue'
import AppIcon from './AppIcon.vue'
import ConsoleContextLink from './ConsoleContextLink.vue'
import WorkspaceSeparator from './WorkspaceSeparator.vue'
import type { PanelWidth } from '@/utils/workspacePanels'
import { createWorkspaceAttachment, type WorkspaceExcerpt, type WorkspaceSelection, type WorkspaceTarget } from '@/ai/workspaceContext'

const props = defineProps<{
  visible: boolean
  panel: PanelWidth
  overlay: boolean
  target?: WorkspaceTarget
  excerpt?: WorkspaceExcerpt
}>()
const emit = defineEmits<{ close: []; resize: [width: number]; dragging: [active: boolean] }>()
const chat = ref<InstanceType<typeof AIChatView>>()
watch(() => props.visible, visible => {
  if (visible) chat.value?.refreshConversation()
})
const targetMode = ref<'auto' | 'explicit' | 'off'>('auto')
const attachSelection = ref(true)
const pinnedExcerpt = ref<WorkspaceExcerpt>()
const selectionContext = computed(() => {
  if (!attachSelection.value) return {}
  const excerpt = pinnedExcerpt.value ?? props.excerpt
  if (!excerpt) return {}
  try {
    return { attachment: createWorkspaceAttachment(excerpt.source, excerpt.selection) }
  } catch (cause) {
    return { error: cause instanceof Error ? cause.message : tr('workspace.workspaceCopilot.cannotTianJiaXuanQu') }
  }
})
const attachTarget = computed(() => targetMode.value === 'explicit' ||
  (targetMode.value === 'auto' && !selectionContext.value.attachment && !selectionContext.value.error))
const targetAttachment = computed(() =>
  attachTarget.value && props.target ? createWorkspaceAttachment(props.target) : undefined,
)
const attachments = computed(() => {
  const target = targetAttachment.value
  const selection = selectionContext.value.attachment
  return [...(target ? [target] : []), ...(selection ? [selection] : [])]
})

function removeContext(id: string) {
  if (id === targetAttachment.value?.id) targetMode.value = 'off'
  if (id === selectionContext.value.attachment?.id) toggleContext('selection')
}
function attachExcerpt(source: WorkspaceTarget, selection: WorkspaceSelection) {
  pinnedExcerpt.value = { source, selection }
  attachSelection.value = true
}
function toggleContext(kind: 'target' | 'selection') {
  if (kind === 'target') targetMode.value = attachTarget.value ? 'off' : 'explicit'
  else {
    attachSelection.value = !attachSelection.value
    if (!attachSelection.value) pinnedExcerpt.value = undefined
  }
}
function contextSent(ids: readonly string[]) {
  const pinned = selectionContext.value.attachment
  if (pinnedExcerpt.value && pinned && ids.includes(pinned.id)) pinnedExcerpt.value = undefined
}

const conversationURL = computed(() => {
  const id = chat.value?.currentConversationId
  return id ? `/ai/${encodeURIComponent(id)}` : '/ai/new'
})
defineExpose({ attachExcerpt })
</script>

<template>
  <aside class="workspace-copilot" :class="{ overlay }" :style="{ '--workspace-panel-width': `${panel.width}px` }" :aria-label="tr('workspace.workspaceCopilot.workspaceCopilot')">
    <WorkspaceSeparator
      v-if="visible"
      side="right"
      :label="tr('workspace.workspaceCopilot.diaoZhengCopilotKuanDu')"
      controls="workspace-copilot"
      :panel="panel"
      @resize="emit('resize', $event)"
      @dragging="emit('dragging', $event)"
    />
    <div class="workspace-panel-viewport">
      <header class="copilot-header">
        <div id="workspace-copilot-tools" class="copilot-tools" />
        <ConsoleContextLink
          :to="conversationURL"
          :aria-label="tr('workspace.workspaceCopilot.zaiDuLiDuiHuaZhongOpen')"
          :title="tr('workspace.workspaceCopilot.zaiDuLiDuiHuaZhongOpen')"
        >
          <AppIcon name="arrowUp" :size="16" class="copilot-open-icon" />
        </ConsoleContextLink>
        <button type="button" :aria-label="tr('workspace.workspaceCopilot.shouQiCopilot')" :title="tr('workspace.workspaceCopilot.shouQiCopilot')" @click="emit('close')">
          <AppIcon name="close" :size="16" />
        </button>
      </header>
      <AIChatView
        ref="chat"
        embedded
        :workspace-context="attachments"
        :workspace-context-error="selectionContext.error"
        :workspace-context-options="{ target: attachTarget, selection: attachSelection }"
        @remove-workspace-context="removeContext"
        @toggle-workspace-context="toggleContext"
        @workspace-context-sent="contextSent"
      />
    </div>
  </aside>
</template>

<style scoped>
.workspace-copilot {
  --copilot-surface: rgb(from var(--oc-surface) calc(r * 0.88) calc(g * 0.88) calc(b * 0.88) / alpha);
  position: relative;
  width: var(--workspace-visible-width, var(--workspace-panel-width));
  display: flex;
  flex: 0 0 auto;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  box-sizing: border-box;
  background: var(--copilot-surface);
  color: var(--oc-text);
}
.workspace-copilot.overlay {
  position: absolute;
  inset: 0 0 0 auto;
  z-index: 8;
  box-shadow: -8px 0 24px #0004;
}
.workspace-copilot > .workspace-panel-viewport {
  /* Keep the conversation drawer below the divider and its drag target. */
  isolation: isolate;
}
.workspace-copilot :deep(.ai-workbench.embedded) {
  background: transparent;
}
.workspace-copilot :deep(.embedded .chat-history) {
  background: var(--copilot-surface);
}
.copilot-header {
  position: relative;
  display: flex;
  align-items: center;
  gap: 2px;
  min-height: 42px;
  padding: 0 8px;
  border-bottom: 1px solid transparent;
}
.copilot-header::after {
  content: '';
  position: absolute;
  inset-inline: 10px;
  bottom: -1px;
  height: 1px;
  background: var(--oc-border);
  pointer-events: none;
}
.copilot-tools {
  flex: 1;
  min-width: 0;
}
.copilot-header a,
.copilot-header button {
  display: grid;
  place-items: center;
  flex: 0 0 auto;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  color: var(--oc-muted);
  background: transparent;
  cursor: pointer;
  font: inherit;
  text-decoration: none;
}
.copilot-header a:hover,
.copilot-header button:hover {
  background: var(--oc-hover);
}
.copilot-open-icon {
  transform: rotate(45deg);
}
@media (max-width: 900px) {
  .copilot-header a,
  .copilot-header button {
    width: 44px;
    height: 44px;
  }
}
</style>
