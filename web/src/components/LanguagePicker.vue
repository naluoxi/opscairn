<script setup lang="ts">
import { computed, ref } from 'vue'
import AppDropdown from './AppDropdown.vue'
import AppDropdownItem from './AppDropdownItem.vue'
import AppIcon from './AppIcon.vue'
import { languageOptions, locale, tr, type Locale } from '@/i18n'

defineProps<{ disabled?: boolean }>()
const emit = defineEmits<{ select: [value: Locale] }>()
const mouseHover = ref(false)
const activeLabel = computed(() => languageOptions.find(item => item.value === locale.value)?.label ?? '')
</script>

<template>
  <AppDropdown
    class="language-picker"
    :disabled="disabled"
    :label="tr('common.languagePicker.chooseLanguage')"
    keep-text-visible
    focus-selected
  >
    <template #trigger="{ trigger }">
      <button
        v-bind="trigger"
        class="language-trigger"
        :class="{ 'mouse-hover': mouseHover }"
        data-testid="language-trigger"
        type="button"
        :aria-label="tr('common.languagePicker.currentLanguage', { language: activeLabel })"
        @pointerenter="mouseHover = $event.pointerType === 'mouse'"
        @pointerleave="mouseHover = false"
      >
        <AppIcon name="globe" :size="15" />
        <span>{{ activeLabel }}</span>
        <AppIcon name="chevronDown" :size="12" class="language-chevron topbar-chevron" />
      </button>
    </template>
    <AppDropdownItem
      v-for="item in languageOptions"
      :key="item.value"
      role="menuitemradio"
      :lang="item.value"
      :aria-checked="item.value === locale"
      @click="emit('select', item.value)"
    >
      {{ item.label }}
      <AppIcon v-if="item.value === locale" name="check" :size="14" />
    </AppDropdownItem>
  </AppDropdown>
</template>

<style scoped>
.language-picker {
  --personal-text-alpha: 100%;
  position: relative;
  flex: none;
}
.language-trigger {
  display: flex;
  align-items: center;
  gap: 6px;
  border: 0;
  border-radius: var(--oc-radius-control);
  color: var(--oc-secondary);
  font: inherit;
  white-space: nowrap;
  cursor: pointer;
}
.language-trigger {
  --language-hover-fill: color-mix(in srgb, var(--oc-button-hover-bg) var(--wallpaper-strong, 100%), transparent);
  min-height: 34px;
  padding: 0 8px;
  background: transparent;
  font-size: 13px;
}
.language-trigger.mouse-hover:hover {
  background: var(--language-hover-fill);
}
.language-trigger[aria-disabled='true'] {
  opacity: .65;
  cursor: default;
}
.language-trigger:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 2px;
}
.language-chevron {
  color: var(--oc-muted);
}
</style>
