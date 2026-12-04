<script setup lang="ts">
import SegmentedControl from './SegmentedControl.vue'
import { punctuation, tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, ref, useId, watch, type CSSProperties } from 'vue'
import type { AIModel } from '@/apis/ai'
import {
  budgetSetting,
  capabilitiesFor,
  effortLabel,
  numericSetting,
  settingLabel,
  type ReasoningSetting,
} from '@/ai/reasoning'
import AppIcon from '@/components/AppIcon.vue'
import { containTabFocus, useMediaQuery } from '@/utils/viewport'

const props = defineProps<{
  models: AIModel[]
  modelId: string
  setting: ReasoningSetting
  disabled?: boolean
  compactIcon?: boolean
}>()
const emit = defineEmits<{
  model: [value: AIModel]
  setting: [value: ReasoningSetting]
}>()
const dialog = ref<HTMLDialogElement>()
const dialogId = useId()
const trigger = ref<HTMLButtonElement>()
const listPane = ref<HTMLElement>()
const settingsPane = ref<HTMLElement>()
const panelStyle = ref<CSSProperties>({})
const opened = ref(false)
const keyboardFocus = ref(false)
const modelChooser = ref<HTMLButtonElement>()
const choosingModel = ref(false)
const effortScale = ref<HTMLElement>()
const effortInput = ref<HTMLInputElement>()
const effortStops = ref<HTMLElement>()
const effortThumb = ref<HTMLElement>()
const thumbFace = ref<HTMLElement>()
const drag = ref<{
  pointer: number; start: number; left: number; width: number; heldThumb: boolean
  offset?: number; grabProgress?: number; progress?: number
}>()
const reducedMotion = useMediaQuery('(prefers-reduced-motion: reduce)')
const reboundClearance = 8
const emphasizedThumbScale = 1.075
let effortMotion: Animation | undefined
let thumbMotion: Animation | undefined
let thumbHovered = false
let suppressThumbHover = false
const model = computed(() => props.models.find(item => item.id === props.modelId))
const capabilities = computed(() => model.value ? capabilitiesFor(model.value) : undefined)
const currentSetting = computed(() => props.setting.thinking_budget
  ? tr('ai.modelSettings.siKao', { settingLabel: settingLabel(props.setting) })
  : settingLabel(props.setting))
const isDefault = computed(() => !props.setting.reasoning && !props.setting.thinking_budget)
const namedEfforts = computed(() => capabilities.value?.named_efforts ?? [])
const activeEffort = computed(() => props.setting.thinking_budget ? -1 : namedEfforts.value.indexOf(props.setting.reasoning))
const numericEffort = computed<number | ''>({
  get: () => /^\d+$/.test(props.setting.reasoning) ? Number(props.setting.reasoning) : '',
  set: value => emit('setting', numericSetting(value === '' ? undefined : value)),
})
const thinkingBudget = computed<number | ''>({
  get: () => props.setting.thinking_budget || '',
  set: value => emit('setting', budgetSetting(value === '' ? undefined : value)),
})
const reasoningOptions = computed(() => {
  const options: { value: string; label: string }[] = []
  const effort = namedEfforts.value[0]
  if (namedEfforts.value.length === 1 && effort) options.push({ value: effort, label: effortLabel(effort) })
  if (capabilities.value?.supports_none) options.push({ value: 'none', label: tr('ai.modelSettings.guanBiSiKao') })
  if (capabilities.value?.supports_adaptive) options.push({ value: 'adaptive', label: tr('ai.modelSettings.ziShiYing') })
  return options
})
const reasoningMode = computed(() => {
  const { reasoning } = props.setting
  return reasoning === 'none' || reasoning === 'adaptive' || activeEffort.value === 0 ? reasoning : undefined
})
const dragging = computed(() => drag.value?.progress !== undefined)
const effortProgress = computed(() => drag.value?.progress ??
  Math.max(0, activeEffort.value) / Math.max(1, namedEfforts.value.length - 1))
const nearestEffort = computed(() => effortIndex(effortProgress.value))
const displaySetting = computed(() => dragging.value ? effortLabel(namedEfforts.value[nearestEffort.value]!) : currentSetting.value)
const activePane = computed(() => choosingModel.value ? listPane.value : settingsPane.value)
const unavailable = computed(() => props.disabled || !props.models.length)

