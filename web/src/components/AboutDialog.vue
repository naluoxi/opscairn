<script setup lang="ts">
import { computed } from 'vue'
import type { PanelAbout } from '@/apis/about'
import { locale, tr } from '@/i18n'
import BrandLogo from './BrandLogo.vue'

const open = defineModel<boolean>({ required: true })
const props = defineProps<{ info?: PanelAbout; admin: boolean }>()
const repository = 'https://github.com/naluoxi/opscairn'
const docs = computed(() => repository + (locale.value.startsWith('zh-') ? '/tree/main/docs/zh-CN' : '/tree/main/docs'))
const releases = computed(() => [
  { label: tr('account.about.stable'), tag: props.info?.stable, update: props.info?.stable_update },
  { label: tr('account.about.prerelease'), tag: props.info?.prerelease, update: props.info?.prerelease_update },
])

function releaseURL(tag: string) {
  return repository + '/releases/tag/' + encodeURIComponent(tag)
}
</script>

<template>
  <el-dialog
    v-model="open"
    :title="tr('account.about.title')"
    width="408px"
    class="oc-form-dialog about-dialog"
    append-to-body
    align-center
    destroy-on-close
  >
    <template #header>
      <BrandLogo variant="stacked" />
      <div class="about-current" :title="tr('account.about.current')">{{ info?.current || tr('account.about.unknown') }}</div>
    </template>
    <div class="about-links">
      <a :href="repository" target="_blank" rel="noopener noreferrer">GitHub</a>
      <a :href="docs" target="_blank" rel="noopener noreferrer">{{ tr('account.about.docs') }}</a>
      <a :href="repository + '/blob/main/LICENSE'" target="_blank" rel="noopener noreferrer">LICENSE</a>
      <a v-if="info?.current_tag" :href="releaseURL(info.current_tag)" target="_blank" rel="noopener noreferrer">
        {{ tr('account.about.notes') }}
      </a>
    </div>
    <div class="about-panel">
      <div v-for="release in releases" :key="release.label" class="version-row">
        <span>{{ release.label }}</span>
        <div class="version-value">
          <span v-if="admin && release.update" class="version-update">{{ tr('account.about.update') }}</span>
          <a v-if="release.tag" :href="releaseURL(release.tag)" target="_blank" rel="noopener noreferrer">{{ release.tag }}</a>
          <span v-else>{{ info?.status === 'ready' ? tr('account.about.none') : tr('account.about.unknown') }}</span>
        </div>
      </div>
      <div v-if="info?.status === 'stale'" role="status" class="stale">{{ tr('account.about.stale') }}</div>
    </div>
  </el-dialog>
</template>

<style scoped>
:global(.oc-form-dialog.about-dialog.el-dialog) {
  margin: auto;
}

:global(.about-dialog.oc-form-dialog .el-dialog__header) {
  padding: 20px 48px 0;
  text-align: center;
  border: 0;
}

.about-current {
  margin-top: 4px;
  color: var(--oc-secondary);
  font-size: 14px;
  overflow-wrap: anywhere;
}

.about-links {
  justify-content: center;
  gap: 10px 20px;
  line-height: 1.5;
}

.about-panel {
  display: grid;
  gap: 14px;
  margin-top: 18px;
  padding-top: 18px;
  border-top: 1px solid var(--oc-border);
  color: var(--oc-secondary);
  line-height: 1.5;
}

.version-row,
.version-value,
.about-links {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
}

.version-row,
.version-value {
  gap: 6px 12px;
}

.version-row {
  justify-content: space-between;
}

.version-value {
  justify-content: flex-end;
  margin-left: auto;
  color: var(--oc-text);
  overflow-wrap: anywhere;
}

.version-update {
  border-radius: var(--oc-radius-control);
  background: var(--oc-selected);
  color: var(--oc-action-ink);
  padding: 1.5px 7px;
  font-size: 12px;
}

.stale {
  color: var(--oc-danger);
}

a {
  color: var(--oc-primary);
  text-decoration: none;
}

a:hover {
  text-decoration: underline;
}
</style>
