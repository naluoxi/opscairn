<script setup lang="ts" generic="T extends string | number | boolean">
import { ref, watch } from 'vue'

defineOptions({ inheritAttrs: false })

withDefaults(defineProps<{
  modelValue?: T
  options?: readonly { value: T; label: string; disabled?: boolean; title?: string }[]
  navigation?: boolean
  disabled?: boolean
  size?: 'small'
}>(), { disabled: undefined })

const emit = defineEmits<{
  'update:modelValue': [value: T]
  change: [value: T]
}>()

const slider = ref<HTMLElement | null>(null)

watch(slider, (element, _, onCleanup) => {
  const group = element?.parentElement
  if (!element || !group) return

  const positionSlider = () => {
    const selected = group.querySelector<HTMLElement>(
      ':scope > [aria-current="page"], :scope > .el-radio-button.is-active',
    )
    if (!selected?.offsetWidth) {
      group.removeAttribute('data-slider')
      return
    }
    element.style.transform = `translate(${selected.offsetLeft}px, ${selected.offsetTop}px)`
    element.style.width = `${selected.offsetWidth}px`
    element.style.height = `${selected.offsetHeight}px`
    group.setAttribute('data-slider', '')
  }

  const resize = new ResizeObserver(positionSlider)
  const observeLayout = () => {
    resize.disconnect()
    resize.observe(group)
    for (const child of group.children) {
      if (child !== element) resize.observe(child)
    }
    positionSlider()
  }

  const mutations = new MutationObserver((records) => {
    if (records.some(record => record.type === 'childList' && record.target === group)) observeLayout()
    else positionSlider()
  })
  mutations.observe(group, { subtree: true, childList: true, attributeFilter: ['aria-current', 'class'] })
  observeLayout()
  onCleanup(() => {
    resize.disconnect()
    mutations.disconnect()
  })
}, { flush: 'post' })
</script>

<template>
  <nav v-if="navigation" v-bind="$attrs" class="segmented-control">
    <span ref="slider" class="segment-slider" aria-hidden="true" />
    <slot />
  </nav>
  <el-radio-group
    v-else
    v-bind="$attrs"
    class="segmented-control"
    :class="{ 'segmented-small': size === 'small' }"
    :model-value="modelValue"
    :disabled="disabled"
    @update:model-value="emit('update:modelValue', $event as T)"
    @change="emit('change', $event as T)"
  >
    <span ref="slider" class="segment-slider" aria-hidden="true" />
    <el-radio-button
      v-for="option in options"
      :key="typeof option.value + ':' + option.value"
      :value="option.value"
      :disabled="option.disabled || undefined"
      :title="option.title"
    >{{ option.label }}</el-radio-button>
  </el-radio-group>
</template>

<style scoped>
.segmented-control {
  --segment-height: 28px;
  --segment-padding: 12px;
  --segment-shadow: 0 1px 3px rgb(15 23 42 / 12%), inset 0 0 0 1px color-mix(in srgb, var(--oc-border) 50%, transparent);
  position: relative;
  isolation: isolate;
  display: inline-flex;
  flex-wrap: wrap;
  gap: 4px;
  max-width: 100%;
  padding: 3px;
  border-radius: var(--oc-radius-control);
  background: var(--oc-bg);
}

.segmented-control[data-slider] {
  --segment-selected-fill: transparent;
  --segment-selected-shadow: none;
}

.segment-slider {
  display: none;
  position: absolute;
  top: 0;
  left: 0;
  pointer-events: none;
  border-radius: 4px;
  background: var(--oc-surface);
  box-shadow: var(--segment-shadow);
}

.segmented-control[data-slider] > .segment-slider {
  display: block;
}

.segmented-control :deep(a),
.segmented-control :deep(.el-radio-button) {
  position: relative;
  z-index: 1;
}

@media (prefers-reduced-motion: no-preference) {
  .segment-slider {
    transition: transform 180ms ease, width 180ms ease, height 180ms ease;
  }
}

.segmented-small {
  --segment-height: 24px;
  --segment-padding: 8px;
}

.segmented-control :deep(.el-radio-button) {
  display: flex;
  min-width: 0;
  max-width: 100%;
}

.segmented-control :deep(a),
.segmented-control :deep(.el-radio-button .el-radio-button__inner) {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: var(--segment-height);
  padding: 2px var(--segment-inline-padding, var(--segment-padding));
  border: 0;
  border-radius: 4px;
  outline: none;
  background: transparent;
  color: var(--oc-secondary);
  font-family: inherit;
  font-size: 13px;
  font-weight: 400;
  line-height: 1.25;
  text-align: center;
  text-decoration: none;
  white-space: normal;
  overflow-wrap: anywhere;
  box-shadow: none;
  transition: none;
}

.segmented-control :deep(.el-radio-button__inner) {
  width: 100%;
}

.segmented-control :deep(a:not([aria-current='page']):hover),
.segmented-control :deep(.el-radio-button:not(.is-active, .is-disabled):hover .el-radio-button__inner) {
  color: var(--oc-text);
  background: var(--oc-hover);
}

.segmented-control :deep(a[aria-current='page']),
.segmented-control :deep(.el-radio-button.is-active .el-radio-button__original-radio + .el-radio-button__inner) {
  color: var(--oc-text);
  background: var(--segment-selected-fill, var(--oc-surface));
  /* Element Plus removes the first radio button's shadow with !important. */
  box-shadow: var(--segment-selected-shadow, var(--segment-shadow)) !important;
  font-weight: 600;
}

.segmented-control :deep(.el-radio-button.is-disabled:not(.is-active) .el-radio-button__inner) {
  opacity: .55;
}

.segmented-control :deep(a:focus-visible),
.segmented-control :deep(.el-radio-button__original-radio:focus-visible + .el-radio-button__inner) {
  border: 0;
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}

@media (max-width: 900px), (pointer: coarse) {
  .segmented-control {
    --segment-height: 38px;
  }
}
</style>
