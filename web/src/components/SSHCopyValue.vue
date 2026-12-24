<script setup lang="ts">
import { ref, watch } from 'vue'
import { tr } from '@/i18n'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ label: string; value: string }>()
const panel = ref<HTMLElement>()
const { copy, state, reset } = useCopyFeedback()
watch(() => props.value, reset)
</script>

<template>
  <div ref="panel" class="ssh-value">
    <div class="line">
      <span>{{ label }}</span>
      <el-button link type="primary" :aria-label="tr('assets.confirmationHost.copy', { label })" @click="copy(value, panel)">
        <AppIcon :name="state === 'copied' ? 'check' : 'copy'" :size="14" />
        <span aria-live="polite">{{ tr(state === 'copied' ? 'assets.agentEnrollment.copied' : 'assets.confirmationHost.copy2') }}</span>
      </el-button>
    </div>
    <code dir="ltr">{{ value }}</code>
    <span v-if="state === 'failed'" class="oc-state-error" role="alert">{{ tr('settings.sshGateway.copyFailed') }}</span>
  </div>
</template>

<style scoped>
.ssh-value { min-width: 0; margin-top: 14px; }
.line { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.el-button span { margin-left: 4px; }
code {
  display: block;
  margin-top: 6px;
  padding: 10px 12px;
  border-radius: var(--oc-radius-control);
  background: var(--oc-bg);
  color: var(--oc-text);
  font: 13px/1.55 var(--oc-mono);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  user-select: all;
}
</style>
