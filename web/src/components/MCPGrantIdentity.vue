<script setup lang="ts">
import type { AuthorizedApp } from '@/apis/mcp'
import MCPClientLogo from './MCPClientLogo.vue'

defineProps<{ app: AuthorizedApp }>()
</script>

<template>
  <div class="identity">
    <MCPClientLogo :registration="app.registration" :grant-id="app.id" />
    <div>
      <strong><bdi>{{ app.client_name }}</bdi></strong>
      <bdi v-if="app.note" class="note">{{ app.note }}</bdi>
    </div>
  </div>
</template>

<style scoped>
.identity { display: flex; align-items: center; gap: 12px; overflow-wrap: anywhere; line-height: 1.55; }
strong { color: var(--oc-text); font-size: 15px; }
.note { display: block; color: var(--oc-secondary); font-size: 13px; }
</style>
