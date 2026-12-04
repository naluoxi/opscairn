<script setup lang="ts">
defineOptions({ inheritAttrs: false })
defineProps<{
  command?: string
  divided?: boolean
  disabled?: boolean
  role?: 'menuitem' | 'menuitemcheckbox' | 'menuitemradio'
}>()
</script>

<template>
  <div v-if="divided" class="app-dropdown-separator" role="separator" />
  <button
    v-bind="$attrs"
    class="app-dropdown-item"
    type="button"
    :role="role ?? 'menuitem'"
    :data-menu-command="command"
    :disabled="disabled"
    tabindex="-1"
  >
    <slot />
  </button>
</template>

<style scoped>
.app-dropdown-item {
  display: flex;
  align-items: center;
  gap: 9px;
  width: 100%;
  min-height: 36px;
  padding: 7px 11px;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: 13px;
  line-height: 1.45;
  text-align: start;
  overflow-wrap: anywhere;
  cursor: pointer;
}
.app-dropdown-item:not(:disabled, .oc-action-danger):is(:hover, :focus-visible) {
  background: var(--oc-hover);
}
.app-dropdown-item[role='menuitemradio'] {
  justify-content: space-between;
}
.app-dropdown-item[role='menuitemradio'][aria-checked='true'] {
  background: var(--oc-selected);
  color: var(--oc-primary);
}
.app-dropdown-item:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}
.app-dropdown-item:disabled {
  opacity: .44;
  cursor: default;
}
.app-dropdown-separator {
  height: 1px;
  margin: 3px 8px;
  background: var(--oc-border);
}
@media (max-width: 900px), (pointer: coarse) {
  .app-dropdown-item {
    min-height: 44px;
  }
}
</style>