function positionPanel() {
  if (!dialog.value?.open || !trigger.value) return
  const anchor = trigger.value.getBoundingClientRect()
  const viewport = window.visualViewport
  const margin = 12
  const gap = 8
  const verticalPaddingAndBorder = 26
  const top = (viewport?.offsetTop ?? 0) + margin
  const bottom = top + (viewport?.height ?? window.innerHeight) - 2 * margin
  const left = (viewport?.offsetLeft ?? 0) + margin
  const right = left + (viewport?.width ?? window.innerWidth) - 2 * margin
  const width = Math.max(0, Math.min(328, right - left))
  const x = Math.max(left, Math.min(anchor.right - width, right - width))
  const upperAnchor = Math.max(top, Math.min(anchor.top - gap, bottom))
  const lowerAnchor = Math.min(bottom, Math.max(anchor.bottom + gap, top))
  const paneHeight = activePane.value?.scrollHeight || 120
  const placeAbove = paneHeight + verticalPaddingAndBorder <= upperAnchor - top || upperAnchor - top >= bottom - lowerAnchor
  const available = Math.max(0, (placeAbove ? upperAnchor - top : bottom - lowerAnchor) - verticalPaddingAndBorder)
  panelStyle.value = {
    width: `${width}px`,
    left: `${x}px`,
    top: placeAbove ? undefined : `${lowerAnchor}px`,
    bottom: placeAbove ? `${window.innerHeight - upperAnchor}px` : undefined,
    '--model-view-height': `${Math.min(paneHeight, available)}px`,
    '--model-view-limit': `${available}px`,
    '--model-origin-x': `${Math.max(0, Math.min(width, anchor.left + anchor.width / 2 - x))}px`,
    '--model-origin-y': placeAbove ? 'calc(100% + 8px)' : '-8px',
    '--model-offset-y': placeAbove ? '5px' : '-5px',
  }
}

watch(activePane, positionPanel, { flush: 'post' })
watch(opened, (visible, _, cleanup) => {
  if (!visible) return
  const viewport = window.visualViewport
  const observer = new ResizeObserver(positionPanel)
  for (const element of [trigger.value, listPane.value, settingsPane.value]) {
    if (element) observer.observe(element)
  }
  window.addEventListener('resize', positionPanel)
  window.addEventListener('scroll', positionPanel, true)
  viewport?.addEventListener('resize', positionPanel)
  viewport?.addEventListener('scroll', positionPanel)
  cleanup(() => {
    observer.disconnect()
    window.removeEventListener('resize', positionPanel)
    window.removeEventListener('scroll', positionPanel, true)
    viewport?.removeEventListener('resize', positionPanel)
    viewport?.removeEventListener('scroll', positionPanel)
  })
}, { flush: 'post' })
watch(unavailable, disabled => { if (disabled) close() })
watch(reducedMotion, reduced => {
  if (!reduced) return
  stopEffortMotion()
  resetThumbVisual()
})
onBeforeUnmount(() => {
  stopEffortMotion()
  resetThumbVisual()
  dialog.value?.close()
})

function choose(reasoning: string) {
  if (!namedEfforts.value.includes(reasoning)) {
    stopEffortMotion()
    resetThumbVisual()
  }
  emit('setting', { reasoning, thinking_budget: 0 })
}

function stopEffortMotion() {
  effortMotion?.cancel()
  effortMotion = undefined
}

function displayedEffort(): number {
  const scale = effortScale.value
  return scale ? Number(getComputedStyle(scale).getPropertyValue('--oc-reasoning-progress')) : effortProgress.value
}

function resetThumbVisual() {
  thumbMotion?.cancel()
  thumbMotion = undefined
  thumbHovered = false
  suppressThumbHover = false
}

function animateThumb(target: number, duration: number, pulse = false) {
  const face = thumbFace.value
  if (!face || reducedMotion.value) return
  const current = Number(getComputedStyle(face).scale)
  thumbMotion?.cancel()
  const start = { scale: String(current), easing: 'cubic-bezier(.24, .5, .4, 1)' }
  const end = { scale: String(target) }
  const frames = pulse
    ? [start, { scale: String(emphasizedThumbScale), offset: .36, easing: 'cubic-bezier(.32, 0, .35, 1)' }, end]
    : [start, end]
  const animation = face.animate(frames, { duration, fill: 'both' })
  thumbMotion = animation
  animation.onfinish = () => {
    if (thumbMotion !== animation || target !== 1) return
    animation.cancel()
    thumbMotion = undefined
  }
}

