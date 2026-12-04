<script setup lang="ts">
import { ref } from 'vue'
import type { PopoverInstance } from 'element-plus'
import { tr } from '@/i18n'
import HostIcon from './HostIcon.vue'
import { hostIconOptions, hostIconURL } from '@/hostIcons'

const model = defineModel<string>({ required: true })
defineProps<{ disabled?: boolean }>()

const popover = ref<PopoverInstance>()
const trigger = ref<HTMLButtonElement>()
const choices = ref<HTMLElement>()
const expanded = ref(false)

function close() {
  popover.value?.hide()
  trigger.value?.focus()
}

function choose(key: string) {
  model.value = key
  close()
}
</script>

<template>
  <el-popover
    ref="popover"
    placement="bottom-start"
    trigger="click"
    role="group"
    popper-class="host-icon-popover"
    :width="312"
    :show-arrow="false"
    :disabled="disabled"
    @before-enter="expanded = true"
    @after-enter="choices?.querySelector<HTMLButtonElement>('[aria-pressed=true]')?.focus()"
    @before-leave="expanded = false"
  >
    <template #reference>
      <button
        ref="trigger"
        type="button"
        class="host-icon-trigger oc-cell-icon"
        :class="{ 'host-icon-trigger--custom': hostIconURL(model) }"
        :title="tr('assets.assetEditor.chooseIcon')"
        :aria-label="tr('assets.assetEditor.chooseIcon')"
        :aria-expanded="expanded"
        :disabled="disabled"
      >
        <HostIcon :icon-key="model" />
      </button>
    </template>

    <div ref="choices" class="host-icon-options" @keydown.esc.stop.prevent="close">
      <button
        type="button"
        :aria-pressed="model === ''"
        :title="tr('assets.assetEditor.defaultIcon')"
        :aria-label="tr('assets.assetEditor.defaultIcon')"
        @click="choose('')"
      >
        <HostIcon />
      </button>
      <button
        v-for="option in hostIconOptions"
        :key="option.key"
        type="button"
        :aria-pressed="model === option.key"
        :title="option.name"
        :aria-label="option.name"
        @click="choose(option.key)"
      >
        <HostIcon :icon-key="option.key" />
      </button>
    </div>
  </el-popover>
</template>

<style scoped>
.host-icon-trigger {
  flex: 0 0 auto;
  padding: 0;
  cursor: pointer;
}

.host-icon-trigger:disabled {
  cursor: default;
  opacity: 0.6;
}

.host-icon-trigger--custom {
  background: transparent;
}

.host-icon-options {
  --host-icon-size: 27px;
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(44px, 1fr));
  gap: 4px;
  max-height: 65dvh;
  overflow-y: auto;
}

.host-icon-options button {
  display: grid;
  width: 100%;
  aspect-ratio: 1;
  place-items: center;
  padding: 0;
  border: 1px solid transparent;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-secondary);
  cursor: pointer;
}

.host-icon-options button:hover {
  border-color: var(--oc-border);
}

.host-icon-options button[aria-pressed="true"] {
  border-color: var(--oc-primary);
  color: var(--oc-primary);
}

.host-icon-trigger:focus-visible,
.host-icon-options button:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}
</style>

<style>
.host-icon-popover {
  max-width: calc(100vw - 24px);
}
</style>
