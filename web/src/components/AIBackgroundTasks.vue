<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, useId, watch } from 'vue'

import { aiApi, type AIExecutionProgress } from '@/apis/ai'
import type { ExecutionSnapshots } from '@/ai/execution'
import AppIcon from '@/components/AppIcon.vue'
import { tr } from '@/i18n'

type Task = NonNullable<AIExecutionProgress['background_task']>
type StopRequest = { state: 'waiting' | 'unconfirmed'; timer?: ReturnType<typeof setTimeout> }

const props = defineProps<{ conversation: string; snapshots: ExecutionSnapshots; reconnecting: boolean }>()
const active = computed(() => Object.values(props.snapshots).filter(item => item.background_task))
const open = ref(false)
const trigger = ref<HTMLButtonElement>()
const panel = ref<HTMLElement>()
const closeButton = ref<HTMLButtonElement>()
const panelID = useId()
const position = ref<Record<string, string>>()
const now = ref(Date.now())
const seen = reactive(new Map<string, Task>())
const stops = reactive(new Map<string, StopRequest>())
const scope = new AbortController()

const rows = computed(() => [...seen].flatMap(([id, task]) => {
  const observation = props.snapshots[id]
  if (!observation || (!observation.background_task && observation.status === 'running')) return []
  return [{ id, task, observation }]
}))

function clearStop(id: string) {
  clearTimeout(stops.get(id)?.timer)
  stops.delete(id)
}

watch([open, () => Object.values(props.snapshots)], ([showing, observations]) => {
  if (!showing) seen.clear()
  for (const item of observations) {
    if (showing && item.background_task) seen.set(item.execution_id, item.background_task)
    if (!item.background_task) clearStop(item.execution_id)
  }
})

function duration(startedAt: string) {
  const elapsed = Math.max(0, Math.floor((now.value - Date.parse(startedAt)) / 1000))
  const part = (value: number) => String(value).padStart(2, '0')
  const minutes = part(Math.floor(elapsed / 60) % 60)
  const seconds = part(elapsed % 60)
  return elapsed >= 3600 ? `${Math.floor(elapsed / 3600)}:${minutes}:${seconds}` : `${minutes}:${seconds}`
}

function terminalStatus(item: AIExecutionProgress) {
  if (item.result?.code === 'execution_timed_out' && item.status === 'failed') return tr('ai.backgroundTasks.timedOut')
  if (item.status === 'cancelled') return tr('ai.backgroundTasks.stopped')
  if (item.status === 'completed') return tr('ai.backgroundTasks.finished')
  if (item.status === 'failed') return tr('ai.backgroundTasks.failed')
  return tr('common.status.unknown')
}

async function stop(id: string) {
  if (!props.snapshots[id]?.background_task || stops.get(id)?.state === 'waiting') return
  clearStop(id)
  const unconfirmed = () => {
    if (stops.get(id)?.timer === timer) stops.set(id, { state: 'unconfirmed' })
  }
  const timer = setTimeout(unconfirmed, 15000)
  stops.set(id, { state: 'waiting', timer })
  try {
    await aiApi.stopBackgroundShell(props.conversation, id, scope.signal)
  } catch {
    clearTimeout(timer)
    unconfirmed()
  }
}

function close(restoreFocus = false) {
  const composer = trigger.value?.closest('.composer')
  open.value = false
  if (restoreFocus) {
    void nextTick(() => (trigger.value ?? composer?.querySelector('textarea'))?.focus({ preventScroll: true }))
  }
}

function updatePosition() {
  const composer = trigger.value?.closest('.composer')?.getBoundingClientRect()
  if (!composer || !panel.value) return
  const viewport = window.visualViewport
  const leftEdge = viewport?.offsetLeft ?? 0
  const topEdge = viewport?.offsetTop ?? 0
  const width = Math.min(440, (viewport?.width ?? innerWidth) - 24)
  const bottom = Math.min(topEdge + (viewport?.height ?? innerHeight) - 12, composer.top + Math.min(90, composer.height))
  position.value = {
    width: width + 'px',
    left: Math.max(leftEdge + 12, Math.min(composer.left + (composer.width - width) / 2,
      leftEdge + (viewport?.width ?? innerWidth) - width - 12)) + 'px',
    bottom: innerHeight - bottom + 'px',
    maxHeight: Math.max(0, Math.min(360, bottom - topEdge - 12)) + 'px',
    visibility: 'visible',
  }
}