function pointerOnThumb(event: PointerEvent) {
  const box = effortThumb.value?.getBoundingClientRect()
  return !!box && (activeEffort.value >= 0 || dragging.value) &&
    Math.hypot(event.clientX - box.left - box.width / 2, event.clientY - box.top - box.height / 2) <= box.width / 2
}

function updateThumbHover(event: PointerEvent) {
  if (event.pointerType !== 'mouse' || props.disabled || drag.value || effortMotion) return
  const inside = pointerOnThumb(event)
  if (suppressThumbHover) {
    if (!inside) suppressThumbHover = false
    return
  }
  if (inside === thumbHovered) return
  thumbHovered = inside
  animateThumb(inside ? emphasizedThumbScale : 1, 150)
}

function leaveThumbRail(event: PointerEvent) {
  if (event.pointerType !== 'mouse' || drag.value) return
  suppressThumbHover = false
  if (!thumbHovered) return
  thumbHovered = false
  animateThumb(1, 150)
}

function reboundFrames(from: number, to: number, distance: number) {
  // Integrate t(1-t)^2(peak-t): velocity changes sign once and ends at zero.
  const position = (t: number, peak: number) =>
    t ** 2 * (peak / 2 - (2 * peak + 1) * t / 3 + (peak + 2) * t ** 2 / 4 - t ** 3 / 5)
  const overshoot = Math.min(2, distance * .045) / distance
  let early = .4
  let late = 1
  for (let step = 0; step < 12; step++) {
    const peak = (early + late) / 2
    if (position(peak, peak) / position(1, peak) - 1 > overshoot) early = peak
    else late = peak
  }
  const peak = (early + late) / 2
  const end = position(1, peak)
  const samples = Array.from({ length: 49 }, (_, step) => position(step / 48, peak) / end)
  const peakFrame = samples.reduce((best, value, step) => value > samples[best]! ? step : best, 0)
  const lastFrame = samples.length - 1
  // Retiming only the sampled return preserves the approach and the peak.
  const returnStretch = 2
  const totalSteps = peakFrame + (lastFrame - peakFrame) * returnStretch
  return {
    durationScale: totalSteps / lastFrame,
    frames: samples.map((progress, step) => ({
      '--oc-reasoning-progress': String(from + (to - from) * progress),
      offset: (step <= peakFrame ? step : peakFrame + (step - peakFrame) * returnStretch) / totalSteps,
    })),
  }
}

function slideEffort(from: number, to: number, width: number, bounce: boolean) {
  stopEffortMotion()
  const scale = effortScale.value
  const distance = Math.abs(to - from) * width
  if (!scale || reducedMotion.value || distance < 1) return
  const start = { '--oc-reasoning-progress': String(from), easing: 'cubic-bezier(.32, 0, .28, 1)' }
  const end = { '--oc-reasoning-progress': String(to) }
  const rebound = bounce ? reboundFrames(from, to, distance) : undefined
  const frames = rebound?.frames ?? [start, end]
  const duration = rebound ? Math.min(450, 195 + Math.sqrt(distance) * 14) * rebound.durationScale : 150
  const animation = scale.animate(frames, { duration, fill: 'both' })
  effortMotion = animation
  animation.onfinish = () => {
    if (effortMotion === animation) stopEffortMotion()
  }
  return animation
}

function selectEffort(index: number, from: number, width: number, bounce = false) {
  const effort = namedEfforts.value[index]
  if (props.disabled || effort === undefined) return
  choose(effort)
  return slideEffort(from, index / (namedEfforts.value.length - 1), width, bounce)
}

function chooseStop(event: Event) {
  const input = event.currentTarget as HTMLInputElement
  const index = input.valueAsNumber
  if (index === activeEffort.value) return
  thumbHovered = false
  animateThumb(1, 150)
  selectEffort(index, displayedEffort(), effortStops.value?.offsetWidth ?? 0)
}

