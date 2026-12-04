<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { AIWebSource } from '@/apis/ai'
import { sourceSite, webSiteIconURL } from '@/ai/webSources'
import { mountWebSiteIcon } from '@/ai/webSiteIcons'

const props = defineProps<{ source: AIWebSource }>()
const label = computed(() => sourceSite(props.source).slice(0, 1).toUpperCase())
const image = computed(() => webSiteIconURL(props.source))
const icon = ref<HTMLElement>()
watch([icon, image], ([element, url], _, cleanup) => {
  if (element && url) cleanup(mountWebSiteIcon(element, url))
}, { flush: 'post' })
</script>

<template>
  <span ref="icon" class="ai-site-icon" aria-hidden="true">
    <span>{{ label }}</span>
  </span>
</template>

<style>
.ai-site-icon {
  position: relative;
  display: inline-grid;
  flex: 0 0 auto;
  place-items: center;
  width: var(--ai-site-icon-size, 19px);
  height: var(--ai-site-icon-size, 19px);
  overflow: hidden;
  color: var(--oc-secondary);
  background: var(--oc-hover);
  border: 1px solid var(--oc-border);
  border-radius: 50%;
  font-size: 10px;
  font-style: normal;
  line-height: 1;
}
.ai-site-icon:has(> img.site-icon-loaded) > span { visibility: hidden; }
.ai-site-icon img:not(.site-icon-loaded) { visibility: hidden; }
.ai-site-icon img {
  position: absolute;
  width: 72%;
  height: 72%;
  object-fit: contain;
}
</style>
