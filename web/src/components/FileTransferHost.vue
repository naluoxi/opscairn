<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref, watch } from 'vue'
import { fileTransfers, dismissFileTransfer, fileTransferTone } from '@/stores/fileTransfers'
import AppIcon from './AppIcon.vue'

const panel = ref<HTMLElement | null>(null)
const collapsed = ref(false)
const pointerInside = ref(false)
const focusInside = ref(false)
const latestTaskID = computed(() => fileTransfers.value[fileTransfers.value.length - 1]?.id)
const activeCount = computed(() => fileTransfers.value.filter((task) => task.active).length)
const allSucceeded = computed(() => fileTransfers.value.length > 0 &&
  fileTransfers.value.every((task) => fileTransferTone(task) === 'success'))

watch(latestTaskID, (id) => {
  if (id !== undefined) {
    collapsed.value = false
  } else {
    pointerInside.value = false
    focusInside.value = false
  }
})

watch([latestTaskID, collapsed, allSucceeded, pointerInside, focusInside], (_, __, onCleanup) => {
  if (collapsed.value || !allSucceeded.value || pointerInside.value || panel.value?.matches(':focus-within')) return
  const timer = setTimeout(() => {
    if (!panel.value?.matches(':focus-within')) collapsed.value = true
  }, 5000)
  onCleanup(() => clearTimeout(timer))
}, { flush: 'post' })

function onFocusOut(event: FocusEvent) {
  focusInside.value = event.relatedTarget instanceof Node && !!panel.value?.contains(event.relatedTarget)
}
</script>

<template>
  <Transition name="transfer-panel">
    <aside
      v-if="fileTransfers.length"
      ref="panel"
      class="file-transfer-host"
      :aria-label="tr('files.fileTransferHost.fileChuanShu')"
      aria-live="polite"
      @pointerenter="pointerInside = true"
      @pointerleave="pointerInside = false"
      @focusin="focusInside = true"
      @focusout="onFocusOut"
    >
      <header>
        <button class="transfer-toggle" :aria-expanded="!collapsed" @click="collapsed = !collapsed">
          {{ tr('files.fileTransferHost.fileChuanShu') }}
          <AppIcon name="chevronLeft" :size="16" :class="{ expanded: !collapsed }" />
        </button>
        <el-button v-if="!activeCount" link size="small" @click="fileTransfers.slice().forEach((task) => dismissFileTransfer(task.id))">{{ tr('files.fileTransferHost.clear') }}</el-button>
      </header>
      <div class="transfer-body" :class="{ 'is-collapsed': collapsed }" :inert="collapsed">
        <div class="transfer-clip">
          <div class="transfer-list">
            <section v-for="task in fileTransfers.slice().reverse()" :key="task.id" class="transfer-task" :class="fileTransferTone(task)">
              <div class="transfer-title">
                <strong>{{ task.title }}</strong>
                <el-button v-if="task.active && task.cancel" link size="small" @click="task.cancel()">{{ tr('files.fileTransferHost.cancel') }}</el-button>
                <el-button v-else-if="!task.active" link size="small" :aria-label="tr('files.fileTransferHost.guanBi', { title: task.title })" @click="dismissFileTransfer(task.id)"><AppIcon name="close" :size="15" /></el-button>
              </div>
              <el-progress
                :percentage="Math.max(0, Math.min(100, Math.floor(task.percentage)))"
                :stroke-width="4"
                :status="fileTransferTone(task) === 'error' ? 'exception' : fileTransferTone(task) === 'warning' ? 'warning' : fileTransferTone(task) === 'success' ? 'success' : undefined"
              />
              <p :role="fileTransferTone(task) === 'error' ? 'alert' : 'status'">{{ task.state }}</p>
              <details v-if="task.details.length">
                <summary>{{ tr('files.fileTransferHost.xiangQing') }}</summary>
                <ul>
                  <li v-for="(detail, index) in task.details" :key="index">{{ detail }}</li>
                </ul>
              </details>
            </section>
          </div>
        </div>
      </div>
    </aside>
  </Transition>
</template>

<style scoped>
.file-transfer-host {
  position: fixed;
  right: max(20px, env(safe-area-inset-right));
  bottom: max(20px, env(safe-area-inset-bottom));
  /* Keep transfer controls below dialog overlays so subsequent copies remain usable. */
  z-index: 1999;
  width: min(380px, calc(100dvw - 32px));
  border: 1px solid var(--oc-border);
  border-radius: var(--oc-radius-control);
  background: var(--oc-surface);
  color: var(--oc-text);
  box-shadow: 0 8px 28px rgb(0 0 0 / 15%);
  font-size: 12px;
}
header,
.transfer-title {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
header {
  padding: 10px 14px;
}
.transfer-toggle {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 0;
  border: 0;
  background: transparent;
  color: inherit;
  font: inherit;
  cursor: pointer;
}
.transfer-toggle svg {
  transform: rotate(90deg);
}
.transfer-toggle svg.expanded {
  transform: rotate(-90deg);
}
.transfer-body {
  display: grid;
  grid-template-rows: 1fr;
}
.transfer-body.is-collapsed {
  grid-template-rows: 0fr;
}
.transfer-clip {
  min-height: 0;
  overflow: hidden;
}
.transfer-list {
  max-height: min(420px, 55dvh);
  overflow: auto;
}
@media (prefers-reduced-motion: no-preference) {
  .transfer-body {
    transition: grid-template-rows 180ms ease;
  }
  .transfer-toggle svg {
    transition: transform 180ms ease;
  }
  .transfer-panel-leave-active {
    pointer-events: none;
    transition: transform 200ms ease-in, opacity 200ms ease-in;
  }
  .transfer-panel-leave-to {
    transform: translateX(calc(100% + max(20px, env(safe-area-inset-right))));
    opacity: 0;
  }
}
.transfer-task {
  padding: 12px 14px;
  border-top: 1px solid var(--oc-border);
}
.transfer-title {
  margin-bottom: 8px;
}
strong {
  min-width: 0;
  overflow-wrap: anywhere;
  font-weight: 500;
}
p {
  margin: 8px 0 4px;
  overflow-wrap: anywhere;
}
.error p {
  color: var(--el-color-danger);
}
.warning p {
  color: var(--oc-text);
}
.cancelled p {
  color: var(--oc-secondary);
}
.cancelled :deep(.el-progress-bar__inner) {
  background: var(--oc-muted);
}
details {
  margin-top: 8px;
}
summary {
  cursor: pointer;
  color: var(--oc-primary);
}
ul {
  padding-left: 18px;
  max-height: 160px;
  overflow: auto;
  overflow-wrap: anywhere;
}
</style>
