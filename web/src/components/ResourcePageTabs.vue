<script setup lang="ts">
import { tr } from '@/i18n'
import SegmentedControl from './SegmentedControl.vue'
defineProps<{ section: 'assets' | 'memories' }>()
</script>

<template>
  <SegmentedControl navigation class="resource-tabs" :aria-label="section === 'assets' ? tr('navigation.resourcePageTabs.assetType') : tr('navigation.resourcePageTabs.memoryType')">
    <template v-if="section === 'assets'">
      <RouterLink to="/assets/hosts">{{ tr('navigation.resourcePageTabs.host') }}</RouterLink>
      <RouterLink to="/databases">{{ tr('navigation.resourcePageTabs.database') }}</RouterLink>
    </template>
    <template v-else>
      <RouterLink to="/memories/personal">{{ tr('navigation.resourcePageTabs.personalMemory') }}</RouterLink>
      <RouterLink to="/memories/environment">{{ tr('navigation.resourcePageTabs.environmentMemory') }}</RouterLink>
    </template>
  </SegmentedControl>
</template>