watch(open, async (showing, _, cleanup) => {
  if (!showing) return
  now.value = Date.now()
  const viewport = window.visualViewport
  const timer = setInterval(() => { now.value = Date.now() }, 1000)
  const pointer = (event: PointerEvent) => {
    if (event.target instanceof Node && !trigger.value?.contains(event.target) && !panel.value?.contains(event.target)) close()
  }
  const keyboard = (event: KeyboardEvent) => {
    if (event.key === 'Escape') {
      event.preventDefault()
      event.stopPropagation()
      close(true)
    }
  }
  const resize = new ResizeObserver(updatePosition)
  const composer = trigger.value?.closest('.composer')
  if (composer) resize.observe(composer)
  document.addEventListener('pointerdown', pointer)
  document.addEventListener('keydown', keyboard, true)
  window.addEventListener('resize', updatePosition)
  viewport?.addEventListener('resize', updatePosition)
  viewport?.addEventListener('scroll', updatePosition)
  cleanup(() => {
    clearInterval(timer)
    resize.disconnect()
    position.value = undefined
    document.removeEventListener('pointerdown', pointer)
    document.removeEventListener('keydown', keyboard, true)
    window.removeEventListener('resize', updatePosition)
    viewport?.removeEventListener('resize', updatePosition)
    viewport?.removeEventListener('scroll', updatePosition)
  })
  await nextTick()
  if (!open.value) return
  updatePosition()
  await nextTick()
  closeButton.value?.focus({ preventScroll: true })
})

onBeforeUnmount(() => {
  scope.abort()
  for (const id of stops.keys()) clearStop(id)
})
</script>

<template>
  <div class="execution-connection-status">
    <span v-if="reconnecting" class="execution-pill" role="status" aria-atomic="true">
      <span class="execution-spinner" aria-hidden="true" />
      {{ tr('ai.aiChatView.reconnectZhong') }}
    </span>
    <button
      v-if="active.length || open"
      ref="trigger"
      type="button"
      class="execution-pill task-trigger"
      aria-haspopup="dialog"
      :aria-controls="open ? panelID : undefined"
      :aria-expanded="open"
      @click="open ? close(true) : open = true"
    >
      <!-- Restart only the ring when the dialog uncovers it, preserving button focus. -->
      <span v-if="active.length" :key="open ? 'open' : 'closed'" class="execution-spinner" aria-hidden="true" />
      {{ tr('ai.backgroundTasks.count', { count: active.length }) }}
    </button>
  </div>
  <Teleport to="body">
    <section
      v-if="open"
      :id="panelID"
      ref="panel"
      class="background-task-card"
      :style="position ?? { visibility: 'hidden' }"
      role="dialog"
      :aria-label="tr('ai.backgroundTasks.title')"
    >
      <header>
        <h2>{{ tr('ai.backgroundTasks.title') }}</h2>
        <button ref="closeButton" type="button" class="task-icon-button" :aria-label="tr('ai.backgroundTasks.close')" @click="close(true)">
          <AppIcon name="close" :size="16" />
        </button>
      </header>
      <p v-if="!rows.length" class="task-empty">{{ tr('ai.backgroundTasks.empty') }}</p>
      <ul v-else>
        <li v-for="{ id, task, observation } in rows" :key="id" :data-execution-id="id">
          <div class="task-details">
            <div v-if="task.asset" class="task-asset">{{ task.asset }}</div>
            <div v-if="task.summary" class="task-summary">{{ task.summary }}</div>
            <template v-if="observation.background_task">
              <time :aria-label="tr('ai.backgroundTasks.duration', { duration: duration(task.started_at) })">{{ duration(task.started_at) }}</time>
              <span v-if="observation.background_task.deadline_reached" class="task-hint">{{ tr('ai.backgroundTasks.deadline') }}</span>
              <span v-else-if="stops.get(id)?.state === 'unconfirmed'" class="task-hint" role="status">
                {{ tr('ai.backgroundTasks.unconfirmed') }}
              </span>
              <span v-else-if="observation.status === 'unknown'" class="task-hint" role="status">
                {{ tr('common.status.unknown') }}
              </span>
            </template>
          </div>
          <button
            v-if="observation.background_task"
            type="button"
            class="task-icon-button task-stop"
            :aria-label="tr('ai.backgroundTasks.stop')"
            :title="tr('ai.backgroundTasks.stop')"
            :aria-busy="stops.get(id)?.state === 'waiting' || observation.background_task.deadline_reached"
            :disabled="stops.get(id)?.state === 'waiting' || observation.background_task.deadline_reached"
            @click="stop(id)"
          >
            <span v-if="stops.get(id)?.state === 'waiting' || observation.background_task.deadline_reached" class="execution-spinner" aria-hidden="true" />
            <span v-else class="stop-square" aria-hidden="true" />
          </button>
          <span v-else class="task-terminal" role="status">{{ terminalStatus(observation) }}</span>
        </li>
      </ul>
    </section>
  </Teleport>
