<script setup lang="ts">
import { locale, tr, type Locale, type MessageKey } from '@/i18n'
import { signInNavigationLabel } from '@/i18n/de-DE/navigation'
import { settingsNavigationLabels as esNavigationLabels } from '@/i18n/es-ES/navigation'
import { settingsNavigationLabels as frNavigationLabels } from '@/i18n/fr-FR/navigation'
import { settingsNavigationLabels as ptNavigationLabels } from '@/i18n/pt-BR/navigation'
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { isNavigationFailure, NavigationFailureType, RouterLink, useRoute, useRouter } from 'vue-router'
import { useAuth } from '@/stores/auth'
import { settingsSections } from '@/settingsSections'
import { useSettingsLeaveGuard } from '@/settingsDrafts'
import AppIcon from '@/components/AppIcon.vue'

useSettingsLeaveGuard()
const { user } = useAuth()
const router = useRouter()
const route = useRoute()
const sections = settingsSections.map(section => ({ ...section, view: defineAsyncComponent(section.load) }))

const navigationLabels: Partial<Record<Locale, Partial<Record<MessageKey, string>>>> = {
  'de-DE': { 'navigation.settingsSections.signInRenZhengConfig': signInNavigationLabel },
  'es-ES': esNavigationLabels,
  'fr-FR': frNavigationLabels,
  'pt-BR': ptNavigationLabels,
}

function settingsNavigationLabel(key: MessageKey) {
  return navigationLabels[locale.value]?.[key] ?? tr(key)
}
const isAdmin = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
const visibleSections = computed(() => sections.filter(section => !section.requiresAdmin || isAdmin.value))
const active = ref(String(route.name))
const contents = ref<HTMLElement>()
const directory = ref<HTMLElement>()
const indicator = ref<HTMLElement>()
let observer: ResizeObserver | undefined
let frame = 0
let jumpFrame = 0

// Keep an explicit destination aligned while chunks, images and forms above it load.
// A reader taking control of the document releases that anchor.
let anchor: HTMLElement | undefined
let anchorTop = 0
let scrollRoute = ''

function releaseAnchor() {
  anchor = undefined
  if (jumpFrame) {
    cancelAnimationFrame(jumpFrame)
    jumpFrame = 0
    readScrollPosition(true)
  }
}

function directoryPosition(name: string) {
  const nav = directory.value
  const marker = indicator.value
  const link = nav?.querySelector<HTMLElement>(`[data-settings-link="${name}"]`)
  if (!nav?.clientHeight || !marker || !link) return
  const top = link.offsetTop
  const scrollTop = Math.min(top, Math.max(nav.scrollTop, top + link.offsetHeight - nav.clientHeight))
  return { nav, marker, top, height: link.offsetHeight, scrollTop }
}

function easedProgress(elapsed: number, duration: number) {
  const time = Math.min(1, Math.max(0, elapsed / duration))
  // Peak speed arrives one third of the way in. By the end both speed and acceleration are zero.
  return time * time * (6 - 8 * time + 3 * time * time)
}

function goToSection(name: string, smooth = false) {
  const pane = contents.value
  const section = pane?.querySelector<HTMLElement>(`[data-settings-section="${name}"]`)
  if (!pane || !section) return
  cancelAnimationFrame(jumpFrame)
  jumpFrame = 0
  active.value = name
  anchor = section
  const paneStart = pane.scrollTop
  const entry = directoryPosition(name)
  const navStart = entry?.nav.scrollTop ?? 0
  let markerStart = 0
  if (entry) {
    markerStart = entry.marker.getBoundingClientRect().top - entry.nav.getBoundingClientRect().top + navStart
    entry.marker.style.transition = 'none'
    entry.marker.style.height = `${entry.height}px`
  }

  const position = (directoryProgress: number, settlingProgress: number) => {
    // Async forms can still change the destination during the jump.
    anchorTop = section.offsetTop
    const distance = anchorTop - paneStart
    // Only the last short stretch keeps moving after the marker lands. Bound it
    // by both viewport and chapter height so the destination is visible either way.
    const settlingDistance = Math.sign(distance) * Math.min(
      Math.abs(distance) / 2, pane.clientHeight / 2, section.offsetHeight / 2, 240,
    )
    pane.scrollTop = paneStart + (distance - settlingDistance) * directoryProgress
      + settlingDistance * settlingProgress
    if (entry) {
      entry.nav.scrollTop = navStart + (entry.scrollTop - navStart) * directoryProgress
      const top = markerStart + (entry.top - markerStart) * directoryProgress
      entry.marker.style.transform = `translateY(${top}px)`
    }
  }

  if (!smooth || window.matchMedia('(prefers-reduced-motion: reduce)').matches
    || Math.abs(paneStart - section.offsetTop) <= 1) {
    position(1, 1)
    return
  }

  position(0, 0)
  const start = performance.now()
  function advance(now: number) {
    const elapsed = now - start
    const settlingProgress = easedProgress(elapsed, 375)
    position(easedProgress(elapsed, 225), settlingProgress)
    jumpFrame = settlingProgress < 1 ? requestAnimationFrame(advance) : 0
    if (!jumpFrame) revealDirectoryEntry()
  }
  jumpFrame = requestAnimationFrame(advance)
}

