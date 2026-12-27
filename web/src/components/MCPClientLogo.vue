<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { AuthorizedApp } from '@/apis/mcp'

const props = defineProps<{
  registration: AuthorizedApp['registration']
  grantId?: string
  requestId?: string
}>()

const src = computed(() => {
  if (props.registration !== 'cimd') return
  if (props.requestId) return `/api/oauth/consent/logo?request_id=${encodeURIComponent(props.requestId)}`
  if (props.grantId) return `/api/oauth/grants/${encodeURIComponent(props.grantId)}/logo`
})
const loaded = ref(false)
watch(src, () => { loaded.value = false })
</script>

<template>
  <span class="client-logo" :class="{ large: requestId }" aria-hidden="true">
    <svg
      v-if="!loaded" :width="requestId ? 32 : 28" :height="requestId ? 32 : 28"
      viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"
    >
      <g transform="rotate(-45 12 12)">
        <path stroke="#25364b" stroke-width="2.8" d="M-1 12h5" />
        <path stroke="#2769eb" stroke-width="2.8" d="M20 12h5" />
        <path stroke="#25364b" stroke-width="2.1" d="M9 9.95h5.5M9 14.05h5.5" />
        <path fill="#25364b" d="M10 7v10H8a5 5 0 0 1 0-10Z" />
        <path fill="#2769eb" d="M14 7v10h2a5 5 0 0 0 0-10Z" />
        <path stroke="#25364b" stroke-width="2.15" d="M9 6.85v10.3" />
        <path stroke="#2769eb" stroke-width="2.15" d="M15 6.85v10.3" />
      </g>
    </svg>
    <img
      v-if="src" v-show="loaded" :key="src" :src="src" alt="" referrerpolicy="no-referrer"
      @load="loaded = true" @error="loaded = false"
    />
  </span>
</template>

<style scoped>
.client-logo {
  display: inline-grid;
  grid-template: 100% / 100%;
  place-items: center;
  flex: none;
  width: 36px;
  height: 36px;
  border-radius: 8px;
  background: var(--oc-bg);
}
.large { width: 40px; height: 40px; }
img { width: 100%; height: 100%; object-fit: contain; border-radius: inherit; background: #fff; }
@media (max-width: 700px) {
  .client-logo:not(.large) { width: 30px; height: 30px; }
  .client-logo:not(.large) svg { width: 22px; height: 22px; }
}
</style>
