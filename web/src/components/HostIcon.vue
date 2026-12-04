<script setup lang="ts">
import { computed } from 'vue'
import AppIcon from './AppIcon.vue'
import { hostIconURL } from '@/hostIcons'

const props = defineProps<{ iconKey?: string; framed?: boolean; dark?: boolean }>()
const image = computed(() => hostIconURL(props.iconKey, props.dark))
</script>

<template>
  <span
    class="host-icon"
    :class="{ 'oc-cell-icon': framed, 'host-icon--custom': image }"
    aria-hidden="true"
  >
    <img v-if="image" class="host-icon-image" :src="image" alt="" />
    <slot v-else>
      <AppIcon name="server" />
    </slot>
  </span>
</template>

<style scoped>
.host-icon {
  display: inline-grid;
  place-items: center;
}

.host-icon--custom.oc-cell-icon {
  border-color: transparent;
  background: transparent;
}

.host-icon-image {
  display: block;
  width: var(--host-icon-size, 24px);
  height: var(--host-icon-size, 24px);
  object-fit: contain;
}
</style>
