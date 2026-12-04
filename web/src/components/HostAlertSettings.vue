<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { locale, punctuation, tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { alertsApi, type AlertMaintenance, type HostAlertSettings } from '@/apis/alerts'
import { alertTime } from '@/alertPresentation'
import { useAuth } from '@/stores/auth'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import FormDialog from './FormDialog.vue'
import AlertRulesSettings from './AlertRulesSettings.vue'

const props = defineProps<{
  modelValue: boolean
  hostId: string
  hostName: string
}>()
const emit = defineEmits<{
  'update:modelValue': [open: boolean]
  updated: []
}>()
const { user } = useAuth()
const admin = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
const rules = ref<InstanceType<typeof AlertRulesSettings>>()
const maintenance = ref<AlertMaintenance>()
const duration = ref('60')
const customEnd = ref<Date>()
const reason = ref('')
const reasonElement = ref<HTMLElement>()
const reasonExpanded = ref(false)
const reasonOverflowing = ref(false)
let reasonObserver: ResizeObserver | undefined

function measureReason() {
  const element = reasonElement.value
  reasonOverflowing.value = Boolean(
    element && element.scrollHeight > parseFloat(getComputedStyle(element).lineHeight) * 3 + 1,
  )
}
watch(
  reasonElement,
  (element) => {
    reasonObserver?.disconnect()
    if (!element) return
    reasonObserver = new ResizeObserver(measureReason)
    reasonObserver.observe(element)
    measureReason()
  },
  { flush: 'post' },
)
watch(
  () => maintenance.value?.reason,
  () => {
    reasonExpanded.value = false
    void nextTick(measureReason)
  },
)
const saving = ref(false)
const error = ref('')
const conflicted = ref(false)
const now = ref(Date.now())
const timer = window.setInterval(() => {
  now.value = Date.now()
}, 1000)
const active = computed(
  () => maintenance.value?.active && Date.parse(maintenance.value.ends_at ?? '') > now.value,
)
function endTime(value?: string | null) {
  return value
    ? new Date(value).toLocaleString(locale.value, {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      })
    : '—'
}
function exactEndTime(value?: string | null) {
  return punctuation.value.withParentheses(alertTime(value), Intl.DateTimeFormat().resolvedOptions().timeZone)
}
const dirty = computed(() => Boolean(reason.value || customEnd.value || duration.value !== '60'))
let disposed = false

function loaded(settings: HostAlertSettings) {
  maintenance.value = settings.maintenance
  conflicted.value = false
}
function failed() {
  maintenance.value = undefined
  error.value = ''
}
async function reload() {
  try {
    const settings = await alertsApi.host(props.hostId)
    if (disposed) return
    loaded(settings)
    error.value = ''
  } catch (cause) {
    if (!disposed) error.value = formError(cause)
  }
}
async function changeMaintenance(end: boolean) {
  if (!admin.value || saving.value || !maintenance.value || conflicted.value) return
  const ends =
    duration.value === 'custom'
      ? customEnd.value
      : new Date(Date.now() + Number(duration.value) * 60000)
  if (
    !end &&
    (!ends || ends.getTime() <= Date.now() || ends.getTime() > Date.now() + 30 * 86400000)
  ) {
    error.value = tr('alerts.hostAlertSettings.chooseWeiLai30TianNeiJieShuTime')
    return
  }
  saving.value = true
  error.value = ''
  const version = maintenance.value.version
  try {
    await confirmDialog(
      end
        ? tr('alerts.hostAlertSettings.jiangRestoreAlertNotification', { hostName: props.hostName })
        : tr('alerts.hostAlertSettings.zhiZanTingNotificationAlertRengJiLu', { hostName: props.hostName, time: exactEndTime(ends!.toISOString()) }),
      end ? tr('alerts.hostAlertSettings.jieShuWeiHu') : tr('alerts.hostAlertSettings.jinRuWeiHu'),
      { confirmButtonText: end ? tr('alerts.hostAlertSettings.jieShuWeiHu2') : tr('alerts.hostAlertSettings.jinRuWeiHu2') },
    )
    const settings = end
      ? await alertsApi.endMaintenance(props.hostId, version)
      : await alertsApi.maintenance(props.hostId, {
          version,
          ends_at: ends!.toISOString(),
          reason: reason.value,
        })
    if (disposed) return
    loaded(settings)
    reason.value = ''
    customEnd.value = undefined
    duration.value = '60'
    emit('updated')
  } catch (cause) {
    if (disposed || cause === 'cancel') return
    const response = (cause as { response?: { status?: number } }).response
    conflicted.value = !response || response.status === 409
    if (response?.status === 401 || response?.status === 403) maintenance.value = undefined
    error.value = !response
      ? tr('alerts.hostAlertSettings.saveResultCannotConfirm')
      : conflicted.value
        ? tr('alerts.hostAlertSettings.weiHuStatusYiBianGengAgainJiaZai')
        : formError(cause)
  } finally {
    saving.value = false
  }
}
onBeforeUnmount(() => {
  disposed = true
  reasonObserver?.disconnect()
  window.clearInterval(timer)
})
</script>

<template>
  <FormDialog
    :model-value="modelValue"
    :title="tr('alerts.hostAlertSettings.alertYuWeiHu', { hostName })"
    width="1000px"
    :dirty="Boolean(rules?.dirty || dirty)"
    :busy="Boolean(saving || rules?.busy)"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <section
      v-if="maintenance || admin"
      class="host-maintenance"
      aria-labelledby="maintenance-title"
    >
      <div class="maintenance-heading">
        <h2 id="maintenance-title">
          {{ active ? tr('alerts.hostAlertSettings.weiHuZhongNotificationZanTing') : tr('alerts.hostAlertSettings.weiHu') }}
        </h2>
        <el-popover
          v-if="active"
          trigger="click"
          :width="280"
          :content="exactEndTime(maintenance?.ends_at)"
        >
          <template #reference>
            <button
              type="button"
              class="maintenance-expiry"
              :aria-label="tr('alerts.hostAlertSettings.weiHuJieZhiTimeDianJiChaKan', { time: exactEndTime(maintenance?.ends_at) })"
            >
              {{ tr('alerts.hostAlertSettings.zhi', { time: endTime(maintenance?.ends_at) }) }}
            </button>
          </template>
        </el-popover>
        <el-button
          class="oc-stable-loading"
          v-if="active && admin"
          :disabled="saving || conflicted"
          :loading="saving"
          :aria-busy="saving"
          @click="changeMaintenance(true)"
        >
          {{ tr('alerts.hostAlertSettings.tiQianJieShu') }}
        </el-button>
      </div>
      <div v-if="active && maintenance" class="maintenance-operator">
        <span class="maintenance-actor"
          >{{ maintenance.operator_name }}<span v-if="maintenance.reason">{{ punctuation.colon }}</span></span
        >
        <div v-if="maintenance.reason" class="maintenance-reason-content">
          <p
            id="maintenance-reason"
            ref="reasonElement"
            class="maintenance-reason"
            :class="{ 'is-collapsed': !reasonExpanded }"
          >
            {{ maintenance.reason }}
          </p>
          <button
            v-if="reasonOverflowing"
            type="button"
            class="maintenance-reason-toggle"
            :aria-expanded="reasonExpanded"
            aria-controls="maintenance-reason"
            :aria-label="reasonExpanded ? tr('alerts.hostAlertSettings.shouQiWeiHuYuanYin') : tr('alerts.hostAlertSettings.zhanKaiWeiHuYuanYin')"
            @click="reasonExpanded = !reasonExpanded"
          >
            {{ reasonExpanded ? tr('alerts.hostAlertSettings.shouQi') : tr('alerts.hostAlertSettings.zhanKai') }}
          </button>
        </div>
      </div>
      <div v-if="!active && admin" class="maintenance-form">
        <SegmentedControl
          v-model="duration"
          :aria-label="tr('alerts.hostAlertSettings.weiHuShiZhang')"
          :disabled="saving || !maintenance"
          :options="[
            { value: '30', label: tr('alerts.hostAlertSettings.value30FenZhong') },
            { value: '60', label: tr('alerts.hostAlertSettings.value1XiaoShi') },
            { value: 'custom', label: tr('alerts.hostAlertSettings.ziDingYi') },
          ]"
        />
        <el-date-picker
          v-if="duration === 'custom'"
          v-model="customEnd"
          type="datetime"
          :placeholder="tr('alerts.hostAlertSettings.jieShuTime')"
          :aria-label="tr('alerts.hostAlertSettings.weiHuJieShuTime')"
          :disabled="saving"
        />
        <el-input
          v-model="reason"
          :placeholder="tr('alerts.hostAlertSettings.weiHuYuanYinKeXuan')"
          :aria-label="tr('alerts.hostAlertSettings.weiHuYuanYin')"
          :maxlength="240"
          :disabled="saving || !maintenance"
        />
        <el-button
          class="oc-stable-loading"
          type="primary"
          :disabled="!maintenance || conflicted"
          :loading="saving"
          :aria-busy="saving"
          @click="changeMaintenance(false)"
        >
          {{ tr('alerts.hostAlertSettings.jinRuWeiHu2') }}
        </el-button>
      </div>
      <p v-else-if="maintenance && !active && !admin" class="maintenance-operator">{{ tr('alerts.hostAlertSettings.weiZaiWeiHuZhong') }}</p>
      <div v-if="error" class="maintenance-error" role="alert">
        <span>{{ error }}</span>
        <el-button v-if="conflicted" link type="primary" :disabled="saving" @click="reload"
          >{{ tr('alerts.hostAlertSettings.reload') }}</el-button
        >
      </div>
    </section>
    <AlertRulesSettings
      ref="rules"
      :host-id="hostId"
      :readonly="!admin"
      @host-loaded="loaded"
      @failed="failed"
    />
    <template #footer="{ close }">
      <el-button class="host-settings-close" :disabled="saving || rules?.busy" @click="close"
        >{{ tr('alerts.hostAlertSettings.close') }}</el-button
      >
    </template>
  </FormDialog>
