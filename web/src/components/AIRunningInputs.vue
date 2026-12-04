<script setup lang="ts">
import { tr } from '@/i18n'
import type { AIUserMessage } from '@/apis/ai'
import AIUserBubble from './AIUserBubble.vue'
import AIWorkspaceAttachments from './AIWorkspaceAttachments.vue'
import AppIcon from './AppIcon.vue'

defineProps<{
  messages: AIUserMessage[]
  cancelling?: string
  readOnly?: boolean
}>()
defineEmits<{ cancel: [message: AIUserMessage] }>()

function status(message: AIUserMessage) {
  if (message.status === 'included') return tr('ai.aiRunningInputs.yiNaRuOngoingUpdateSession')
  if (message.status === 'cancelled') return tr('ai.aiRunningInputs.cancelled')
  if (message.status === 'interrupted') return tr('ai.aiRunningInputs.yiZhongDuanWeiJiXuFaSong')
  return message.mode === 'steer' ? tr('ai.aiRunningInputs.dengDaiNaRuBenLun') : tr('ai.aiRunningInputs.dengDaiBenLunJieShu')
}
</script>

<template>
  <section v-if="messages.length" class="running-inputs" :aria-label="tr('ai.aiRunningInputs.yunXingZhongXiaoXi')">
    <div v-for="message in messages" :key="message.id" :class="message.mode === 'steer' ? 'steer-input' : 'running-input'">
      <template v-if="message.mode === 'steer'">
        <AIUserBubble class="steer-bubble" :text="message.content" :references="message.references" />
        <p class="input-status">{{ tr('ai.aiRunningInputs.yinDao', { status: status(message) }) }}</p>
      </template>
      <div v-else class="input-copy">
        <p class="input-status">{{ tr('ai.aiRunningInputs.paiDui', { status: status(message) }) }}</p>
        <p class="input-content">{{ message.content }}</p>
        <AIWorkspaceAttachments v-if="message.references?.length" :references="message.references" />
      </div>
      <button
        v-if="message.status === 'pending' && !readOnly"
        type="button"
        class="cancel-input"
        :disabled="!!cancelling"
        :aria-label="tr('ai.aiRunningInputs.cancelXiaoXi', { mode: message.mode === 'steer' ? tr('ai.aiRunningInputs.yinDao2') : tr('ai.aiRunningInputs.paiDui2') })"
        :title="tr('ai.aiRunningInputs.cancelXiaoXi2')"
        @click="$emit('cancel', message)"
      >
        <AppIcon name="close" :size="15" />
      </button>
    </div>
  </section>
</template>

<style scoped>
.running-inputs {
  display: grid;
  gap: 8px;
  max-height: 180px;
  margin-bottom: 10px;
  overflow-y: auto;
}
.running-input {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 9px 12px;
  border-radius: 10px;
  background: var(--oc-hover);
}
.steer-input {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  justify-items: end;
  align-items: center;
  row-gap: 3px;
}
.steer-bubble {
  grid-column: 1 / -1;
}
.steer-input .cancel-input {
  margin-left: 4px;
}
.input-copy {
  flex: 1;
  min-width: 0;
}
.input-status,
.input-content {
  margin: 0;
  font-size: 12px;
  line-height: 1.7;
}
.input-status {
  color: var(--oc-muted);
}
.input-content {
  max-height: 80px;
  overflow-y: auto;
  color: var(--oc-text);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.cancel-input {
  display: grid;
  place-items: center;
  flex-shrink: 0;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-muted);
  cursor: pointer;
}
.cancel-input:hover {
  background: var(--oc-border);
}
.cancel-input:disabled {
  opacity: 0.5;
  cursor: default;
}
</style>
