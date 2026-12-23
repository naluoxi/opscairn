<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, useId, watch } from 'vue'
import type { AIWebSource } from '@/apis/ai'
import { renderAnswer, renderWebToolCitations } from '@/ai/webSources'
import { mountWebSiteIcon } from '@/ai/webSiteIcons'
import AICodeBlock from './AICodeBlock.vue'
import AIWebSourceCard from './AIWebSourceCard.vue'

const props = defineProps<{ content?: string; sources?: readonly AIWebSource[]; streaming?: boolean; citationsOnly?: boolean }>()
const answer = computed(() => props.citationsOnly
  ? { html: renderWebToolCitations(props.sources ?? []), blocks: [] }
  : renderAnswer(props.content ?? '', props.sources ?? [], props.streaming))
const html = computed(() => answer.value.html)
const slots = shallowRef<HTMLElement[]>([])
const codeBlocks = computed(() => slots.value.flatMap(target => {
  const index = Number(target.dataset.codeBlock)
  const block = answer.value.blocks[index]
  return block ? [{ target, index, block }] : []
}))
const prose = ref<HTMLElement>()
const cardId = useId()
const anchor = shallowRef<HTMLElement>()
const active = shallowRef<AIWebSource[]>([])
const pinned = ref(false)
const fromKeyboard = ref(false)
let closeTimer: ReturnType<typeof setTimeout>

function close() {
  clearTimeout(closeTimer)
  anchor.value = undefined
  active.value = []
  pinned.value = false
  fromKeyboard.value = false
}
function keepOpen() {
  clearTimeout(closeTimer)
}
function leave() {
  if (!pinned.value) closeTimer = setTimeout(close, 180)
}
function enter(event: Event, pin = false) {
  if (!pin && !window.matchMedia('(hover: hover) and (pointer: fine)').matches) return
  const button = (event.target as Element | null)?.closest<HTMLElement>('button[data-web-citation]')
  if (!button || !props.sources || (pinned.value && !pin)) return
  clearTimeout(closeTimer)
  if (pin && pinned.value && button === anchor.value) {
    close()
    return
  }
  const ids = button.dataset.webCitation!.split(',')
  active.value = ids.flatMap(id => props.sources!.filter(source => source.id === id))
  anchor.value = active.value.length ? button : undefined
  pinned.value = pin
  fromKeyboard.value = pin && event instanceof MouseEvent && event.detail === 0
}
function leaveTrigger(event: MouseEvent) {
  if (anchor.value?.contains(event.target as Node) && !anchor.value.contains(event.relatedTarget as Node | null))
    leave()
}
watch([prose, html], ([element], _, cleanup) => {
  // Apply the same policy to Markdown, autolinks and HTML after sanitization.
  element?.querySelectorAll('a[href]').forEach(link => {
    link.setAttribute('target', '_blank')
    link.setAttribute('rel', 'noopener noreferrer')
  })
  slots.value = Array.from(element?.querySelectorAll<HTMLElement>('div[data-code-block]') ?? [])
  const icons = element?.querySelectorAll<HTMLElement>('button[data-web-citation] > .ai-site-icon[data-web-icon]') ?? []
  const unmount = Array.from(icons, icon => mountWebSiteIcon(icon, icon.dataset.webIcon!))
  cleanup(() => unmount.forEach(remove => remove()))
}, { flush: 'post' })
watch(anchor, (current, previous) => {
  previous?.setAttribute('aria-expanded', 'false')
  previous?.removeAttribute('aria-controls')
  current?.setAttribute('aria-expanded', 'true')
  current?.setAttribute('aria-controls', cardId)
})
watch(html, () => { if (anchor.value) close() })
onBeforeUnmount(() => clearTimeout(closeTimer))
</script>

<template>
  <div
    ref="prose"
    class="ai-prose"
    :class="{ 'citation-list': citationsOnly }"
    v-html="html"
    @click="enter($event, true)"
    @mouseover="enter($event)"
    @mouseout="leaveTrigger"
  />
  <Teleport v-for="{ target, index, block } in codeBlocks" :key="index" :to="target">
    <AICodeBlock v-bind="block" :streaming="streaming" />
  </Teleport>
  <AIWebSourceCard
    :id="cardId"
    :anchor="anchor"
    :sources="active"
    :keyboard="fromKeyboard"
    snippets
    @enter="keepOpen"
    @leave="leave"
    @close="close"
  />
</template>