function beginDrag(event: PointerEvent) {
  const stops = effortStops.value?.getBoundingClientRect()
  if (props.disabled || event.button !== 0 || !event.isPrimary || drag.value || !stops?.width) return
  event.preventDefault()
  effortInput.value?.focus({ preventScroll: true })
  effortScale.value?.setPointerCapture(event.pointerId)
  const heldThumb = pointerOnThumb(event)
  drag.value = { pointer: event.pointerId, start: event.clientX, left: stops.left, width: stops.width, heldThumb }
  if (heldThumb && !thumbHovered) animateThumb(emphasizedThumbScale, 150)
}

function pointerProgress(x: number, left: number, width: number) {
  return (x - left) / width
}

function effortIndex(progress: number) {
  return Math.round(Math.min(1, Math.max(0, progress)) * (namedEfforts.value.length - 1))
}

function moveDrag(event: PointerEvent) {
  const gesture = drag.value
  if (gesture?.pointer !== event.pointerId) return
  if (gesture.offset === undefined) {
    if (Math.abs(event.clientX - gesture.start) < 3) return
    const displayed = displayedEffort()
    const start = pointerProgress(gesture.start, gesture.left, gesture.width)
    const thumb = effortThumb.value
    const grabbed = thumb && Math.abs(displayed - start) * gesture.width <= thumb.getBoundingClientRect().width / 2
    gesture.offset = effortMotion || grabbed ? (displayed - start) * gesture.width : 0
    gesture.grabProgress = displayed
    stopEffortMotion()
    if (!gesture.heldThumb) {
      gesture.heldThumb = true
      animateThumb(emphasizedThumbScale, 150)
    }
  }
  const position = pointerProgress(event.clientX + gesture.offset, gesture.left, gesture.width)
  const grab = gesture.grabProgress ?? 0
  gesture.progress = Math.min(Math.max(1, grab), Math.max(Math.min(0, grab), position))
}

function commitDrag(event: PointerEvent) {
  const gesture = drag.value
  if (gesture?.pointer !== event.pointerId) return
  const from = gesture.progress ?? displayedEffort()
  const position = gesture.progress ?? pointerProgress(event.clientX, gesture.left, gesture.width)
  drag.value = undefined
  const slide = selectEffort(effortIndex(position), from, gesture.width, true)
  thumbHovered = false
  suppressThumbHover = event.pointerType === 'mouse'
  if (slide && !gesture.heldThumb) animateThumb(1, Number(slide.effect?.getComputedTiming().duration), true)
  else animateThumb(1, 180)
}

function cancelDrag(event: PointerEvent) {
  const gesture = drag.value
  if (gesture?.pointer !== event.pointerId) return
  drag.value = undefined
  thumbHovered = false
  suppressThumbHover = event.pointerType === 'mouse'
  animateThumb(1, 180)
  if (gesture.progress !== undefined && activeEffort.value >= 0)
    slideEffort(gesture.progress, effortProgress.value, gesture.width, false)
}

function startEffortSelection(event: KeyboardEvent) {
  if (activeEffort.value !== -1 || !['ArrowUp', 'ArrowRight', 'ArrowDown', 'ArrowLeft', 'Home', 'End'].includes(event.key)) return
  event.preventDefault()
  const index = event.key === 'End' ? namedEfforts.value.length - 1 : 0
  selectEffort(index, displayedEffort(), effortStops.value?.offsetWidth ?? 0)
}

function focusModel() {
  const selected = listPane.value?.querySelector<HTMLButtonElement>('.model-option[aria-pressed="true"]')
  const first = listPane.value?.querySelector<HTMLButtonElement>('.model-option')
  const target = selected ?? first
  target?.focus()
}

async function openModels() {
  stopEffortMotion()
  resetThumbVisual()
  choosingModel.value = true
  await nextTick()
  focusModel()
}

async function returnToSettings() {
  choosingModel.value = false
  await nextTick()
  modelChooser.value?.focus({ preventScroll: true })
}

function chooseModel(item: AIModel) {
  emit('model', item)
  void returnToSettings()
}

async function toggle(event: MouseEvent) {
  if (opened.value) {
    close()
    return
  }
  if (unavailable.value || !dialog.value) return
  // Keyboard and assistive activation produce a click without a click count.
  keyboardFocus.value = event.detail === 0
  if (!dialog.value.open) dialog.value.showModal()
  choosingModel.value = false
  opened.value = true
  positionPanel()
  await nextTick()
  if (opened.value) {
    positionPanel()
    modelChooser.value?.focus({ preventScroll: true })
  }
}

