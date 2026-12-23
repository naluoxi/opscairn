<script setup lang="ts">
import { locale, tr, type Locale } from '@/i18n'
import * as consoleRuntime from '@/consoleRuntime'
import { computed, nextTick, onBeforeUnmount, onMounted, provide, ref, watch, watchEffect } from 'vue'
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router'
import { workspaceURL } from './workspace'
import { useAuth } from '@/stores/auth'
import AppIcon from './components/AppIcon.vue'
import BrandLogo from './components/BrandLogo.vue'
import ConsoleContextLink from './components/ConsoleContextLink.vue'
import { clearFileTransfers } from '@/stores/fileTransfers'
import FileTransferHost from './components/FileTransferHost.vue'
import ConfirmationHost from './components/ConfirmationHost.vue'
import UserMenu from './components/UserMenu.vue'
import LanguagePicker from './components/LanguagePicker.vue'
import { formError } from '@/utils/forms'
import { useAlertDialog } from '@/utils/dialogs'
import SidebarLink from './components/SidebarLink.vue'
import GlobalWatermark from './components/GlobalWatermark.vue'
import { useAppearance, useAppearanceSync } from '@/stores/appearance'
import { personalPrimaryVariables } from '@/personalPrimaryColor'
import { containTabFocus } from '@/utils/viewport'
import { aiHistoryDrawerKey, useDrawerSwipe } from '@/utils/drawerSwipe'

const route = useRoute()
const router = useRouter()
const isWorkspace = computed(() => route.meta.workspace === true)
const { user, ready, setLanguage } = useAuth()
const changingLanguage = ref(false)
const alertDialog = useAlertDialog()

async function changeLanguage(value: Locale) {
  if (value === locale.value || changingLanguage.value) return
  changingLanguage.value = true
  try {
    await setLanguage(value)
  } catch (cause) {
    void alertDialog(formError(cause, tr('common.languagePicker.saveFailed')), tr('common.languagePicker.chooseLanguage'))
  } finally {
    changingLanguage.value = false
  }
}
const { effectivePersonalAppearance } = useAppearance()
const navigationGroups = computed(() => [
  {
    label: tr('navigation.app.workbench'),
    items: [
      { label: tr('navigation.app.assistant'), to: '/ai/new', icon: 'chat', routes: ['ai-chat'] },
      { label: tr('navigation.app.dashboard'), to: '/dashboard', icon: 'chart', routes: ['dashboard', 'monitoring'] },
      { label: tr('navigation.app.alerts'), to: '/alerts', icon: 'serverAlert', routes: ['alerts'] },
      { label: tr('navigation.app.personalSpace'), to: '/personal-space', icon: 'folder', routes: ['personal-space'] },
      { label: tr('navigation.app.memory'), to: '/memories', icon: 'brain', routes: ['memories', 'personal-memories', 'environment-memories'] },
    ],
  },
  {
    label: tr('navigation.app.resources'),
    items: [
      { label: tr('navigation.app.assetManagement'), to: '/assets', icon: 'treeHost', routes: ['assets', 'databases', 'machine-memories'] },
      { label: tr('navigation.app.dockerContainers'), to: '/docker', icon: 'docker', routes: ['docker'] },
    ],
  },
  {
    label: tr('navigation.app.administration'),
    admin: true,
    items: [
      { label: tr('navigation.app.usersAndGrants'), to: '/users', icon: 'users', routes: ['users'] },
      { label: tr('navigation.app.credentials'), to: '/credentials', icon: 'key', routes: ['credentials'] },
      { label: tr('navigation.app.auditLog'), to: '/audit-logs', icon: 'clipboard', routes: ['audit-logs'] },
    ],
  },
])
const visibleGroups = computed(() => {
  const groups = navigationGroups.value.filter(group =>
    !group.admin || (user.value?.role === 'admin' && user.value.id !== '0'),
  )
  const availability = consoleRuntime.routeAvailability
  if (!availability) return groups
  return groups.flatMap(group => {
    const items = group.items.filter(item => availability.allows(router.resolve(item.to).name))
    return items.length ? [{ ...group, items }] : []
  })
})
const settingsAvailable = consoleRuntime.routeAvailability?.allows('settings') !== false
const activeNavigationPath = computed(() => {
  if (route.meta.settings) return '/settings'
  return visibleGroups.value.flatMap(group => group.items)
    .find(item => item.routes.includes(String(route.name)))?.to
})
const pageTitle = computed(() => route.meta.settings ? tr('navigation.app.settings') : route.meta.titleKey ? tr(route.meta.titleKey) : undefined)
const pageSection = computed(() => {
  if (route.meta.settings) return undefined
  if (route.meta.sectionKey) return tr(route.meta.sectionKey)
  return visibleGroups.value.find(group => group.items.some(item => item.to === activeNavigationPath.value))?.label
})
const mainContent = ref<HTMLElement>()
const mobileNavigation = ref(window.matchMedia('(max-width: 900px)').matches)
const compactAIHeader = computed(() => mobileNavigation.value && route.name === 'ai-chat')
const navigationOpen = ref(false)
const aiHistoryOpen = ref(false)
const aiHistoryOnTop = computed(() => compactAIHeader.value && aiHistoryOpen.value && !navigationOpen.value)
provide(aiHistoryDrawerKey, { open: aiHistoryOpen, covered: navigationOpen })
const desktopNavigationCollapsed = ref(false)
const compactNavigation = computed(() => !mobileNavigation.value && desktopNavigationCollapsed.value)
const navigationPanel = ref<HTMLElement>()
const navigationToggle = ref<HTMLButtonElement>()
const navigationClose = ref<HTMLButtonElement>()
const navigationMedia = window.matchMedia('(max-width: 900px)')
const pageWallpaper = computed(() => wallpaperStyle('page'))
const workspaceWallpaper = computed(() => wallpaperStyle('workspace'))
let primaryVariableNames: string[] = []
useAppearanceSync(mobileNavigation)

