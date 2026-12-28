<script setup lang="ts">
import { computed, ref } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { locale, tr } from '@/i18n'
import { useAuth } from '@/stores/auth'
import AppIcon from '@/components/AppIcon.vue'
import { copy } from './http'
import { demoCommit, demoRevision } from './version'

const route = useRoute()
const router = useRouter()
const { setLanguage } = useAuth()
const menu = ref<HTMLDetailsElement>()
const menuButton = ref<HTMLElement>()
const website = computed(() => {
  const origin = import.meta.env.OPSCAIRN_WEBSITE_URL
  return origin ? origin + (locale.value === 'zh-CN' ? '/zh-cn/' : '/') : undefined
})
const links = computed(() => [
  { to: '/dashboard', label: tr('navigation.app.dashboard') },
  { to: '/workspace/3', label: copy('Web terminal', '网页终端') },
  { to: '/workspace/database/21', label: copy('Database workspace', '数据库工作区') },
  { to: '/ai/new', label: copy('AI assistant', 'AI 助手') },
  { to: '/docker', label: copy('Docker containers', 'Docker 容器') },
])

function closeMenu(focus = false) {
  if (menu.value) menu.value.open = false
  if (focus) menuButton.value?.focus()
}

function reset() {
  location.replace('/?lang=' + (locale.value === 'zh-CN' ? 'zh-CN' : 'en-US'))
}
</script>

<template>
  <aside class="demo-bar" :aria-label="copy('Interactive demo controls', '交互演示工具栏')">
    <div class="demo-identity">
      <span class="demo-signal" aria-hidden="true" />
      <strong>{{ copy('Interactive demo', '交互演示') }}</strong>
      <span class="demo-version" :title="demoCommit || undefined">{{ demoRevision }}</span>
      <span class="demo-caption">{{ copy('Fictional data in this browser', '数据为虚构，仅在当前浏览器内生效') }}</span>
    </div>
    <div class="demo-controls">
      <details ref="menu" class="demo-menu" @keydown.esc.stop="closeMenu(true)">
        <summary ref="menuButton">
          {{ copy('Explore', '体验') }}
          <AppIcon name="chevronDown" :size="13" />
        </summary>
        <nav :aria-label="copy('Explore the demo', '体验演示功能')">
          <RouterLink v-for="link in links" :key="link.to" :to="link.to" @click="closeMenu()">{{ link.label }}</RouterLink>
        </nav>
      </details>
      <button type="button" :aria-label="copy('Switch to Simplified Chinese', '切换到英文')" @click="setLanguage(locale === 'zh-CN' ? 'en-US' : 'zh-CN')">
        {{ copy('简体', 'EN') }}
      </button>
      <button type="button" @click="reset" :aria-label="copy('Reset demo data', '重置演示数据')">{{ copy('Reset', '重置') }}</button>
      <a v-if="website" :href="website">{{ copy('Website', '官网') }}</a>
    </div>
    <div v-if="route.query.demo === 'unavailable'" class="demo-notice" role="status">
      {{ copy('This feature is unavailable in the interactive demo.', '交互演示暂不提供这项功能。') }}
      <button type="button" :aria-label="copy('Dismiss', '关闭')" @click="router.replace({ query: {} })"><AppIcon name="close" :size="16" /></button>
    </div>
  </aside>
</template>
