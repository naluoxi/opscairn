<script setup lang="ts">
import { tr } from '@/i18n'
import type { WorkspaceReference } from '@/ai/workspaceContext'
import AIWorkspaceAttachments from './AIWorkspaceAttachments.vue'

defineProps<{ text: string; references?: readonly WorkspaceReference[] }>()
</script>

<template>
  <article class="user-message" :aria-label="tr('ai.aiUserBubble.niDeXiaoXi')">
    <slot><div class="user-text">{{ text }}</div></slot>
    <AIWorkspaceAttachments v-if="references?.length" :references="references" />
    <slot name="attachments" />
  </article>
</template>

<style scoped>
.user-message {
  width: fit-content;
  max-width: var(--ai-user-max-width, 85%);
  margin-left: auto;
  padding: var(--ai-user-padding, 12px 18px);
  background: var(--oc-hover);
  border: 1px solid var(--oc-border);
  border-radius: 18px 4px 18px 18px;
}
.user-text {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 14px;
  line-height: 1.8;
}
@media (max-width: 900px) {
  .user-message {
    max-width: 100%;
    overflow-wrap: anywhere;
  }
}
</style>
