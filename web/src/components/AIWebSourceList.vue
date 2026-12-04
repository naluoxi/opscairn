<script setup lang="ts">
import { tr } from '@/i18n'
import type { AIWebSource } from '@/apis/ai'
import { sourceSite } from '@/ai/webSources'
import AIWebSiteIcon from './AIWebSiteIcon.vue'

defineProps<{ sources: readonly AIWebSource[]; snippets?: boolean }>()
</script>

<template>
  <ul class="web-source-list" :class="{ excerpts: snippets }" :aria-label="tr('ai.aiWebSourceList.yinYongLaiYuan')">
    <li v-for="source in sources" :key="source.id">
      <template v-if="snippets">
        <div class="publisher">
          <AIWebSiteIcon :source="source" />
          <span class="publisher-site" :title="sourceSite(source)">{{ sourceSite(source) }}</span>
        </div>
        <div class="source-preview">
          <div class="source-text">
            <a :href="source.url" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer">{{ source.title }}</a>
            <p v-if="source.excerpt">{{ source.excerpt }}</p>
          </div>
        </div>
      </template>
      <template v-else>
        <AIWebSiteIcon :source="source" />
        <div class="source-text">
          <a :href="source.url" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer">{{ source.title }}</a>
          <span class="source-domain" :title="sourceSite(source)">{{ sourceSite(source) }}</span>
        </div>
      </template>
    </li>
  </ul>
</template>

<style scoped>
.web-source-list {
  margin: 0;
  padding: 0;
  list-style: none;
}
.web-source-list li {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  align-items: start;
  gap: 8px;
  min-width: 0;
  padding: 6px 0;
  overflow-wrap: anywhere;
}
.web-source-list a { color: var(--oc-text); font-weight: 600; text-decoration: none; }
.web-source-list a:hover { color: var(--oc-primary); text-decoration: underline; }
.source-domain { display: block; color: var(--oc-muted); font-size: 12px; }
.publisher-site, .source-domain {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.excerpts li {
  display: block;
  padding: 10px 0;
}
.excerpts li + li { border-top: 1px solid var(--oc-border); }
.excerpts li:first-child { padding-top: 2px; }
.excerpts li:last-child { padding-bottom: 2px; }
.publisher {
  display: flex;
  align-items: center;
  gap: 7px;
  margin-bottom: 6px;
  color: var(--oc-secondary);
  font-size: 12px;
  font-weight: 500;
}
.web-source-list :deep(.ai-site-icon) {
  overflow: visible;
  background: none;
  border: 0;
  border-radius: 0;
}
.web-source-list :deep(.ai-site-icon > img) {
  width: 12px;
  height: 12px;
}
.publisher :deep(.ai-site-icon) {
  justify-items: start;
}
.source-preview { display: flex; align-items: start; }
.source-text { flex: 1; min-width: 0; }
.excerpts a,
.excerpts p {
  display: -webkit-box;
  overflow: hidden;
  -webkit-box-orient: vertical;
}
.excerpts a { -webkit-line-clamp: 2; }
.excerpts p {
  margin: 4px 0 0;
  color: var(--oc-secondary);
  font-size: 12px;
  line-height: 1.5;
  -webkit-line-clamp: 3;
}
</style>
