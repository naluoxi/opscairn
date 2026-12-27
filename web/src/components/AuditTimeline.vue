<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef } from 'vue'
import { auditApi, type AuditLog, type AuditOperation } from '@/apis/audit'
import { auditAction, auditActor, auditOutcome, auditResourceName, auditSummary } from '@/auditPresentation'
import { locale, tr } from '@/i18n'
import AppIcon from '@/components/AppIcon.vue'

const props = defineProps<{ operation: AuditOperation; snapshot: string }>()
const events = shallowRef<AuditLog[]>([])
const total = ref(props.operation.event_count)
const loading = ref(false)
const failed = ref(false)
const expanded = reactive(new Set<string>())
const scope = new AbortController()
let page = 1

const timeFormat = computed(() => {
  const { started_at, created_at } = props.operation
  const spansDays = new Date(started_at).toDateString() !== new Date(created_at).toDateString()
  const options = {
    ...(spansDays ? { year: 'numeric', month: '2-digit', day: '2-digit' } as const : {}),
    hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3, hourCycle: 'h23',
  } as const
  return new Intl.DateTimeFormat(locale.value, options)
})

async function loadMore() {
  if (loading.value) return
  loading.value = true
  failed.value = false
  try {
    const result = await auditApi.events(props.operation.id, props.snapshot, page, scope.signal)
    if (scope.signal.aborted) return
    events.value = [...events.value, ...result.items]
    total.value = result.total
    page = result.page + 1
  } catch {
    if (!scope.signal.aborted) failed.value = true
  } finally {
    loading.value = false
  }
}

function eventContext(event: AuditLog) {
  const actor = auditActor(event)
  const sameActor = event.detail.actor_id && props.operation.detail.actor_id
    ? event.detail.actor_id === props.operation.detail.actor_id
    : actor === auditActor(props.operation)
  const resource = auditResourceName(event.detail)
  const summary = auditSummary(event.detail, event.action)
  const path = event.detail.path
  return [
    !sameActor && actor,
    resource !== auditResourceName(props.operation.detail) && resource,
    summary !== auditSummary(props.operation.detail, props.operation.action) && summary,
    path !== props.operation.detail.path && path,
  ].filter(Boolean).join(' · ')
}

function toggle(id: string, event: Event) {
  if ((event.currentTarget as HTMLDetailsElement).open) expanded.add(id)
  else expanded.delete(id)
}

onMounted(loadMore)
onBeforeUnmount(() => scope.abort())
</script>

<template>
  <section class="audit-timeline" :aria-busy="loading">
    <h3>{{ tr('audit.auditLogView.timeline') }} <span>{{ total }}</span></h3>
    <ol>
      <li v-for="event in events" :key="event.id" :class="`outcome-${event.detail.outcome}`">
        <details @toggle="toggle(event.id, $event)">
          <summary>
            <time :datetime="event.created_at" :title="event.created_at">{{ timeFormat.format(new Date(event.created_at)) }}</time>
            <span class="phase-label">{{ auditAction(event.action) }}</span>
            <span class="audit-state">{{ auditOutcome(event.action, event.detail) }}</span>
            <span class="technical">{{ tr('audit.auditLogView.jiShuXiangQing') }} <AppIcon name="chevronDown" :size="13" /></span>
            <span class="event-context">{{ eventContext(event) }}</span>
          </summary>
          <template v-if="expanded.has(event.id)">
            <dl>
              <dt>{{ tr('audit.auditLogView.jiLuId') }}</dt>
              <dd>{{ event.id }}</dd>
              <dt>{{ tr('audit.auditLogView.actionZheBiaoShi') }}</dt>
              <dd>{{ event.actor }}</dd>
              <dt>{{ tr('audit.auditLogView.shiJianDaiMa') }}</dt>
              <dd>{{ event.action }}</dd>
              <dt>{{ tr('audit.auditLogView.ziYuanBiaoShi') }}</dt>
              <dd>{{ event.target || '—' }}</dd>
            </dl>
            <pre>{{ JSON.stringify(event.detail, null, 2) }}</pre>
          </template>
        </details>
      </li>
    </ol>
    <p v-if="failed" role="alert">{{ tr('audit.auditLogView.timelineFailed') }}</p>
    <el-button v-if="failed || events.length < total" link type="primary" :loading="loading" @click="loadMore">
      {{ failed ? tr('audit.auditLogView.retry') : tr('audit.auditLogView.loadMore') }}
    </el-button>
  </section>
</template>

<style scoped>
.audit-timeline {
  margin-top: 22px;
  border-top: 1px solid var(--oc-border);
  font-size: 13px;
  line-height: 1.6;
}

h3 {
  margin: 20px 0 8px;
  font-size: 14px;
  color: var(--oc-text);
}

h3 span {
  margin-inline-start: 6px;
  font-weight: 400;
  color: var(--oc-muted);
}

ol {
  margin: 0;
  padding: 0;
  list-style: none;
}

li {
  --phase-color: var(--oc-muted);
  position: relative;
  padding-left: 22px;
  overflow-wrap: anywhere;
}

li::before {
  content: '';
  position: absolute;
  left: 1px;
  top: 16px;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background-color: var(--phase-color);
}

li:not(:last-child)::after {
  content: '';
  position: absolute;
  left: 4px;
  top: 28px;
  bottom: -12px;
  width: 2px;
  background: var(--oc-border);
}

.outcome-succeeded { --phase-color: var(--el-color-success); }
.outcome-dispatched { --phase-color: var(--oc-primary); }
.outcome-failed, .outcome-denied { --phase-color: var(--el-color-danger); }

summary {
  display: grid;
  grid-template-columns: 98px minmax(0, 1fr) 20% max-content;
  align-items: baseline;
  gap: 2px 12px;
  padding-block: 10px;
  cursor: pointer;
}

time {
  color: var(--oc-secondary);
  font-variant-numeric: tabular-nums;
}

.phase-label {
  color: var(--oc-text);
  font-weight: 500;
}

.audit-state {
  text-align: right;
  color: var(--phase-color);
}

.event-context, .technical {
  color: var(--oc-muted);
  font-size: 12px;
}

.event-context { grid-column: 2 / -1; }
.event-context:empty { display: none; }

.technical {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  justify-self: end;
}

summary:hover .technical, details[open] .technical { color: var(--oc-primary); }
summary::-webkit-details-marker { display: none; }
details[open] svg { transform: rotate(180deg); }

dl {
  display: grid;
  grid-template-columns: minmax(0, 28%) minmax(0, 1fr);
  gap: 6px 14px;
  margin: 0 0 10px;
  font-size: 12px;
}

dt { color: var(--oc-muted); }

dd, pre {
  margin: 0;
  font-family: var(--oc-font-mono, "SFMono-Regular", Consolas, monospace);
  font-size: 12px;
}

pre {
  margin-bottom: 12px;
  padding: 12px;
  max-height: 360px;
  overflow: auto;
  white-space: pre-wrap;
  background: var(--oc-bg);
  border-radius: var(--oc-radius-control);
}

p { color: var(--el-color-danger); }

@media (max-width: 540px) {
  summary { grid-template-columns: minmax(0, 1fr) minmax(100px, 40%); }
  .technical { grid-area: 1 / 2; }
  .event-context { grid-column: 1 / -1; }
}
</style>
