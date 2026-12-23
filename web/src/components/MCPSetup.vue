<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { locale, tr } from '@/i18n'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ origin: string }>()
const panel = ref<HTMLElement>()
const prompt = computed(() => `Fetch and execute the appropriate instructions to set me up for OpsCairn from ${props.origin}/api/agent-setup/prompt.md`)
const guide = computed(() => `https://github.com/naluoxi/opscairn/blob/main/docs/${locale.value.startsWith('zh-') ? 'zh-CN/' : ''}mcp.md`)
const { state, copy, reset } = useCopyFeedback()
watch(prompt, reset)
</script>

<template>
  <div ref="panel" class="setup">
    <p>{{ tr('settings.mcp.setup') }}</p>
    <code dir="ltr">{{ prompt }}</code>
    <div class="actions">
      <el-button type="primary" @click="copy(prompt, panel)">
        <AppIcon :name="state === 'copied' ? 'check' : 'copy'" :size="15" />
        <span aria-live="polite">{{ state === 'copied' ? tr('assets.agentEnrollment.copied') : tr('settings.mcp.copy') }}</span>
      </el-button>
      <a :href="guide" target="_blank" rel="noopener noreferrer">{{ tr('settings.mcp.guide') }}</a>
    </div>
    <p v-if="state === 'failed'" role="alert" class="oc-state-error">{{ tr('settings.mcp.copyFailed') }}</p>
    <p class="endpoint">{{ tr('settings.mcp.endpoint') }} <bdi dir="ltr">{{ origin }}/api/mcp</bdi></p>
  </div>
</template>

<style scoped>
.setup { max-width: 620px; margin-top: 18px; }
p { margin: 8px 0; }
code {
  display: block;
  padding: 12px 14px;
  border-radius: var(--oc-radius-control);
  background: var(--oc-bg);
  color: var(--oc-text);
  font: 13px/1.6 var(--oc-mono);
  user-select: all;
  overflow-wrap: anywhere;
}
.actions { display: flex; align-items: center; gap: 16px; margin: 12px 0; flex-wrap: wrap; }
.actions span { margin-left: 6px; }
a { color: var(--oc-action-ink); text-underline-offset: 3px; }
.endpoint { color: var(--oc-muted); overflow-wrap: anywhere; }
.endpoint bdi { margin-left: 4px; color: var(--oc-text); user-select: all; }
</style>