function toggleNavigation() {
  if (mobileNavigation.value) navigationOpen.value = true
  else desktopNavigationCollapsed.value = !desktopNavigationCollapsed.value
}

function closeNavigation() {
  const wasOpen = navigationOpen.value
  navigationOpen.value = false
  if (wasOpen && !aiHistoryOnTop.value) void nextTick(() => navigationToggle.value?.focus({ preventScroll: true }))
}

const { drag: drawerDrag, cancel: cancelDrawerSwipe } = useDrawerSwipe(target => {
  const navigation = navigationPanel.value
  const main = mainContent.value
  if (!mobileNavigation.value || !navigation || !main) return
  const globalDrawer = {
    layer: 'navigation' as const, panel: navigation, open: navigationOpen.value,
    settle: (open: boolean) => open ? toggleNavigation() : closeNavigation(),
  }
  if (navigationOpen.value) {
    if (navigation.contains(target)) return { surface: navigation, left: globalDrawer }
    return
  }
  if (route.name !== 'ai-chat') {
    if (main.contains(target)) return { surface: main, right: globalDrawer }
    return
  }
  const history = main.querySelector<HTMLElement>('#ai-history-panel')
  if (!history) return
  const historyDrawer = {
    layer: 'history' as const, panel: history, open: aiHistoryOpen.value,
    settle: (open: boolean) => { aiHistoryOpen.value = open },
  }
  if (aiHistoryOpen.value) {
    if (history.contains(target)) return { surface: history, left: historyDrawer, right: globalDrawer }
    return
  }
  const chat = target.closest<HTMLElement>('.chat-scroll')
  if (chat && main.contains(chat)) return { surface: chat, right: historyDrawer }
})
watch([navigationOpen, aiHistoryOpen, mobileNavigation, () => route.fullPath], cancelDrawerSwipe, { flush: 'sync' })