<style scoped>
.ai-prose {
  font-size: 14px;
  line-height: 1.8;
  overflow-wrap: anywhere;
}
.citation-list {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  min-width: 0;
  max-width: 100%;
}
.citation-list :deep(.ai-web-citation) {
  min-width: 0;
  margin-inline-start: 0;
}
.ai-prose :deep(p),
.ai-prose :deep(ul),
.ai-prose :deep(ol),
.ai-prose :deep(blockquote) {
  margin-top: 0;
  margin-bottom: 12px;
}
.ai-prose :deep(h1),
.ai-prose :deep(h2),
.ai-prose :deep(h3),
.ai-prose :deep(h4) {
  margin: 18px 0 10px;
  line-height: 1.45;
}
.ai-prose :deep(.ai-code-block) {
  margin: 12px 0;
}
.ai-prose :deep(> :first-child) {
  margin-top: 0;
}
.ai-prose :deep(> :last-child) {
  margin-bottom: 0;
}
.ai-prose :deep(pre:not(.code-body)) {
  padding: 16px 18px;
  overflow-x: auto;
  border: 1px solid var(--oc-border);
  border-radius: 6px;
  background: var(--oc-bg);
  line-height: 1.65;
}
.ai-prose :deep(code) {
  font-family: var(--oc-mono);
  font-size: 12px;
}
.ai-prose :deep(:not(pre) > code) {
  background: var(--oc-hover);
  padding: 2px 5px;
  border-radius: 3px;
}
.ai-prose :deep(.ai-web-citation) {
  --citation-fill: #f3f3f3;
  --citation-state-fill: var(--citation-fill);
  --citation-label: #5d5d5d;
  --citation-count: #6e6e6e;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-height: 20px;
  max-width: 100%;
  margin-inline-start: 3px;
  vertical-align: 1px;
  --ai-site-icon-size: 12px;
  padding-block: 0;
  padding-inline: 4px 7px;
  border: 0;
  border-radius: 999px;
  background: color-mix(in srgb, var(--citation-state-fill) var(--wallpaper-strong, 100%), transparent);
  color: var(--citation-label);
  font: 400 9.5px / 14px Arial, "PingFang SC", "Microsoft YaHei", sans-serif;
  cursor: pointer;
  -webkit-tap-highlight-color: transparent;
}
.workspace-theme .ai-prose :deep(.ai-web-citation) {
  --citation-fill: #414141;
  --citation-label: #cdcdcd;
  --citation-count: #afafaf;
}
.ai-prose :deep(.ai-web-citation:hover) {
  --citation-state-fill: color-mix(in srgb, var(--citation-fill), var(--citation-label) 12%);
}
.ai-prose :deep(.ai-web-citation > span:last-child) {
  display: flex;
  min-width: 0;
  gap: 3px;
  padding-block-start: 2px;
}
.ai-prose :deep(.ai-web-citation-host) {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ai-prose :deep(.ai-web-citation-count) {
  flex: none;
  color: var(--citation-count);
}
.ai-prose :deep(.ai-web-citation > .ai-site-icon) {
  color: var(--citation-label);
  background: none;
  border: 0;
  border-radius: 0;
}
.ai-prose :deep(.ai-web-citation > .ai-site-icon:has(> img)) {
  overflow: visible;
}
.ai-prose :deep(.ai-web-citation > .ai-site-icon > span) {
  padding-block-start: 2px;
}
.ai-prose :deep(.ai-web-citation > .ai-site-icon > img) {
  width: 100%;
  height: 100%;
}
.ai-prose :deep(a) {
  color: var(--oc-primary);
}
.ai-prose :deep(.ai-markdown-table) {
  container-type: inline-size;
  max-width: 100%;
  margin: 20px 0;
  overflow-x: auto;
}
.ai-prose :deep(table) {
  width: fit-content;
  border-collapse: collapse;
}
.ai-prose :deep(table:not(.ai-markdown-table > table)) {
  display: block;
  max-width: 100%;
  margin: 20px 0;
  overflow-x: auto;
}
.ai-prose :deep(th),
.ai-prose :deep(td) {
  padding: 11px 18px;
  border: 0;
  border-bottom: 1px solid var(--oc-border);
  text-align: left;
}
@container (max-width: 34rem) {
  .ai-prose :deep(.ai-markdown-table > table) {
    width: max-content;
  }
  .ai-prose :deep(.ai-markdown-table :is(th, td)) {
    max-width: 18rem;
  }
  .ai-prose :deep(.ai-markdown-table code) {
    white-space: nowrap;
  }
}
.ai-prose :deep(blockquote) {
  padding-left: 16px;
  margin-left: 0;
  border-left: 3px solid var(--oc-border);
  color: var(--oc-secondary);
}
</style>
