<script setup lang="ts">
import { tr } from '@/i18n'
import AppIcon from './AppIcon.vue'

defineProps<{ running: boolean; visible: boolean }>()
defineEmits<{ jump: [event: MouseEvent] }>()
</script>

<template>
  <div class="jump-anchor">
    <Transition name="jump">
      <button v-if="visible" type="button" class="jump-end" :class="{ running }"
        :aria-label="tr('ai.aiChatView.jumpToEnd')" @click="$emit('jump', $event)">
        <span class="bubble" aria-hidden="true">
          <span class="dots"><i /><i /><i /></span>
          <AppIcon class="arrow" name="arrowDown" :size="19" />
        </span>
      </button>
    </Transition>
  </div>
</template>

<style scoped>
.jump-anchor {
  position: relative;
  flex: 0 0 0;
  z-index: 2;
  margin-inline-end: var(--ai-scrollbar-width, 0px);
}
.jump-end {
  position: absolute;
  left: 50%;
  bottom: 6px;
  translate: -50% 0;
  display: grid;
  place-items: center;
  width: 60px;
  height: 46px;
  padding: 0;
  border: 0;
  background: none;
  cursor: pointer;
  touch-action: manipulation;
}
.bubble {
  --morph: 360ms cubic-bezier(.32, 1.52, .48, 1);
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
  border-radius: 24px;
  color: var(--oc-text);
  background: var(--oc-surface);
  box-shadow: 0 2px 6px rgb(0 0 0 / 9%), 0 6px 20px rgb(0 0 0 / 10%);
  transition: width var(--morph), height var(--morph), transform 180ms, color 180ms;
}
.arrow { stroke-width: 2.4; }
.arrow, .dots {
  grid-area: 1 / 1;
  transition: opacity 160ms, transform 260ms cubic-bezier(.2, .9, .3, 1.2);
}
.dots {
  display: flex;
  gap: 4px;
  opacity: 0;
  transform: scale(.48);
}
.dots i {
  width: 5px;
  height: 5px;
  border-radius: 50%;
  background: var(--oc-primary);
}
@keyframes breathe {
  0%, 66%, 100% { opacity: .38; transform: scale(.82); }
  33% { opacity: 1; transform: translateY(-1.5px) scale(1.15); }
}
@media (width > 900px) and (hover: hover) and (pointer: fine) {
  .running .dots i { animation: breathe 1.35s ease-in-out infinite; }
  .running .dots i:nth-child(2) { animation-delay: -1.19s; }
  .running .dots i:nth-child(3) { animation-delay: -1.03s; }
  .running:not(:focus-visible, :hover) .bubble { width: 52px; height: 30px; }
  .running:not(:focus-visible, :hover) .dots { opacity: 1; transform: scale(1); }
  .running:not(:focus-visible, :hover) .arrow { opacity: 0; transform: translateY(-4px) scale(.5); }
  .jump-end:hover .bubble { color: var(--oc-primary); }
}
.jump-end:active .bubble { transform: scale(.93); }
.jump-end:focus-visible { outline: none; }
.jump-end:focus-visible .bubble { outline: 2px solid var(--oc-primary); outline-offset: 3px; }
.jump-enter-active, .jump-leave-active { transition: opacity 160ms, transform 200ms; }
.jump-enter-from, .jump-leave-to { opacity: 0; transform: translateY(5px) scale(.92); pointer-events: none; }
@media (prefers-reduced-motion: reduce) {
  .jump-end, .bubble, .arrow, .dots { transition: none; }
  .running .dots i { animation: none; }
}
</style>
