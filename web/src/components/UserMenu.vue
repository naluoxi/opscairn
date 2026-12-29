<script setup lang="ts">
import { tr, type MessageKey } from '@/i18n'
import { ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { settingsSections } from '@/settingsSections'
import { useAuth } from '@/stores/auth'
import { useAppearance } from '@/stores/appearance'
import { usePanelAbout } from '@/composables/usePanelAbout'
import AboutDialog from './AboutDialog.vue'
import AppIcon from './AppIcon.vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'

const { user, logout } = useAuth()
const { effectivePersonalAppearance } = useAppearance()
const router = useRouter()
const shortcutLabels: Partial<Record<string, MessageKey>> = {
  'account-security': 'account.userMenu.accountSecurity',
  'terminal-settings': 'account.userMenu.terminalSettings',
  'appearance-settings': 'account.userMenu.appearance',
}
const settingsShortcuts = settingsSections.flatMap(({ name }) => {
  const label = shortcutLabels[name]
  return label ? [{ name, label }] : []
})
const { aboutOpen, shown, about, admin, notify } = usePanelAbout(user)

const avatarFailed = ref(false)
watch(() => effectivePersonalAppearance.value.media.avatar?.url, () => { avatarFailed.value = false })

function avatarError(event: Event) {
  if ((event.target as HTMLImageElement).getAttribute('src') === effectivePersonalAppearance.value.media.avatar?.url) avatarFailed.value = true
}

async function choose(command: string) {
  if (command === 'about') aboutOpen.value = true
  else if (command === 'logout') await logout()
  else await router.push({ name: command })
}
</script>

<template>
  <template v-if="user">
    <AppDropdown @command="choose" keep-text-visible>
      <template #trigger="{ trigger }">
        <button
          v-bind="trigger"
          type="button"
          class="user-menu-trigger"
          :aria-description="notify ? tr('account.about.update') : undefined"
          :aria-label="tr('account.userMenu.geRenCaiDan')"
        >
          <span class="user-avatar" aria-hidden="true">
            <img
              v-if="effectivePersonalAppearance.media.avatar && !avatarFailed"
              :key="effectivePersonalAppearance.media.avatar.url"
              :src="effectivePersonalAppearance.media.avatar.url"
              alt=""
              @error="avatarError"
            />
            <template v-else>{{ user.username.slice(0, 1).toUpperCase() }}</template>
          </span>
          <span v-if="notify" class="user-update-dot" aria-hidden="true" />
          <span class="user-display-name">{{ user.nickname || user.username }}</span>
          <AppIcon name="chevronDown" :size="14" class="topbar-chevron" />
        </button>
      </template>
      <template v-if="user.id !== '0'">
        <AppDropdownItem v-for="shortcut in settingsShortcuts" :key="shortcut.name" :command="shortcut.name">
          {{ tr(shortcut.label) }}
        </AppDropdownItem>
      </template>
      <AppDropdownItem command="about" :aria-description="notify ? tr('account.about.update') : undefined">
        {{ tr('account.about.title') }}
        <span v-if="notify" class="user-update-dot" aria-hidden="true" />
      </AppDropdownItem>
      <AppDropdownItem command="logout" divided>{{ tr('account.userMenu.signOut') }}</AppDropdownItem>
    </AppDropdown>
    <AboutDialog v-model="aboutOpen" :info="about" :admin="admin" @opened="shown = true" />
  </template>
</template>

<style scoped>
.user-menu-trigger {
  position: relative;
  --personal-text-alpha: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  cursor: pointer;
}

.user-menu-trigger:hover {
  background: var(--oc-hover);
}

.user-update-dot {
  margin-left: auto;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--oc-danger);
}

.user-menu-trigger .user-update-dot {
  position: absolute;
  top: 3px;
  left: 23px;
  box-shadow: 0 0 0 2px var(--oc-surface);
}

.user-avatar {
  width: 26px;
  height: 26px;
  display: grid;
  place-items: center;
  border-radius: 50%;
  background: var(--oc-selected);
  color: var(--oc-primary);
  font-size: 12px;
  overflow: hidden;
}

.user-avatar img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.user-display-name {
  max-width: 180px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 13px;
}

@media (max-width: 760px) {
  .user-display-name {
    display: none;
  }
}
</style>