function close() {
  stopEffortMotion()
  resetThumbVisual()
  opened.value = false
  drag.value = undefined
}

function finishClosing() {
  if (opened.value) return
  dialog.value?.close()
  trigger.value?.focus({ preventScroll: true })
}

function dismissOutside(event: MouseEvent) {
  if (opened.value) {
    close()
    return
  }
  // While the exit animation shields the page, the trigger can reopen the panel.
  const anchor = trigger.value?.getBoundingClientRect()
  if (anchor && event.clientX >= anchor.left && event.clientX <= anchor.right &&
      event.clientY >= anchor.top && event.clientY <= anchor.bottom) void toggle(event)
}

function handleEscape() {
  if (opened.value && choosingModel.value) void returnToSettings()
  else close()
}

function moveFocus(event: KeyboardEvent, selector: string, container?: HTMLElement) {
  if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
  const options = Array.from(container?.querySelectorAll<HTMLButtonElement>(selector) ?? [])
  const current = options.indexOf(event.target as HTMLButtonElement)
  if (current < 0 || !options.length) return
  event.preventDefault()
  event.stopPropagation()
  const index = event.key === 'Home' ? 0
    : event.key === 'End' ? options.length - 1
    : (current + (event.key === 'ArrowDown' ? 1 : -1) + options.length) % options.length
  options[index]?.focus()
}
</script>