function updateNavigationViewport() {
  const focusInNavigation = navigationPanel.value?.contains(document.activeElement)
  mobileNavigation.value = navigationMedia.matches
  navigationOpen.value = false
  if (focusInNavigation) {
    void nextTick(() => {
      const target = mobileNavigation.value ? navigationToggle.value : navigationPanel.value?.querySelector<HTMLElement>('a.active, a[href]')
      target?.focus({ preventScroll: true })
    })
  }
}

function navigationKeydown(event: KeyboardEvent) {
  if (!mobileNavigation.value || !navigationOpen.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    closeNavigation()
    return
  }
  containTabFocus(event, navigationPanel.value)
}

function navigationClick(event: MouseEvent) {
  if (mobileNavigation.value && (event.target as Element).closest('a[href]')) closeNavigation()
}

watch(navigationOpen, async (open) => {
  if (!open) return
  await nextTick()
  navigationClose.value?.focus({ preventScroll: true })
})
watch(() => route.fullPath, () => {
  aiHistoryOpen.value = false
  closeNavigation()
})
watch(activeNavigationPath, (current, previous, onCleanup) => {
  const page = mainContent.value?.firstElementChild
  if (!current || !previous || !page || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
  const fade = page.animate([{ opacity: 0.8 }, { opacity: 1 }], {
    duration: 110,
    easing: 'ease-out',
  })
  onCleanup(() => fade.cancel())
}, { flush: 'post' })
onMounted(() => navigationMedia.addEventListener('change', updateNavigationViewport))
onBeforeUnmount(() => navigationMedia.removeEventListener('change', updateNavigationViewport))

function wallpaperStyle(slot: 'page' | 'workspace') {
  const appearance = effectivePersonalAppearance.value
  const media = appearance.media[slot]
  if (!media) return undefined
  const mask = appearance[`${slot}_mask_opacity`]
  const base = slot === 'page' ? 'var(--page-wallpaper-base)' : '#111'
  const color = `color-mix(in srgb, ${base} ${mask}%, transparent)`
  const image = `url(${JSON.stringify(media.url)})`
  const shade = `linear-gradient(${color}, ${color})`
  return { image, shade, backgroundImage: `${shade}, ${image}` }
}

watchEffect(() => {
  document.documentElement.classList.toggle('dark', isWorkspace.value)
  document.documentElement.classList.toggle('workspace-theme', isWorkspace.value)
  const appearance = effectivePersonalAppearance.value
  const textOpacity = isWorkspace.value ? appearance.workspace_text_opacity : appearance.page_text_opacity
  document.documentElement.classList.toggle('personal-text-opacity', Boolean(user.value) && textOpacity !== 100)
  document.documentElement.classList.toggle('personal-page-wallpaper', Boolean(user.value) && !isWorkspace.value && Boolean(appearance.media.page))
  document.documentElement.classList.toggle('personal-workspace-wallpaper', Boolean(user.value) && isWorkspace.value && Boolean(appearance.media.workspace))
  // Sticky table cells repaint the active route canvas beneath the row tint.
  const wallpaper = isWorkspace.value ? workspaceWallpaper.value : pageWallpaper.value
  const mask = isWorkspace.value ? appearance.workspace_mask_opacity : appearance.page_mask_opacity
  const style = document.documentElement.style
  if (user.value && wallpaper) {
    style.setProperty('--wallpaper-canvas', wallpaper.backgroundImage)
    style.setProperty('--wallpaper-mask', String(mask / 100))
  } else {
    style.removeProperty('--wallpaper-canvas')
    style.removeProperty('--wallpaper-mask')
  }
  document.documentElement.classList.toggle('personal-appearance-open', route.meta.settings === true)
  document.documentElement.style.setProperty('--personal-text-alpha', `${textOpacity}%`)
  for (const name of primaryVariableNames) document.documentElement.style.removeProperty(name)
  const primaryVariables = user.value ? personalPrimaryVariables(appearance.primary_color, isWorkspace.value) : {}
  primaryVariableNames = Object.keys(primaryVariables)
  for (const [name, value] of Object.entries(primaryVariables)) document.documentElement.style.setProperty(name, value)
  document.documentElement.classList.toggle('personal-primary-color', primaryVariableNames.length > 0)
  document.title = `${pageTitle.value ?? 'OpsCairn'} · OpsCairn`
})

// The guest monitor mounts outside the authenticated application shell.
onBeforeUnmount(() => {
  const root = document.documentElement
  root.classList.remove('dark', 'workspace-theme', 'personal-text-opacity', 'personal-page-wallpaper',
    'personal-workspace-wallpaper', 'personal-appearance-open', 'personal-primary-color')
  for (const name of [...primaryVariableNames, '--personal-text-alpha', '--wallpaper-mask', '--wallpaper-canvas']) {
    root.style.removeProperty(name)
  }
})

watch(user, (current, previous) => {
  if (current?.id !== previous?.id) clearFileTransfers()
  if (ready.value && !current && route.name !== 'login') {
    void router.replace({ name: 'login', query: { redirect: route.fullPath } })
  }
})

</script>

<template>
  <consoleRuntime.ConsoleBanner v-if="consoleRuntime.ConsoleBanner && ready" />
  <div v-if="!ready" class="boot">{{ tr('navigation.app.loading') }}</div>
  <RouterView v-else-if="route.name === 'login'" />
  <div v-else-if="!user" class="boot">{{ tr('navigation.app.ongoingReturnSignInYe') }}</div>
  <RouterView v-else-if="route.name === 'oauth-consent'" :key="route.fullPath" />
  <main v-else-if="isWorkspace" class="standalone-workspace" :style="workspaceWallpaper && {
    '--workspace-wallpaper-image': workspaceWallpaper.image,
    '--workspace-wallpaper-mask': workspaceWallpaper.shade,
  }" data-appearance-region="workspace">
    <RouterView />
  </main>
  <div
    v-else
    class="app-shell"
    :class="{ 'navigation-open': navigationOpen }"
    :data-dragging-drawer="drawerDrag?.layer"
    :style="[{ backgroundImage: pageWallpaper?.backgroundImage }, drawerDrag && {
      '--drawer-swipe-offset': `${drawerDrag.offset}px`,
      '--drawer-swipe-opacity': drawerDrag.progress,
      '--drawer-swipe-shadow': drawerDrag.shadow,
    }]"
    data-appearance-region="page"
  >
    <button
      v-if="mobileNavigation"
      class="navigation-backdrop"
      :aria-label="tr('navigation.app.guanBiDaoHangZheZhao')"
      tabindex="-1"
      :inert="!navigationOpen"
      @click="closeNavigation"
      @touchmove.prevent
    />
    <aside
      id="app-navigation"
      ref="navigationPanel"
      class="app-sidebar"
      :class="{ 'is-open': navigationOpen, 'is-compact': compactNavigation }"
      :inert="mobileNavigation && !navigationOpen"
      :role="mobileNavigation ? 'dialog' : undefined"
      :aria-modal="mobileNavigation && navigationOpen ? true : undefined"
      :aria-label="tr('navigation.app.manageDaoHang')"
      @keydown="navigationKeydown"
      @click="navigationClick"
    >
      <div class="navigation-brand">
        <RouterLink class="brand" to="/assets" :aria-label="tr('navigation.app.opscairnManageDuan')" :inert="compactNavigation">
          <BrandLogo aria-hidden="true" />
        </RouterLink>
        <button
          v-if="!mobileNavigation"
          class="navigation-toggle"
          :aria-label="compactNavigation ? tr('navigation.app.zhanKaiDaoHang') : tr('navigation.app.shouQiDaoHang')"
          :title="compactNavigation ? tr('navigation.app.zhanKaiDaoHang') : tr('navigation.app.shouQiDaoHang')"
          aria-controls="navigation-groups"
          :aria-expanded="!compactNavigation"
          @click="toggleNavigation"
        >
          <AppIcon :name="compactNavigation ? 'expandNavigation' : 'collapseNavigation'" :size="20" />
        </button>
        <button v-else ref="navigationClose" class="navigation-close" :aria-label="tr('navigation.app.guanBiDaoHang')" @click="closeNavigation">
          <AppIcon name="close" :size="22" />
        </button>
      </div>
      <div id="navigation-groups" class="navigation-groups">
        <nav v-for="group in visibleGroups" :key="group.label" class="app-nav" :aria-label="group.label">
          <div class="nav-section" aria-hidden="true">
            <span v-if="!compactNavigation">{{ group.label }}</span>
          </div>
          <SidebarLink
            v-for="item in group.items"
            :key="item.to"
            :to="item.to"
            :label="item.label"
            :icon="item.icon"
            :active="activeNavigationPath === item.to"
            :compact="compactNavigation"
          />
        </nav>
      </div>
      <nav v-if="settingsAvailable && user.id !== '0'" class="navigation-footer" :aria-label="tr('navigation.app.settingsDaoHang')">
        <SidebarLink to="/settings" :label="tr('navigation.app.settings')" icon="gear" :active="activeNavigationPath === '/settings'" :compact="compactNavigation" />
      </nav>
    </aside>
    <div class="app-content" :inert="mobileNavigation && navigationOpen">
      <header class="app-header" :class="{ 'ai-page-header': route.name === 'ai-chat' }">
        <div v-if="route.name === 'ai-chat'" id="ai-page-tools" />
        <button
          v-if="mobileNavigation && !compactAIHeader"
          ref="navigationToggle"
          class="navigation-toggle"
          :aria-label="tr('navigation.app.openDaoHang')"
          :title="tr('navigation.app.openDaoHang')"
          aria-controls="app-navigation"
          :aria-expanded="navigationOpen"
          @click="toggleNavigation"
        >
          <AppIcon name="menu" :size="20" />
        </button>
        <nav v-if="route.name !== 'ai-chat'" class="breadcrumb" :aria-label="tr('navigation.app.yeMianWeiZhi')">
          <span v-if="pageSection" class="breadcrumb-section">{{ pageSection }} <span aria-hidden="true">/</span></span>
          <h1 aria-current="page">{{ pageTitle }}</h1>
        </nav>
        <div class="header-user" :inert="aiHistoryOnTop">
          <template v-if="consoleRuntime.showStandardHeaderActions">
            <ConsoleContextLink
              v-if="!compactAIHeader"
              class="workspace-entry"
              :to="workspaceURL()"
              :aria-label="tr('navigation.app.openWorkspace')"
              :title="tr('navigation.app.zaiXinBiaoQianYeOpenWorkspace')"
            >
              <svg viewBox="0 0 20 20" fill="none" aria-hidden="true">
                <rect x="2" y="3" width="16" height="14" rx="2" />
                <path d="m6 7 3 3-3 3m5 0h3" />
              </svg>
            </ConsoleContextLink>
            <LanguagePicker
              v-if="user?.id !== '0' && !compactAIHeader"
              :disabled="changingLanguage"
              @select="changeLanguage"
            />
            <UserMenu />
          </template>
        </div>
      </header>
      <main ref="mainContent" class="app-main" :class="{ 'app-main-chat': route.name === 'ai-chat' }">
        <RouterView />
      </main>
    </div>
  </div>
  <FileTransferHost v-if="user" />
  <ConfirmationHost />
  <GlobalWatermark :dark="isWorkspace" />
