<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref, useId, watch } from 'vue'
import type { AIWebSource, AITurn } from '@/apis/ai'
import { turnTimeline } from '@/ai/activity'
import { renderAnswer, sourceSite, turnWebSources, webSiteIconURL } from '@/ai/webSources'
import { subscribeWebSiteIcon } from '@/ai/webSiteIcons'
import AIWebSourceCard from './AIWebSourceCard.vue'
import AIWebSiteIcon from './AIWebSiteIcon.vue'

const props = defineProps<{ turn: AITurn; webSources?: AIWebSource[] }>()
const cited = computed(() => {
  const sources = props.webSources ?? turnWebSources(props.turn)
  const reply = turnTimeline(props.turn).reply?.text
  return sources.length && reply ? renderAnswer(reply, sources).cited : []
})
const readyIcons = ref(new Set<string>())
watch(cited, (sources, _, cleanup) => {
  readyIcons.value.clear()
  const paths = new Set(sources.map(webSiteIconURL).filter(Boolean))
  const subscriptions = Array.from(paths, path =>
    subscribeWebSiteIcon(path, () => readyIcons.value.add(path)))
  cleanup(() => subscriptions.forEach(unsubscribe => unsubscribe()))
}, { immediate: true })

const sites = computed(() => {
  const loaded = cited.value.filter(source => readyIcons.value.has(webSiteIconURL(source)))
  const seen = new Set<string>()
  return [...loaded, ...cited.value].filter(source => {
    const site = sourceSite(source)
    if (seen.has(site)) return false
    seen.add(site)
    return true
  }).slice(0, 3)
})
const cardId = useId()
const button = ref<HTMLButtonElement>()
const open = ref(false)
const fromKeyboard = ref(false)
watch(cited, () => { open.value = false })

function toggle(event: MouseEvent) {
  fromKeyboard.value = event.detail === 0
  open.value = !open.value
}
</script>

<template>
  <button
    v-if="cited.length"
    ref="button"
    type="button"
    class="sources-button"
    aria-haspopup="dialog"
    :aria-expanded="open"
    :aria-controls="open ? cardId : undefined"
    @click="toggle"
  >
    <span class="sites" aria-hidden="true">
      <AIWebSiteIcon v-for="source in sites" :key="sourceSite(source)" :source="source" />
    </span>
    {{ tr('ai.aiWebSources.geLaiYuan', { count: cited.length }) }}
  </button>
  <AIWebSourceCard
    :id="cardId"
    :anchor="open ? button : undefined"
    :sources="cited"
    :keyboard="fromKeyboard"
    @close="open = false"
  />
</template>

<style scoped>
.sources-button {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 28px;
  padding: 0 5px;
  color: var(--oc-muted);
  background: transparent;
  border: 0;
  border-radius: 5px;
  cursor: pointer;
  font: inherit;
}
.sources-button:hover { color: var(--oc-text); background: var(--oc-hover); }
.sites { display: inline-flex; }
.sites :deep(.ai-site-icon) {
  --ai-site-icon-size: 16px;
  overflow: visible;
  background: none;
  border: 0;
  border-radius: 0;
}
.sites :deep(.ai-site-icon + .ai-site-icon) { margin-inline-start: -4px; }
.sites :deep(.ai-site-icon > img) {
  width: 100%;
  height: 100%;
}
</style>
