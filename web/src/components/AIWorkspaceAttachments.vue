<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref, watch } from 'vue'
import { workspaceReferenceTitle, workspaceResource, type WorkspaceAttachment, type WorkspaceReference } from '@/ai/workspaceContext'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  attachments?: readonly WorkspaceAttachment[]
  references?: readonly WorkspaceReference[]
  disabled?: boolean
}>()
defineEmits<{ remove: [id: string] }>()
const items = computed(() => (props.attachments ?? props.references?.map((reference, index) => ({
  id: String(index),
  reference,
})) ?? []).map(item => ({
  id: item.id,
  title: workspaceReferenceTitle(item.reference),
  resource: workspaceResource(item.reference),
  text: item.reference.kind === 'target' ? undefined : item.reference.text,
})))
const previewId = ref('')
const preview = computed(() => items.value.find(item => item.id === previewId.value))
watch(items, () => {
  if (!preview.value) previewId.value = ''
})
</script>

<template>
  <div class="workspace-attachments" :class="{ sent: !attachments }" :aria-label="attachments ? tr('ai.aiWorkspaceAttachments.daiFaSongShangXiaWen') : tr('ai.aiWorkspaceAttachments.workspaceYinYong')">
    <div class="context-chips">
      <div v-for="item in items" :key="item.id" class="context-chip">
        <button
          v-if="attachments || item.text !== undefined"
          type="button"
          class="context-preview"
          :title="item.title"
          :aria-expanded="previewId === item.id"
          @click="previewId = previewId === item.id ? '' : item.id"
        >
          <AppIcon :name="item.resource.kind === 'database' ? 'database' : 'terminal'" :size="13" />
          <span>{{ item.title }}</span>
        </button>
        <span v-else class="context-preview context-label" :title="item.title">
          <AppIcon :name="item.resource.kind === 'database' ? 'database' : 'terminal'" :size="13" />
          <span>{{ item.title }}</span>
        </span>
        <button v-if="attachments" type="button" class="context-remove" :disabled="disabled" :aria-label="tr('ai.aiWorkspaceAttachments.yiChuShangXiaWen', { title: item.title })" @click="$emit('remove', item.id)">
          <AppIcon name="close" :size="12" />
        </button>
      </div>
    </div>
    <div v-if="preview" class="context-preview-content">
      <strong>{{ preview.resource.name }}</strong>
      <pre v-if="preview.text !== undefined">{{ preview.text }}</pre>
      <p v-else>{{ tr('ai.aiWorkspaceAttachments.jinFuShangCurrentMuBiao') }}</p>
    </div>
  </div>
</template>

<style scoped>
.workspace-attachments {
  margin-bottom: 10px;
}
.workspace-attachments.sent {
  margin: 6px 0 0;
}
.context-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.context-chip {
  display: flex;
  max-width: 100%;
  border: 1px solid var(--oc-border);
  border-radius: 7px;
  background: var(--oc-hover);
}
.context-chip button,
.context-label {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 5px 7px;
  border: 0;
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  font-size: 11px;
  cursor: pointer;
}
.context-label {
  cursor: default;
}
.context-preview {
  min-width: 0;
}
.context-preview span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.context-chip button:disabled {
  opacity: 0.4;
  cursor: default;
}
.context-preview-content {
  max-height: 180px;
  margin-top: 8px;
  padding: 9px;
  overflow: auto;
  border: 1px solid var(--oc-border);
  border-radius: 7px;
  color: var(--oc-secondary);
  font-size: 12px;
}
.context-preview-content strong {
  font-size: 12px;
}
.context-preview-content pre,
.context-preview-content p {
  margin: 7px 0 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
