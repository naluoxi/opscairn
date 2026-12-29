<script setup lang="ts">
import { computed } from 'vue'
import horizontalLight from '@/assets/brand/opscairn-b/svg/light/opscairn-horizontal.svg'
import horizontalDark from '@/assets/brand/opscairn-b/svg/dark/opscairn-horizontal.svg'
import compactLight from '@/assets/brand/opscairn-b/svg/light/opscairn-horizontal-compact.svg'
import compactDark from '@/assets/brand/opscairn-b/svg/dark/opscairn-horizontal-compact.svg'
import stackedLight from '@/assets/brand/opscairn-b/svg/light/opscairn-stacked-compact.svg'
import stackedDark from '@/assets/brand/opscairn-b/svg/dark/opscairn-stacked-compact.svg'
import iconLight from '@/assets/brand/opscairn-b/svg/light/opscairn-icon.svg'
import iconDark from '@/assets/brand/opscairn-b/svg/dark/opscairn-icon.svg'

const props = withDefaults(defineProps<{
  variant?: 'horizontal' | 'compact' | 'stacked' | 'icon'
}>(), { variant: 'compact' })

const variants = {
  horizontal: { light: horizontalLight, dark: horizontalDark, width: 760, height: 220 },
  compact: { light: compactLight, dark: compactDark, width: 680, height: 160 },
  stacked: { light: stackedLight, dark: stackedDark, width: 480, height: 340 },
  icon: { light: iconLight, dark: iconDark, width: 256, height: 256 },
}
const artwork = computed(() => variants[props.variant])
</script>

<template>
  <span class="brand-logo" :class="{ 'brand-logo-icon': variant === 'icon' }" role="img" aria-label="OpsCairn">
    <img class="brand-logo-light" :src="artwork.light" :width="artwork.width" :height="artwork.height" alt="" aria-hidden="true" />
    <img class="brand-logo-dark" :src="artwork.dark" :width="artwork.width" :height="artwork.height" alt="" aria-hidden="true" />
  </span>
</template>

<style scoped>
.brand-logo {
  display: inline-block;
  flex-shrink: 0;
  width: 160px;
  max-width: 100%;
  vertical-align: middle;
}

.brand-logo-icon {
  width: 28px;
}

.brand-logo img {
  display: block;
  width: 100%;
  height: auto;
}

.brand-logo .brand-logo-dark,
:global(:is(.dark, .workspace-theme) .brand-logo .brand-logo-light) {
  display: none;
}

:global(:is(.dark, .workspace-theme) .brand-logo .brand-logo-dark) {
  display: block;
}
</style>