</template>

<style scoped>
.host-maintenance {
  margin-bottom: 28px;
  padding-bottom: 24px;
  border-bottom: 1px solid var(--oc-border);
}
.maintenance-heading {
  display: flex;
  gap: 12px;
  align-items: center;
  flex-wrap: wrap;
  margin-bottom: 14px;
}
h2 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}
.maintenance-expiry,
.maintenance-operator {
  color: var(--oc-secondary);
  font-size: 12px;
}
.maintenance-expiry {
  padding: 4px 0;
  border: 0;
  background: none;
  font: inherit;
  color: var(--oc-secondary);
  cursor: pointer;
  text-decoration: underline dotted;
  text-underline-offset: 3px;
}
.maintenance-operator {
  display: flex;
  margin: 0;
  overflow-wrap: anywhere;
}
.maintenance-actor {
  flex-shrink: 0;
  max-width: 40%;
}
.maintenance-reason-content {
  min-width: 0;
}
.maintenance-reason {
  margin: 0;
  line-height: 1.6;
}
.maintenance-reason.is-collapsed {
  display: -webkit-box;
  -webkit-line-clamp: 3;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.maintenance-reason-toggle {
  min-width: 44px;
  padding: 0 8px;
  border: 0;
  background: none;
  color: var(--oc-primary);
  font: inherit;
  cursor: pointer;
}
.maintenance-form {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
}
.maintenance-form > .el-input {
  flex: 1;
  min-width: 180px;
}
.maintenance-error {
  display: flex;
  gap: 10px;
  align-items: center;
  color: var(--oc-danger);
  margin-top: 12px;
}
@media (max-width: 600px) {
  .host-maintenance :deep(.el-button),
  .host-settings-close,
  .maintenance-reason-toggle,
  .maintenance-expiry {
    min-height: 44px;
  }
  .maintenance-form {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
  }
  .maintenance-form > .segmented-control,
  .maintenance-form > :deep(.el-date-editor) {
    grid-column: 1 / -1;
    width: 100%;
  }
  .maintenance-form > .el-input {
    --el-input-height: 42px;
    min-height: 42px;
    min-width: 0;
  }
  .maintenance-form :deep(.el-input__wrapper) {
    min-height: 42px;
    box-sizing: border-box;
  }
  .maintenance-form :deep(.el-input__inner) {
    height: 40px;
    line-height: 40px;
  }
  .maintenance-form :deep(.el-button) {
    min-height: 40px;
  }
}
</style>