function readScrollPosition(interrupted = false) {
  const pane = contents.value
  if (!pane || !route.meta.settings || jumpFrame) return
  if (anchor && Math.abs(pane.scrollTop - anchorTop) <= 1) return
  anchor = undefined
  const chapters = Array.from(pane.children) as HTMLElement[]
  const current = chapters.reverse().find(chapter => chapter.offsetTop <= pane.scrollTop + 20)
  const name = current?.dataset.settingsSection
  if (!name || (name === active.value && !interrupted)) return
  active.value = name
  revealDirectoryEntry(true)
  if (name === route.name) return
  scrollRoute = name
  void router.replace({ name, query: route.query }).finally(() => {
    if (scrollRoute === name) scrollRoute = ''
  })
}

function trackScroll() {
  if (!frame) {
    frame = requestAnimationFrame(() => {
      frame = 0
      readScrollPosition()
    })
  }
}

function layoutChanged(changes: ResizeObserverEntry[]) {
  if (jumpFrame) return
  if (changes.some(change => change.target === directory.value)) revealDirectoryEntry()
  if (anchor) {
    if (anchor.offsetTop !== anchorTop) goToSection(active.value)
  } else {
    trackScroll()
  }
}

function revealDirectoryEntry(smooth = false) {
  const entry = directoryPosition(active.value)
  if (!entry) return
  const animate = smooth && !window.matchMedia('(prefers-reduced-motion: reduce)').matches
  entry.marker.style.transition = animate ? '' : 'none'
  entry.marker.style.height = `${entry.height}px`
  entry.marker.style.transform = `translateY(${entry.top}px)`
  entry.nav.scrollTo({ top: entry.scrollTop, behavior: animate ? 'smooth' : 'instant' })
}

const removeNavigationHook = router.afterEach((to, from, failure) => {
  if (!to.meta.settings || !contents.value) return
  const repeated = isNavigationFailure(failure, NavigationFailureType.duplicated)
  if (failure && !repeated) return
  const name = String(to.name)
  if (!repeated && scrollRoute === name) return
  goToSection(name, Boolean(from.meta.settings))
})

function observeChapters() {
  const pane = contents.value
  if (!pane || !observer) return
  observer.disconnect()
  observer.observe(pane)
  if (directory.value) observer.observe(directory.value)
  for (const chapter of pane.children) observer.observe(chapter)
  goToSection(String(route.name))
}

watch([visibleSections, () => user.value?.id], observeChapters, { flush: 'post' })
watch(isAdmin, allowed => {
  if (!allowed && user.value && route.meta.requiresAdmin) void router.replace({ name: 'account-security' })
})
onMounted(() => {
  observer = new ResizeObserver(layoutChanged)
  observeChapters()
})
onBeforeUnmount(() => {
  observer?.disconnect()
  removeNavigationHook()
  cancelAnimationFrame(frame)
  cancelAnimationFrame(jumpFrame)
})
</script>

