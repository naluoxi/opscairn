<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { alertsApi, type AlertDelivery } from '@/apis/alerts'
import { alertTime, deliveryCode, deliveryState } from '@/alertPresentation'
import { formError } from '@/utils/forms'
import { useMediaQuery } from '@/utils/viewport'
import CollectionState from './CollectionState.vue'

const items = ref<AlertDelivery[]>([])
const loading = ref(true)
const error = ref('')
const appendError = ref('')
const viewport = ref<HTMLElement>()
const compact = useMediaQuery('(max-width: 1024px)')
const seen = new Set<string>()
const usedCursors = new Set<string>()
let nextCursor: string | undefined
let request: AbortController | undefined
let resize: ResizeObserver | undefined
let frame = 0

function load() {
  request?.abort()
  items.value = []
  seen.clear()
  usedCursors.clear()
  nextCursor = undefined
  appendError.value = ''
  return loadPage()
}

async function loadPage(cursor?: string) {
  const controller = new AbortController()
  request = controller
  loading.value = true
  error.value = ''
  try {
    const page = await alertsApi.deliveries(cursor, controller.signal)
    if (request !== controller) return
    if (cursor) usedCursors.add(cursor)
    nextCursor = page.next_cursor && !usedCursors.has(page.next_cursor) ? page.next_cursor : undefined
    const fresh = page.items.filter((item) => {
      if (seen.has(item.event_id)) return false
      seen.add(item.event_id)
      return true
    })
    items.value = [...items.value, ...fresh]
  } catch (cause) {
    if (controller.signal.aborted || request !== controller) return
    const failure = formError(cause, tr('alerts.alertDeliveries.notificationJiLuLoadFailed'))
    if (cursor) appendError.value = failure
    else error.value = failure
  } finally {
    if (request === controller) {
      request = undefined
      loading.value = false
      void nextTick(scheduleBottomCheck)
    }
  }
}

function checkBottom(event?: Event) {
  if (!nextCursor || request || appendError.value) return
  const scroller = compact.value ? viewport.value : viewport.value?.querySelector('.el-scrollbar__wrap')
  if (!scroller?.clientHeight || (event && event.target !== scroller)) return
  if (scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop <= 80) void loadPage(nextCursor)
}

function scheduleBottomCheck() {
  cancelAnimationFrame(frame)
  // Element Plus updates the scrollbar dimensions after rendering the rows.
  frame = requestAnimationFrame(() => {
    frame = requestAnimationFrame(() => checkBottom())
  })
}

onMounted(() => {
  resize = new ResizeObserver(scheduleBottomCheck)
  if (viewport.value) resize.observe(viewport.value)
  void load()
})
watch(compact, () => { void nextTick(scheduleBottomCheck) })
onBeforeUnmount(() => {
  cancelAnimationFrame(frame)
  resize?.disconnect()
  request?.abort()
  request = undefined
  nextCursor = undefined
})
defineExpose({ reload: load })
</script>

<template>
  <section class="alert-deliveries" aria-labelledby="alert-deliveries-title">
    <header class="delivery-heading">
      <h3 id="alert-deliveries-title">{{ tr('alerts.alertDeliveries.notificationJiLu') }}</h3>
      <el-button link type="primary" :loading="loading && !items.length" @click="load">{{ tr('alerts.alertDeliveries.refresh') }}</el-button>
    </header>
    <div ref="viewport" class="delivery-viewport" :tabindex="compact && items.length ? 0 : undefined" @scroll.capture="checkBottom">
      <CollectionState :loading="loading" :error="error" :count="items.length" :empty-text="tr('alerts.alertDeliveries.zanWuNotificationJiLu')" @retry="load">
        <el-table v-responsive-table class="oc-list-surface" :data="items" row-key="event_id" :scrollbar-tabindex="compact ? undefined : 0" :aria-label="tr('alerts.alertDeliveries.notificationJiLu')">
          <el-table-column :label="tr('alerts.alertDeliveries.updatedAt')" min-width="180">
            <template #default="{ row }">{{ alertTime(row.updated_at) }}</template>
          </el-table-column>
          <el-table-column :label="tr('alerts.alertDeliveries.status')" width="110">
            <template #default="{ row }">{{ deliveryState(row.status) }}</template>
          </el-table-column>
          <el-table-column prop="attempts" :label="tr('alerts.alertDeliveries.changShiCiShu')" width="100" />
          <el-table-column :label="tr('alerts.alertDeliveries.httpStatus')" width="110">
            <template #default="{ row }">{{ row.http_status || '—' }}</template>
          </el-table-column>
          <el-table-column class-name="oc-mobile-full" :label="tr('alerts.alertDeliveries.result')" min-width="180">
            <template #default="{ row }">{{ row.code && !['delivered', 'pending'].includes(row.code) ? deliveryCode(row.code) : '—' }}</template>
          </el-table-column>
          <el-table-column :label="tr('alerts.alertDeliveries.xiaCiChangShi')" min-width="180">
            <template #default="{ row }">{{ alertTime(row.next_attempt_at) }}</template>
          </el-table-column>
        </el-table>
      </CollectionState>
    </div>
    <p v-if="appendError" class="delivery-error oc-state-error" role="alert">{{ appendError }}</p>
  </section>
</template>

<style scoped>
.delivery-viewport {
  --delivery-body-limit: min(52dvh, 28rem);
}

@media (width > 1024px) {
  .delivery-viewport :deep(.el-scrollbar__wrap) {
    max-height: var(--delivery-body-limit);
  }
}

@media (max-width: 1024px) {
  .delivery-viewport {
    max-height: var(--delivery-body-limit);
    overflow-y: auto;
  }
}

.delivery-error {
  margin-top: 8px;
}

.delivery-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 20px;
}

h3 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}
</style>
