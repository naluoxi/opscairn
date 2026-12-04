<script setup lang="ts">
import { tr } from '@/i18n'
import { ref, watch } from 'vue'
import { readAlertEvent, type AlertEvent } from '@/apis/alerts'
import { alertEventValue, alertKindLabel, alertTime, alertValue } from '@/alertPresentation'

const props = defineProps<{ eventId: string; prompt: string }>()
const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone
const event = ref<AlertEvent>()
watch(() => props.eventId, async (id, _, cleanup) => {
  const controller = new AbortController()
  cleanup(() => controller.abort())
  event.value = undefined
  try {
    const result = await readAlertEvent(id, controller.signal)
    if (!controller.signal.aborted) event.value = result
  } catch {
    // Historical messages remain readable when access to the event has changed.
  }
}, { immediate: true })
</script>

<template>
  <section class="diagnosis-context">
    <strong>{{ event ? tr('alerts.alertDiagnosisContext.fenXiDeAlert', { hostName: event.host_name, alertKindLabel: alertKindLabel(event.kind) }) : tr('alerts.alertDiagnosisContext.fenXiAlertShiJian', { eventId }) }}</strong>
    <span>{{ tr('alerts.alertDiagnosisContext.zhiDuPaiZhang') }}</span>
    <p v-if="event">{{ tr('alerts.alertDiagnosisContext.yuZhi', { alertEventValue: alertEventValue(event), alertValue: alertValue(event.kind, event.threshold), time: alertTime(event.occurred_at), timezone }) }}</p>
    <RouterLink :to="{ path: '/alerts', query: { event: eventId } }">{{ tr('alerts.alertDiagnosisContext.chaKanYuanAlert') }}</RouterLink>
    <details><summary>{{ tr('alerts.alertDiagnosisContext.yuanShiRequest') }}</summary><p>{{ prompt }}</p></details>
  </section>
</template>

<style scoped>
.diagnosis-context { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px 12px; }
.diagnosis-context > span, .diagnosis-context details { color: var(--oc-secondary); font-size: 12px; }
.diagnosis-context p, .diagnosis-context details { width: 100%; margin: 0; overflow-wrap: anywhere; }
.diagnosis-context summary { cursor: pointer; }
.diagnosis-context a { color: var(--oc-primary); }
</style>