</template>

<style scoped>
.execution-connection-status {
  position: absolute;
  z-index: 1;
  inset-inline: 0;
  bottom: calc(100% + 9px);
  display: flex;
  flex-wrap: wrap;
  justify-content: center;
  gap: 6px;
  pointer-events: none;
}
.execution-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 9px;
  border: 1px solid var(--oc-border);
  border-radius: 999px;
  background: var(--theme-oc-surface, var(--oc-surface));
  color: var(--oc-secondary);
  box-shadow: 0 2px 8px #25324714;
  font-size: 12px;
  line-height: 16px;
}
.task-trigger {
  pointer-events: auto;
  cursor: pointer;
}
.task-trigger:hover {
  color: var(--oc-primary);
}
.execution-spinner {
  flex: none;
  width: 12px;
  height: 12px;
  box-sizing: border-box;
  border: 1.5px solid currentColor;
  border-inline-end-color: transparent;
  border-radius: 50%;
  animation: execution-spin 0.8s linear infinite;
}
@keyframes execution-spin {
  to { transform: rotate(360deg); }
}
@media (prefers-reduced-motion: reduce) {
  .execution-spinner { animation: none; }
}
.background-task-card {
  position: fixed;
  z-index: 2100;
  box-sizing: border-box;
  overflow: auto;
  overscroll-behavior: contain;
  padding: 10px 12px;
  color: var(--oc-text);
  background: var(--theme-oc-surface, var(--oc-surface));
  border: 1px solid var(--oc-border);
  border-radius: 12px;
  box-shadow: 0 8px 26px rgb(0 0 0 / 14%);
  font-size: 13px;
  line-height: 1.5;
}
.background-task-card header,
.background-task-card li {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.background-task-card h2 {
  margin: 0;
  font-size: 13px;
}
.background-task-card ul {
  margin: 0;
  padding: 0;
  list-style: none;
}
.background-task-card li {
  padding: 8px 0;
  border-top: 1px solid var(--oc-border);
}
.task-details {
  min-width: 0;
  overflow-wrap: anywhere;
}
.task-asset { font-weight: 600; }
.task-summary { color: var(--oc-secondary); }
.task-details time, .task-empty, .task-hint, .task-terminal {
  color: var(--oc-muted);
  font-size: 12px;
}
.task-details time {
  font-variant-numeric: tabular-nums;
}
.task-hint { margin-inline-start: 6px; }
.task-terminal { flex: none; }
.task-icon-button {
  display: grid;
  place-items: center;
  flex: 0 0 auto;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  cursor: pointer;
}
.task-icon-button:hover:not(:disabled) {
  color: var(--oc-text);
  background: var(--oc-hover);
}
.task-icon-button:disabled { cursor: default; }
@media (pointer: coarse) {
  .task-icon-button {
    width: 44px;
    height: 44px;
  }
}
.stop-square {
  width: 10px;
  height: 10px;
  border-radius: 2px;
  background: currentColor;
}
</style>