<template>
  <div v-if="user && user.id !== '0'" class="oc-page settings-layout">
    <nav ref="directory" class="settings-navigation" :aria-label="tr('settings.systemSettingsView.settingsFenLei')">
      <RouterLink
        v-for="section in visibleSections"
        :key="section.name"
        v-slot="{ href, navigate }"
        :to="{ name: section.name }"
        custom
      >
        <a
          :href="href"
          :data-settings-link="section.name"
          :aria-current="active === section.name ? 'location' : undefined"
          @click="navigate"
        >{{ settingsNavigationLabel(section.titleKey) }}</a>
      </RouterLink>
      <span
        ref="indicator"
        class="directory-indicator"
        aria-hidden="true"
      />
    </nav>
    <div class="settings-compact-navigation">
      <select
        :aria-label="tr('settings.systemSettingsView.settingsFenLei')"
        :value="active"
        @change="router.push({ name: ($event.target as HTMLSelectElement).value })"
      >
        <option v-for="section in visibleSections" :key="section.name" :value="section.name">{{ settingsNavigationLabel(section.titleKey) }}</option>
      </select>
      <AppIcon name="chevronDown" :size="16" />
    </div>
    <div
      ref="contents"
      class="settings-content"
      data-hide-vertical-scrollbar
      tabindex="0"
      role="region"
      :aria-label="tr('settings.systemSettingsView.settingsContent')"
      @scroll.passive="trackScroll"
      @wheel.passive="releaseAnchor"
      @touchstart.passive="releaseAnchor"
      @pointerdown="releaseAnchor"
      @keydown="releaseAnchor"
    >
      <section
        v-for="section in visibleSections"
        :id="'settings-' + section.path"
        :key="section.name"
        :data-settings-section="section.name"
        class="settings-chapter"
      >
        <h2 v-if="section.name !== 'authorized-apps'" class="chapter-title">{{ tr(section.titleKey) }}</h2>
        <component :is="section.view" :key="user.id" />
      </section>
    </div>
  </div>
</template>

<style scoped>
.settings-layout {
  display: grid;
  grid-template-columns: 160px minmax(0, 1fr);
  grid-template-rows: minmax(0, 1fr);
  gap: 28px;
  height: 100%;
}

.settings-navigation {
  position: relative;
  align-self: start;
  max-height: 100%;
  overflow-y: auto;
  overscroll-behavior: contain;
  --directory-gutter: 10px;
  --track-width: 1px;
  --indicator-width: 3px;
  padding: 2px var(--directory-gutter) 2px 0;
}

.settings-navigation a {
  display: block;
  padding: 8px 10px;
  border-inline-end: var(--track-width) solid var(--oc-border);
  color: var(--oc-secondary);
  font-size: 13px;
  font-weight: 400;
  text-decoration: none;
}

.settings-navigation a:hover {
  color: var(--oc-text);
  background: var(--oc-hover);
}

.settings-navigation a[aria-current] {
  color: var(--oc-primary);
}

/* The directory scrolls with this single marker, including during a jump
   between distant chapters. */
.directory-indicator {
  position: absolute;
  top: 0;
  inset-inline-end: calc(var(--directory-gutter) + (var(--track-width) - var(--indicator-width)) / 2);
  width: var(--indicator-width);
  border-radius: 2px;
  background: var(--oc-primary);
  pointer-events: none;
  transition: transform 210ms ease-out;
}

@media (prefers-reduced-motion: reduce) {
  .directory-indicator {
    transition: none;
  }
}

.settings-content {
  position: relative;
  min-width: 0;
  min-height: 0;
  overflow: auto;
  overscroll-behavior: contain;
  overflow-anchor: none;
}

.settings-content:focus-visible {
  outline-offset: -2px;
}

.settings-chapter {
  display: flow-root;
}

.settings-chapter:not(:last-child) {
  margin-bottom: 28px;
  padding-bottom: 28px;
  border-bottom: 1px solid var(--oc-border);
}

.settings-chapter:last-child {
  min-height: 100%;
  padding-bottom: env(safe-area-inset-bottom, 0px);
}

.chapter-title {
  margin: 0 0 18px;
  color: var(--oc-text);
  font-size: 18px;
  line-height: 1.4;
  font-weight: 600;
}

.settings-chapter > :deep(section) {
  margin-top: 0;
  padding-top: 0;
}

.settings-content :deep(.settings-form-actions) {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 24px;
}

.settings-content :deep(.settings-form-actions .el-button + .el-button) {
  margin-left: 0;
}

.settings-compact-navigation {
  display: none;
}

@media (max-width: 760px) {
  .settings-layout {
    grid-template-columns: minmax(0, 1fr);
    grid-template-rows: auto minmax(0, 1fr);
    gap: 16px;
  }

  .settings-navigation {
    display: none;
  }

  .settings-compact-navigation {
    display: flex;
    position: relative;
    align-items: center;
  }

  .settings-compact-navigation select {
    appearance: none;
    width: 100%;
    min-height: 44px;
    padding: 0 36px 0 12px;
    border: 1px solid var(--oc-border);
    border-radius: 5px;
    background: var(--oc-surface);
    color: var(--oc-text);
    font: inherit;
  }

  .settings-compact-navigation svg {
    position: absolute;
    right: 12px;
    pointer-events: none;
  }
}
</style>