<template>
  <button
    ref="trigger"
    class="model-trigger"
    type="button"
    :disabled="unavailable"
    aria-haspopup="dialog"
    :aria-expanded="opened"
    :aria-controls="dialogId"
    :aria-label="tr('ai.modelSettings.modelYuSiKaoSettings', { name: model?.name ?? tr('ai.modelSettings.chooseModel'), currentSetting })"
    :title="`${model?.name ?? tr('ai.modelSettings.chooseModel')}${punctuation.comma}${currentSetting}`"
    @click="toggle"
  >
    <AppIcon v-if="compactIcon" class="compact-model-icon" name="brain" :size="16" />
    <span class="model-name">{{ model?.name ?? tr('ai.modelSettings.chooseModel2') }}</span>
    <span class="current-setting" :class="{ 'provider-default': isDefault }">{{ currentSetting }}</span>
    <AppIcon name="chevronDown" :size="14" />
  </button>
  <dialog
    :id="dialogId"
    ref="dialog"
    class="model-settings-layer"
    :data-keyboard-focus="keyboardFocus"
    :aria-label="tr('ai.modelSettings.modelYuSiKaoSettings2')"
    @click.self="dismissOutside"
    @pointerdown.capture="keyboardFocus = false"
    @keydown.capture="keyboardFocus = true"
    @cancel.prevent="handleEscape"
    @keydown.esc.stop.prevent="handleEscape"
    @keydown.tab="containTabFocus($event, activePane)"
  >
    <Transition name="oc-model-popover" @after-leave="finishClosing">
      <section v-show="opened" class="oc-model-settings settings-content" :style="panelStyle" :inert="!opened">
        <div class="settings-views">
          <div
            ref="listPane"
            class="model-view model-picker"
            :data-active="choosingModel"
            :inert="!choosingModel"
            :aria-hidden="!choosingModel"
          >
            <div class="model-picker-heading">
              <button type="button" class="back-to-settings" :aria-label="tr('ai.modelSettings.returnSiKaoSettings')" @click="returnToSettings">
                <AppIcon name="chevronLeft" :size="16" />
              </button>
              <span>{{ tr('ai.modelSettings.chooseModel2') }}</span>
            </div>
            <div
              class="model-list"
              role="group"
              :aria-label="tr('ai.modelSettings.keXuanModel')"
              @keydown="moveFocus($event, '.model-option:not(:disabled)', listPane)"
            >
              <button
                v-for="item in models"
                :key="item.id"
                type="button"
                class="model-option"
                :aria-pressed="item.id === modelId"
                :title="item.name"
                :disabled="disabled"
                @click="chooseModel(item)"
              >
                <span>{{ item.name }}</span>
                <span v-if="item.id === modelId" aria-hidden="true">✓</span>
              </button>
            </div>
          </div>
          <div
            ref="settingsPane"
            class="model-view reasoning-settings"
            :data-active="!choosingModel"
            :inert="choosingModel"
            :aria-hidden="choosingModel"
          >
            <div class="reasoning-heading">
              <p class="reasoning-value" aria-live="polite">{{ displaySetting }}</p>
              <button
                v-if="model"
                type="button"
                class="reset-reasoning"
                :aria-label="tr('ai.modelSettings.restoreDefaults')"
                :disabled="disabled || isDefault"
                @click="choose('')"
              >
                <AppIcon name="refresh" :size="16" />
              </button>
            </div>
            <button
              ref="modelChooser"
              type="button"
              class="choose-model"
              :disabled="disabled"
              :title="model?.name"
              @click="openModels"
            >
              <span class="centered-model">
                <span class="centered-model-text">{{ model?.name ?? tr('ai.modelSettings.chooseModel2') }}</span>
                <AppIcon name="chevronLeft" :size="16" />
              </span>
            </button>
            <div
              v-if="namedEfforts.length > 1"
              ref="effortScale"
              class="reasoning-scale"
              :class="{ 'has-effort': activeEffort >= 0 || dragging }"
              :style="{ '--oc-reasoning-progress': effortProgress, '--rebound-clearance': `${reboundClearance}px` }"
              dir="ltr"
              @pointerdown="beginDrag"
              @pointerenter="updateThumbHover"
              @pointerleave="leaveThumbRail"
              @pointermove="drag ? moveDrag($event) : updateThumbHover($event)"
              @pointerup="commitDrag"
              @pointercancel="cancelDrag"
              @lostpointercapture="cancelDrag"
            >
              <div class="reasoning-track" aria-hidden="true">
                <div class="reasoning-fill" />
                <div ref="effortStops" class="reasoning-stops">
                  <span
                    v-for="(effort, index) in namedEfforts"
                    :key="effort"
                    :data-effort="effort"
                    :class="{ passed: dragging ? index <= nearestEffort : index <= activeEffort }"
                  />
                </div>
              </div>
              <div ref="effortThumb" class="reasoning-thumb" aria-hidden="true">
                <span ref="thumbFace" class="reasoning-thumb-face" />
              </div>
              <input
                  ref="effortInput"
                class="reasoning-slider"
                type="range"
                min="0"
                :max="namedEfforts.length - 1"
                step="1"
                :value="Math.max(0, activeEffort)"
                :aria-label="tr('ai.modelSettings.tuiLiQiangDu')"
                :aria-valuetext="currentSetting"
                :disabled="disabled"
                @input="chooseStop"
                @keydown="startEffortSelection"
              />
            </div>
            <SegmentedControl
              v-if="reasoningOptions.length"
              class="reasoning-modes"
              :model-value="reasoningMode"
              :aria-label="tr('ai.modelSettings.qiTaSiKaoXuanXiang')"
              :disabled="disabled"
              :options="reasoningOptions"
              @update:model-value="choose"
            />
            <label
              v-if="capabilities?.numeric_range"
              class="range-setting"
              :data-active="/^\d+$/.test(setting.reasoning) && setting.thinking_budget === 0"
            >
              <span>
                {{ tr('ai.modelSettings.shuZhiQiangDu') }}
                <span class="range-label">{{ capabilities.numeric_range.min }}–{{ capabilities.numeric_range.max }}</span>
              </span>
              <input
                v-model.lazy="numericEffort"
                type="number"
                :min="capabilities.numeric_range.min"
                :max="capabilities.numeric_range.max"
                :disabled="disabled"
                :placeholder="tr('ai.modelSettings.disabled')"
                :aria-label="tr('ai.modelSettings.shuZhiQiangDu')"
              />
            </label>
            <label
              v-if="capabilities?.budget_range"
              class="range-setting"
              :data-active="setting.thinking_budget !== 0"
            >
              <span>
                {{ tr('ai.modelSettings.siKaoYuSuan') }}
                <span class="range-label">{{ capabilities.budget_range.min }}–{{ capabilities.budget_range.max }} tokens</span>
              </span>
              <input
                v-model.lazy="thinkingBudget"
                type="number"
                :min="capabilities.budget_range.min"
                :max="capabilities.budget_range.max"
                :disabled="disabled"
                :placeholder="`${capabilities.budget_range.min}–${capabilities.budget_range.max}`"
                :aria-label="tr('ai.modelSettings.siKaoYuSuanTokens')"
              />
            </label>
            <p v-if="model && model.reasoning_capabilities == null" class="compatibility-note">
              {{ tr('ai.modelSettings.jianRongMoShiZheXieDianShengMing') }}
            </p>
          </div>
        </div>
      </section>
    </Transition>
  </dialog>