</template>

<style scoped>
.boot {
  min-height: 100vh;
  display: grid;
  place-items: center;
  color: var(--oc-muted);
  font-size: 13px;
}

.standalone-workspace {
  height: 100dvh;
  overflow: hidden;
  background-position: center;
  background-size: cover;
}

.app-shell {
  height: 100dvh;
  display: flex;
  background: var(--oc-bg);
  background-position: center;
  background-size: cover;
}

.app-sidebar {
  position: relative;
  width: 208px;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--oc-surface);
  border-right: 1px solid var(--oc-border);
  min-height: 0;
  transition: width var(--oc-sidebar-motion);
}

.app-sidebar.is-compact {
  width: 56px;
}

.navigation-brand {
  height: 56px;
  padding: 0 12px 0 16px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-shrink: 0;
  transition: padding-left var(--oc-sidebar-motion);
}

.is-compact .navigation-brand {
  padding-left: 0;
}

.navigation-toggle,
.navigation-close {
  display: grid;
  place-items: center;
  flex-shrink: 0;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  cursor: pointer;
}

.navigation-toggle:hover,
.navigation-close:hover {
  color: var(--oc-text);
  background: var(--oc-hover);
}

.brand {
  display: flex;
  align-items: center;
  flex: 0 1 132px;
  min-width: 0;
  overflow: clip;
  text-decoration: none;
  transition: opacity var(--oc-sidebar-fade);
}

