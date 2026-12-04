<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref } from 'vue'
import type { MediaSlot, PersonalAppearance } from '@/apis/appearance'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  slotName: MediaSlot
  label: string
  media: PersonalAppearance['media'][MediaSlot]
  failed: boolean
  disabled: boolean
  decoding: boolean
  initial?: string
  mask?: number
}>()
const emit = defineEmits<{
  choose: []
  remove: []
  imageError: [event: Event]
}>()
const picker = ref<HTMLButtonElement>()
const avatar = computed(() => props.slotName === 'avatar')
const selectLabel = computed(() => avatar.value ? tr('appearance.appearanceImagePicker.gengHuanTouXiang') : tr('appearance.appearanceImagePicker.choose', { label: props.label }))

function removeImage() {
  emit('remove')
  picker.value?.focus({ preventScroll: true })
}
</script>

<template>
  <div class="image-control" :class="{ avatar, dark: !avatar && slotName !== 'page' && slotName !== 'mobile_page' }">
    <button
      ref="picker"
      type="button"
      class="image-picker"
      :class="avatar ? 'appearance-avatar-preview' : 'appearance-background-preview'"
      :disabled="disabled && !decoding"
      :aria-disabled="disabled || undefined"
      :aria-label="selectLabel"
      :title="selectLabel"
      :aria-busy="decoding"
      @click="!disabled && emit('choose')"
    >
      <template v-if="media && !failed">
        <img :key="media.url" :src="media.url" alt="" @error="emit('imageError', $event)" />
        <span v-if="mask !== undefined" class="appearance-preview-mask" :style="{ opacity: mask / 100 }" />
      </template>
      <span v-else-if="avatar">{{ initial }}</span>
      <span v-else class="empty-preview">
        <AppIcon name="upload" :size="18" />
        {{ failed ? tr('appearance.appearanceImagePicker.againChooseImage') : tr('appearance.appearanceImagePicker.chooseImage') }}
      </span>
      <span v-if="avatar || (media && !failed) || decoding" class="edit-mark" aria-hidden="true">
        <i v-if="decoding" class="el-icon is-loading"><AppIcon name="refresh" :size="13" /></i>
        <AppIcon v-else name="edit" :size="13" />
      </span>
    </button>
    <button
      v-if="media"
      type="button"
      class="image-remove"
      :disabled="disabled"
      :aria-label="tr('appearance.appearanceImagePicker.yiChu', { label })"
      :title="tr('appearance.appearanceImagePicker.yiChu', { label })"
      @click="removeImage"
    >
      <AppIcon name="close" :size="14" />
    </button>
  </div>
</template>

<style scoped>
.image-control {
  position: relative;
  flex: none;
  width: 160px;
  height: 104px;
  --preview-surface: var(--page-wallpaper-base);
  --preview-ink: var(--oc-secondary);
}

.image-control.dark {
  --preview-surface: #181818;
  --preview-ink: #bfc6d0;
}

.image-control.avatar {
  width: 64px;
  height: 64px;
}

.image-picker {
  position: relative;
  display: grid;
  place-items: center;
  width: 100%;
  height: 100%;
  padding: 0;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: var(--oc-button-bg);
  color: var(--preview-ink);
  cursor: pointer;
}

.dark .image-picker {
  background: var(--preview-surface);
}

.avatar .image-picker {
  border-radius: 50%;
  background: var(--oc-selected);
  color: var(--oc-primary);
  font-size: 24px;
}

.image-picker img,
.appearance-preview-mask {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  border-radius: inherit;
}

.image-picker img {
  object-fit: cover;
}

.appearance-preview-mask {
  background: var(--preview-surface);
  pointer-events: none;
}

.empty-preview {
  display: grid;
  justify-items: center;
  gap: 6px;
  font-size: 12px;
}

.edit-mark,
.image-remove svg {
  display: grid;
  place-items: center;
  border-radius: 50%;
}

.edit-mark {
  position: absolute;
  z-index: 1;
  right: 5px;
  bottom: 5px;
  width: 22px;
  height: 22px;
  background: var(--oc-surface);
  color: var(--oc-secondary);
  pointer-events: none;
}

.avatar .edit-mark {
  right: 0;
  bottom: 0;
  background: var(--oc-button-bg);
}

.image-picker:hover:not([aria-disabled]) .empty-preview,
.image-picker:focus-visible .empty-preview {
  text-decoration: underline;
  text-underline-offset: 3px;
}

.image-picker:hover:not([aria-disabled]) .edit-mark,
.image-picker:focus-visible .edit-mark {
  color: var(--oc-text);
  background: var(--oc-button-hover-bg);
}

/* Draw focus above the image, inside the settings column's scroll boundary. */
.image-picker:focus-visible {
  outline: none;
}

.image-picker:focus-visible::after {
  content: '';
  position: absolute;
  inset: 2px;
  border: 2px solid var(--oc-primary);
  border-radius: inherit;
  outline: 1px solid var(--oc-surface);
  pointer-events: none;
}

.image-remove {
  position: absolute;
  top: 0;
  right: 0;
  display: grid;
  place-items: center;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--oc-danger-ink);
  cursor: pointer;
}

.avatar .image-remove {
  top: -4px;
  right: -8px;
}

.image-remove svg {
  box-sizing: content-box;
  padding: 4px;
  background: var(--oc-danger-bg);
}

.image-remove:hover:enabled svg {
  background: var(--oc-danger-hover-bg);
}

.image-picker[aria-disabled],
.image-remove:disabled {
  cursor: default;
  opacity: 0.65;
}

@media (hover: hover) and (pointer: fine) {
  .image-control:not(:hover, :focus-within) .image-remove {
    opacity: 0;
    pointer-events: none;
  }
}

@media (pointer: coarse) {
  .image-remove {
    width: 44px;
    height: 44px;
  }

  .avatar .image-remove {
    right: -16px;
  }
}

@media (max-width: 560px) {
  .image-control:not(.avatar) {
    width: 100%;
    height: 112px;
  }
}
</style>
