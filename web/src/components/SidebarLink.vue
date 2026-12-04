<script setup lang="ts">
import AppIcon from './AppIcon.vue'

defineProps<{
  to: string
  label: string
  icon: string
  active: boolean
  compact: boolean
}>()
</script>

<template>
  <el-tooltip
    :content="label"
    :disabled="!compact"
    :trigger="['hover', 'focus']"
    placement="right"
    :show-after="0"
    :hide-after="0"
    :show-arrow="false"
    :persistent="false"
  >
    <RouterLink
      :to="to"
      class="sidebar-link"
      :class="{ active, compact }"
      :aria-current="active ? 'page' : undefined"
      :aria-label="label"
    >
      <AppIcon :name="icon" :size="20" />
      <span aria-hidden="true">{{ label }}</span>
    </RouterLink>
  </el-tooltip>
</template>

<style scoped>
.sidebar-link {
  display: flex;
  align-items: center;
  gap: 12px;
  min-height: 38px;
  padding: 7px 12px;
  border-radius: 6px;
  color: var(--oc-secondary);
  font-size: 13px;
  font-weight: 400;
  text-decoration: none;
  white-space: nowrap;
  overflow: clip;
  transition: padding-inline var(--oc-sidebar-motion);
}
.sidebar-link svg {
  flex: none;
}
.sidebar-link span {
  transition: opacity var(--oc-sidebar-fade);
}
.sidebar-link:hover {
  color: var(--oc-text);
  background: var(--oc-hover);
}
.sidebar-link.active {
  color: var(--oc-primary);
  background: var(--oc-selected);
}
.sidebar-link.compact {
  padding-inline: 9.5px;
}
.sidebar-link.compact span {
  opacity: 0;
}
@media (max-width: 900px) {
  .sidebar-link {
    min-height: 44px;
    font-size: 14px;
  }
}
</style>