.brand :deep(.brand-logo) {
  width: 132px;
  max-width: none;
}

.is-compact .brand {
  opacity: 0;
}

.navigation-groups {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  padding: 6px 10px 12px;
}

.app-nav + .app-nav {
  margin-top: 12px;
}

.nav-section {
  position: relative;
  display: flex;
  align-items: center;
  height: 26px;
  padding-inline: 12px;
  overflow: clip;
  color: var(--oc-muted);
  font-size: 11px;
  white-space: nowrap;
  transition: height var(--oc-sidebar-motion);
}

.navigation-groups,
.navigation-footer {
  transition: padding-inline var(--oc-sidebar-motion);
}

.is-compact .navigation-groups,
.is-compact .navigation-footer {
  padding-inline: 8px;
}

.is-compact .nav-section {
  height: 0;
}

.is-compact .app-nav + .app-nav .nav-section {
  height: 11px;
}

.app-nav + .app-nav .nav-section::after {
  content: '';
  position: absolute;
  top: 0;
  left: 50%;
  width: 18px;
  height: 1px;
  background: var(--oc-border);
  opacity: 0;
  transform: translateX(-50%);
  transition: opacity var(--oc-sidebar-fade);
}

.is-compact .app-nav + .app-nav .nav-section::after {
  opacity: 1;
}