</template>

<style scoped>
.model-settings-layer {
  position: fixed;
  inset: 0;
  width: 100%;
  height: 100%;
  max-width: none;
  max-height: none;
  margin: 0;
  padding: 0;
  border: 0;
  overflow: hidden;
  overscroll-behavior: contain;
  background: transparent;
  color: inherit;
}

.model-settings-layer::backdrop {
  background: transparent;
}

.settings-content {
  position: absolute;
  box-sizing: border-box;
  padding: 12px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-dialog);
  background: var(--oc-surface);
  box-shadow: 0 8px 28px rgb(25 32 48 / 12%);
  transform-origin: var(--model-origin-x) var(--model-origin-y);
}

.settings-views {
  display: grid;
  align-items: start;
  height: var(--model-view-height);
  overflow: hidden;
}

.model-view {
  grid-area: 1 / 1;
  min-width: 0;
  max-height: var(--model-view-limit);
  overflow: auto;
  scrollbar-width: none;
}

.model-view[data-active='false'] {
  visibility: hidden;
  opacity: 0;
  pointer-events: none;
}

@media (prefers-reduced-motion: no-preference) {
  .oc-model-popover-enter-active {
    transition: opacity 180ms ease-out, transform 180ms cubic-bezier(.2, .75, .3, 1);
  }

  .oc-model-popover-leave-active {
    transition: opacity 140ms ease-in, transform 140ms ease-in;
  }

  .oc-model-popover-enter-from,
  .oc-model-popover-leave-to {
    opacity: 0;
    transform: translateY(var(--model-offset-y)) scale(.94);
  }

  .settings-views {
    transition: height 180ms cubic-bezier(.2, .7, .3, 1);
  }

  .model-view {
    transition: opacity 150ms ease, transform 180ms ease, visibility 0s;
  }

  .model-view[data-active='false'] {
    transition-delay: 0s, 0s, 180ms;
  }

  .model-picker[data-active='false'] {
    transform: translateX(12px);
  }

  .reasoning-settings[data-active='false'] {
    transform: translateX(-12px);
  }
}

.model-trigger {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  max-width: 330px;
  padding: 6px 8px;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-text);
  cursor: pointer;
  font-size: 12px;
}

.model-trigger:hover {
  background: var(--oc-hover);
}

.model-trigger:disabled {
  opacity: 0.55;
  cursor: default;
}

