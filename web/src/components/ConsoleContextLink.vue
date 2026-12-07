<script setup lang="ts">
import { RouterLink } from 'vue-router'
import * as consoleRuntime from '@/consoleRuntime'

defineProps<{ to: string }>()
</script>

<template>
  <a v-if="consoleRuntime.openConsoleContextInNewTab" :href="to" target="_blank" rel="noopener">
    <slot />
  </a>
  <RouterLink v-else :to="to">
    <slot />
  </RouterLink>
</template>