.navigation-footer {
  padding: 8px 10px;
  border-top: 1px solid var(--oc-border);
}

.workspace-entry svg {
  width: 20px;
  height: 20px;
  stroke: currentColor;
  stroke-width: 1.5;
}

.app-content {
  --ai-history-width: 232px;
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.app-header {
  display: flex;
  align-items: center;
  height: 56px;
  flex-shrink: 0;
  padding: 0 28px;
  background: var(--oc-surface);
  border-bottom: 1px solid var(--oc-border);
}

.app-header.ai-page-header {
  padding-left: env(safe-area-inset-left, 0);
}

#ai-page-tools {
  flex: 1;
  min-width: 0;
}

.breadcrumb {
  display: flex;
  align-items: baseline;
  min-width: 0;
  color: var(--oc-secondary);
  font-size: 13px;
}

.breadcrumb-section {
  flex-shrink: 0;
}

.breadcrumb-section span {
  padding: 0 10px;
  color: var(--oc-muted);
}

.breadcrumb h1 {
  margin: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font: inherit;
  color: var(--oc-text);
  font-weight: 500;
}

.header-user {
  margin-left: auto;
  display: flex;
  align-items: center;
  gap: 10px;
}

.header-user :deep(.topbar-chevron) {
  flex: none;
  width: 14px;
  height: 14px;
  color: var(--oc-muted);
  transform-origin: center;
}

.header-user :deep([aria-expanded='true'] .topbar-chevron) {
  transform: rotate(180deg);
}

@media (prefers-reduced-motion: no-preference) {
  .header-user :deep(.topbar-chevron) {
    transition: transform 160ms ease;
  }
}