.model-name,
.model-option > span:first-child {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.current-setting {
  color: var(--oc-secondary);
  flex-shrink: 0;
}

.model-trigger > svg {
  flex-shrink: 0;
}

.compact-model-icon {
  display: none;
}

.model-picker-heading,
.reasoning-heading {
  display: grid;
  grid-template-columns: 1fr auto 1fr;
  align-items: center;
  min-height: 30px;
}

.model-picker-heading {
  margin-bottom: 6px;
  color: var(--oc-secondary);
  font-size: 13px;
}

.model-list {
  display: grid;
  gap: 4px;
  max-height: min(280px, 48dvh);
  overflow-y: auto;
}

.model-option,
.choose-model,
.back-to-settings,
.reset-reasoning {
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  color: var(--oc-text);
  cursor: pointer;
  font-family: inherit;
}

.model-option:hover,
.choose-model:hover,
.back-to-settings:hover,
.reset-reasoning:enabled:hover {
  background: var(--oc-hover);
}

.model-option,
.choose-model {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  padding: 8px 10px;
  font-size: 13px;
}

.model-option {
  justify-content: space-between;
  min-height: 40px;
  text-align: start;
}

.model-option[aria-pressed='true'] {
  color: var(--oc-primary);
  background: var(--oc-selected);
}

.back-to-settings {
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
}

.reasoning-value {
  grid-column: 2;
  margin: 0;
  color: var(--oc-primary);
  font-size: 16px;
  font-weight: 600;
  text-align: center;
}

.reset-reasoning {
  display: grid;
  place-items: center;
  justify-self: end;
  width: 30px;
  height: 30px;
  padding: 0;
  color: var(--oc-secondary);
}

.reset-reasoning:disabled {
  opacity: .56;
  cursor: default;
}

.choose-model {
  justify-content: center;
  width: 100%;
  max-width: 100%;
  min-height: 40px;
  padding-inline: 26px;
  color: var(--oc-secondary);
}

:is(.choose-model, .model-option, .back-to-settings):focus {
  outline: none;
}

.model-settings-layer[data-keyboard-focus='true'] :is(.choose-model, .model-option, .back-to-settings):focus {
  outline: 2px solid var(--oc-primary);
  outline-offset: -2px;
}

.centered-model {
  position: relative;
  max-width: 100%;
}

.centered-model-text {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.centered-model svg {
  position: absolute;
  inset-inline-start: calc(100% + 5px);
  top: 50%;
  transform: translateY(-50%) rotate(180deg);
}

@property --oc-reasoning-progress {
  syntax: '<number>';
  inherits: true;
  initial-value: 0;
}

.reasoning-scale {
  --rail-height: 31px;
  --thumb-width: calc(var(--rail-height) * 13 / 12);
  --thumb-offset: calc(var(--thumb-width) / 2);
  position: relative;
  display: grid;
  align-items: center;
  min-height: 44px;
  margin-top: 4px;
  margin-inline: var(--rebound-clearance);
  isolation: isolate;
  cursor: pointer;
  touch-action: none;
}

.reasoning-track {
  position: absolute;
  inset-inline: 0;
  overflow: hidden;
  height: var(--rail-height);
  border-radius: 999px;
  background: var(--oc-hover);
  pointer-events: none;
}

.reasoning-fill {
  visibility: hidden;
  width: calc(var(--thumb-offset) + (100% - var(--thumb-width)) * var(--oc-reasoning-progress));
  height: 100%;
  background: var(--oc-primary);
  opacity: .65;
}

.reasoning-scale.has-effort .reasoning-fill,
.reasoning-scale.has-effort .reasoning-thumb {
  visibility: visible;
}

.reasoning-thumb {
  position: absolute;
  inset-inline-start: calc((100% - var(--thumb-width)) * var(--oc-reasoning-progress));
  visibility: hidden;
  box-sizing: border-box;
  width: var(--thumb-width);
  height: var(--thumb-width);
  pointer-events: none;
}

.reasoning-thumb-face {
  position: absolute;
  inset: 0;
  scale: 1;
  border: 2px solid var(--oc-primary);
  border-radius: 50%;
  background: var(--oc-surface);
}

.reasoning-stops {
  position: absolute;
  inset: 0 var(--thumb-offset);
  display: flex;
  justify-content: space-between;
  align-items: center;
}

.reasoning-stops span {
  width: 6px;
  height: 6px;
  margin-inline: -3px;
  border-radius: 50%;
  background: var(--oc-muted);
}

.reasoning-stops .passed {
  background: var(--oc-surface);
}

.reasoning-slider {
  position: relative;
  display: block;
  appearance: none;
  width: 100%;
  height: 44px;
  margin: 0;
  border: 0;
  border-radius: var(--oc-radius-control);
  background: transparent;
  pointer-events: none;
}

.reasoning-slider::-webkit-slider-thumb {
  appearance: none;
  opacity: 0;
}

.reasoning-slider::-moz-range-thumb {
  opacity: 0;
}

.reasoning-modes {
  align-self: center;
  justify-content: center;
}

.range-setting {
  display: grid;
  gap: 8px;
  margin-top: 8px;
  padding: 12px 6px 2px;
  border-top: 1px solid var(--oc-border);
  font-size: 12px;
}

.range-setting input {
  appearance: textfield;
  width: 100%;
  min-height: 32px;
  padding: 4px 8px;
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  background: var(--oc-surface);
  color: var(--oc-text);
  font: inherit;
}

.range-setting input::-webkit-inner-spin-button {
  appearance: none;
}

.range-label {
  display: block;
  margin-top: 4px;
}

.range-label,
.compatibility-note {
  color: var(--oc-muted);
  font-size: 12px;
}

@media (pointer: coarse) {
  .model-option,
  .choose-model {
    min-height: 44px;
  }
}

@media (max-width: 700px) {
  .model-trigger {
    max-width: 240px;
  }

  .model-name {
    max-width: 100px;
  }
}

.compatibility-note {
  margin: 12px 0 0;
  line-height: 1.5;
}
</style>
