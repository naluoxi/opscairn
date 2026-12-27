<script setup lang="ts">
import { tr } from '@/i18n'
import AppIcon from './AppIcon.vue'

defineProps<{ name: string; busy: boolean; feedback?: 'saving' | 'saved' | 'failed' }>()
defineEmits<{ move: [event: PointerEvent | KeyboardEvent] }>()
</script>

<template>
  <button
    type="button"
    class="asset-order-handle"
    :class="feedback && `is-${feedback}`"
    :aria-label="tr('common.assetOrder.move', { name })"
    :title="tr('common.assetOrder.move', { name })"
    :aria-disabled="busy"
    aria-keyshortcuts="ArrowUp ArrowDown"
    @pointerdown.stop="$emit('move', $event)"
    @keydown.up.down.prevent.stop="$emit('move', $event)"
    @click.stop
  >
    <AppIcon v-if="feedback === 'saved'" name="check" :size="16" />
    <AppIcon v-else-if="feedback === 'failed'" name="close" :size="16" />
    <span v-else-if="feedback === 'saving'" class="asset-order-spinner" />
    <svg v-else width="16" height="20" viewBox="0 0 16 20" fill="currentColor" aria-hidden="true">
      <g v-for="x in [5, 11]" :key="x">
        <circle v-for="y in [4, 10, 16]" :key="y" :cx="x" :cy="y" r="1.5" />
      </g>
    </svg>
  </button>
</template>

<style>
.asset-order-handle {
  display: grid;
  place-items: center;
  flex: none;
  width: 28px;
  height: 34px;
  margin: 0 -10px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--oc-muted);
  cursor: grab;
  touch-action: none;
  user-select: none;
  -webkit-touch-callout: none;
  transition: opacity 120ms ease, color 120ms ease;
}

.asset-order-handle > * { pointer-events: none; }
.asset-order-handle[aria-disabled=true] { cursor: wait; }
.asset-order-handle:is(:hover, :focus-visible, .is-saving),
.oc-lifted .asset-order-handle { color: var(--oc-primary); }
.asset-order-handle.is-saved { color: var(--oc-success); }
.asset-order-handle.is-failed { color: var(--oc-danger); }
.asset-order-handle:focus-visible { outline: 2px solid var(--oc-primary); outline-offset: -2px; }

@media (hover: hover) and (pointer: fine) and (min-width: 1025px) {
  tr:not(:hover, .oc-lifted) .asset-order-handle:not(:focus-visible, .is-saving, .is-saved, .is-failed) { opacity: 0; }
}

@media (max-width: 1024px), (pointer: coarse) {
  .asset-order-handle { width: 40px; height: 40px; }
}

.asset-order-spinner {
  width: 14px;
  height: 14px;
  border: 2px solid currentColor;
  border-top-color: transparent;
  border-radius: 50%;
  animation: asset-order-spin 700ms linear infinite;
}
@keyframes asset-order-spin { to { transform: rotate(360deg); } }

.oc-reordering {
  cursor: grabbing;
  user-select: none;
  --lifted-surface: color-mix(in srgb, var(--oc-primary) 6%, var(--theme-oc-surface, var(--oc-surface)));
}
html:not(.personal-page-wallpaper) .oc-reordering {
  background: color-mix(in srgb, var(--oc-primary) 8%, transparent);
}

.oc-reordering .asset-order-handle { cursor: grabbing; }
.oc-reordering tr {
  translate: 0 var(--oc-row-shift);
  transition: translate 230ms cubic-bezier(.2, .8, .25, 1);
}

@media (width > 1024px) {
  /* Transforms make sticky cells repaint the fixed wallpaper at cell size.
     Start at zero so even the first move can interpolate from a numeric top. */
  html.personal-page-wallpaper tr:has(.asset-order-handle) { top: 0; }
  html.personal-page-wallpaper .oc-reordering tr:not(.oc-lifted) {
    position: relative;
    translate: none;
    top: var(--oc-row-shift, 0px);
    transition-property: top;
  }
}

.oc-reordering tr.oc-lifted {
  position: relative;
  z-index: 5;
  scale: .994;
  box-shadow: 0 6px 18px rgb(15 32 56 / 16%);
  transition: scale 150ms ease-out, box-shadow 150ms ease-out;
}
.oc-reordering tr.oc-landing {
  scale: 1;
  box-shadow: none;
  transition: translate 180ms cubic-bezier(.22, .76, .3, 1), scale 180ms ease, box-shadow 180ms ease;
}
.el-table .oc-reordering tr.oc-lifted > td.el-table__cell {
  background: var(--lifted-surface);
  transition: none;
  border-bottom-color: color-mix(in srgb, var(--oc-primary) 35%, var(--oc-border));
}
@media (max-width: 1024px) {
  .el-table .oc-reordering tr { background-color: var(--oc-surface); }
  .el-table .oc-reordering tr.oc-lifted {
    background-color: var(--lifted-surface) !important;
  }
}
@media (prefers-reduced-motion: reduce) {
  .asset-order-handle, .oc-reordering tr, .oc-reordering tr.oc-lifted { transition: none; scale: none; }
  .asset-order-spinner { animation: none; }
}
</style>