.workspace-entry {
  display: grid;
  place-items: center;
  width: 34px;
  height: 34px;
  margin-right: 12px;
  color: var(--oc-secondary);
  border-radius: 5px;
}

.workspace-entry:hover {
  color: var(--oc-primary);
  background: var(--oc-hover);
}

.app-main {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 24px 28px;
  background: var(--oc-surface);
}

.app-main.app-main-chat {
  padding: 0;
  overflow: hidden;
}

.app-main:has(> .settings-layout) {
  padding-bottom: 0;
}

@media (min-width: 1151px) {
  .app-main:has(> .split-space) {
    padding-bottom: 4px;
  }
}

@media (max-width: 1000px) {
  .app-content {
    --ai-history-width: 180px;
  }
}

@media (max-width: 900px) {
  .navigation-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1000;
    border: 0;
    background: rgb(15 23 42 / 38%);
    touch-action: none;
    opacity: 0;
    visibility: hidden;
    transition: opacity var(--oc-sidebar-fade),
      visibility 0s linear var(--oc-sidebar-duration);
  }

  .navigation-open .navigation-backdrop {
    opacity: 1;
    visibility: visible;
    transition-delay: 0s;
  }

  .app-sidebar {
    --drawer-shadow-strength: 0;
    position: fixed;
    inset: 0 auto 0 0;
    z-index: 1001;
    width: min(300px, calc(100vw - 44px));
    max-height: 100dvh;
    padding-top: env(safe-area-inset-top);
    padding-bottom: calc(20px + env(safe-area-inset-bottom));
    padding-left: env(safe-area-inset-left);
    visibility: hidden;
    transform: translateX(-100%);
    transition: transform var(--oc-sidebar-motion),
      visibility 0s linear var(--oc-sidebar-duration);
    background: var(--oc-surface);
    box-shadow: 8px 0 32px rgb(15 23 42 / calc(0.12 * var(--drawer-shadow-strength)));
  }

  .app-sidebar.is-open {
    --drawer-shadow-strength: 1;
    visibility: visible;
    transform: translateX(0);
    transition-delay: 0s;
  }

  .app-shell[data-dragging-drawer='navigation'] .app-sidebar,
  .app-shell[data-dragging-drawer='history'] :deep(#ai-history-panel) {
    --drawer-shadow-strength: var(--drawer-swipe-shadow);
    transform: translateX(var(--drawer-swipe-offset));
    visibility: visible;
    transition: none;
  }

  .app-shell[data-dragging-drawer='navigation'] .navigation-backdrop,
  .app-shell[data-dragging-drawer='history'] :deep(.history-backdrop) {
    opacity: var(--drawer-swipe-opacity);
    visibility: visible;
    transition: none;
  }

  .navigation-open .app-main {
    overflow: hidden;
  }

  .navigation-toggle,
  .navigation-close {
    display: grid;
    width: 44px;
    height: 44px;
  }

  .navigation-brand {
    padding-inline: 20px 10px;
  }

  .breadcrumb-section {
    display: none;
  }

  .breadcrumb {
    margin-left: 6px;
    font-size: 14px;
  }

  .app-header {
    height: calc(56px + env(safe-area-inset-top));
    padding-top: env(safe-area-inset-top);
    padding-right: max(12px, env(safe-area-inset-right));
    padding-left: max(8px, env(safe-area-inset-left));
  }

  .header-user {
    flex-shrink: 0;
    gap: 4px;
    padding-left: 8px;
  }

  .workspace-entry {
    width: 40px;
    height: 44px;
    margin-right: 0;
  }

  .app-main {
    padding: 20px max(16px, env(safe-area-inset-right)) calc(20px + env(safe-area-inset-bottom)) max(16px, env(safe-area-inset-left));
    overscroll-behavior-y: contain;
  }

  .app-main.app-main-chat {
    padding: 0;
  }
}
</style>
