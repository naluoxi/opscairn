<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import type { FormInstance } from 'element-plus'
import { alertsApi, type AlertKind, type AlertRule, type HostAlertRule, type HostAlertSettings } from '@/apis/alerts'
import { alertBinary, alertGrowth, alertRecovery, alertUnit, smartRuleLimits, alertKinds, alertKindLabel, alertRuleError, alertValue, type AlertRuleField } from '@/alertPresentation'
import { formError, validateAndFocus } from '@/utils/forms'
import CollectionState from './CollectionState.vue'

type EditableRule = AlertRule & Partial<Pick<HostAlertRule, 'inherited' | 'override_version' | 'default_rule'>>
const props = defineProps<{ hostId?: string; readonly?: boolean }>()
const emit = defineEmits<{ 'host-loaded': [settings: HostAlertSettings]; failed: [cause: unknown] }>()
interface RuleEditor {
  saved: EditableRule
  draft: EditableRule
  saving: boolean
  loading: boolean
  conflict: boolean
  reloaded: boolean
  error: string
  saveConfirmed?: boolean
}

const editors = ref<RuleEditor[]>([])
const loading = ref(false)
const group = ref('basic')
const visibleEditors = computed(() => editors.value.filter(editor => editor.draft.kind.startsWith('smart_') === (group.value === 'smart')))
const error = ref('')
const forms = new Map<AlertKind, FormInstance>()
const dirty = (editor: RuleEditor) => ['enabled', 'threshold', 'recovery_threshold', 'hold_seconds', 'inherited'].some((key) =>
  editor.draft[key as keyof EditableRule] !== editor.saved[key as keyof EditableRule])
const busy = computed(() => loading.value || editors.value.some((editor) => editor.saving || editor.loading))
let request: AbortController | undefined
let disposed = false

function setForm(kind: AlertKind, form: unknown) {
  if (form) forms.set(kind, form as FormInstance)
  else forms.delete(kind)
}

function validation(editor: RuleEditor) {
  const fields: AlertRuleField[] = ['threshold', 'recovery_threshold', 'hold_seconds']
  return Object.fromEntries(fields.map((field) => [field, [{
    validator: (_rule: unknown, _value: unknown, done: (error?: Error) => void) => {
      const message = alertRuleError(editor.draft, field)
      done(message ? new Error(message) : undefined)
    },
    trigger: 'blur',
  }]]))
}

function invalidate(cause: unknown) {
  const status = (cause as { response?: { status?: number } }).response?.status
  if (status === 401 || status === 403) {
    editors.value = []
    error.value = props.hostId && props.readonly ? tr('alerts.alertRulesSettings.wuQuanChaKanAssetAlert') : tr('alerts.alertRulesSettings.wuQuanManageAlertRule')
    emit('failed', cause)
  }
}

async function load() {
  if (busy.value || disposed) return
  request?.abort()
  const controller = new AbortController()
  request = controller
  loading.value = true
  error.value = ''
  try {
    const settings = props.hostId ? await alertsApi.host(props.hostId, controller.signal) : undefined
    const rules = settings?.rules ?? await alertsApi.rules(controller.signal)
    if (settings) emit('host-loaded', settings)
    if (disposed || request !== controller) return
    editors.value = alertKinds.map(({ value }) => {
      const rule = rules.find((item) => item.kind === value)
      if (!rule) throw new Error('missing rule')
      return { saved: { ...rule }, draft: { ...rule }, saving: false, loading: false, conflict: false, reloaded: false, error: '' }
    })
  } catch (cause) {
    if (controller.signal.aborted) return
    error.value = formError(cause, tr('alerts.alertRulesSettings.alertRuleLoadFailed'))
    emit('failed', cause)
    invalidate(cause)
  } finally {
    if (request === controller) loading.value = false
  }
}

async function reload(editor: RuleEditor) {
  if (editor.saving || editor.loading || disposed) return
  editor.loading = true
  try {
    const settings = props.hostId ? await alertsApi.host(props.hostId) : undefined
    const rules = settings?.rules ?? await alertsApi.rules()
    if (settings) emit('host-loaded', settings)
    if (disposed) return
    const rule = rules.find((item) => item.kind === editor.draft.kind)
    if (!rule) throw new Error('missing rule')
    editor.saved = { ...rule }
    editor.draft.version = rule.version
    if (props.hostId) {
      editor.draft.override_version = (rule as HostAlertRule).override_version
      editor.draft.default_rule = (rule as HostAlertRule).default_rule
    }
    editor.conflict = false
    editor.reloaded = true
    editor.error = ''
  } catch (cause) {
    if (disposed) return
    editor.error = formError(cause, tr('alerts.alertRulesSettings.againLoadFailedCurrentInputYiBaoLiu'))
    invalidate(cause)
  } finally {
    editor.loading = false
  }
}

async function save(editor: RuleEditor) {
  if (props.readonly || editor.saving || editor.loading || editor.conflict || !dirty(editor) || !await validateAndFocus(forms.get(editor.draft.kind))) return
  if (editor.saving || disposed) return
  editor.saveConfirmed = false
  editor.saving = true
  editor.error = ''
  const draft = { ...editor.draft }
  try {
    const settings = props.hostId ? await alertsApi.saveHostRule(props.hostId, draft as HostAlertRule) : undefined
    const saved = settings ? settings.rules.find((rule) => rule.kind === draft.kind)! : await alertsApi.saveRule(draft)
    if (settings) emit('host-loaded', settings)
    if (disposed) return
    editor.saved = { ...saved }
    editor.draft = { ...saved }
    editor.reloaded = false
    editor.saveConfirmed = true
  } catch (cause) {
    if (disposed) return
    const response = (cause as { response?: { status?: number } }).response
    editor.conflict = !response || response.status === 409
    editor.error = !response
      ? tr('alerts.alertRulesSettings.saveResultCannotConfirmCurrentInputYiBaoLiu')
      : editor.conflict ? tr('alerts.alertRulesSettings.ruleYiGengGaiCurrentInputYiBaoLiu') : formError(cause)
    invalidate(cause)
  } finally {
    editor.saving = false
  }
}

function applyInheritance(editor: RuleEditor) {
  if (editor.draft.inherited && editor.draft.default_rule) {
    const defaults = editor.draft.default_rule
    for (const key of ['enabled', 'threshold', 'recovery_threshold', 'hold_seconds'] as const) {
      Object.assign(editor.draft, { [key]: defaults[key] })
    }
  }
}

onMounted(load)
onBeforeUnmount(() => {
  disposed = true
  request?.abort()
})
defineExpose({
  busy,
  dirty: computed(() => editors.value.some(dirty)),
  writing: computed(() => editors.value.some(editor => editor.saving)),
})
</script>

<template>
  <section class="alert-rules" :class="{ 'host-alert-rules': Boolean(hostId) }" aria-labelledby="alert-rules-title">
    <component :is="hostId ? 'h2' : 'h3'" id="alert-rules-title">{{ hostId ? tr('alerts.alertRulesSettings.assetRule') : tr('alerts.alertRulesSettings.quanJuRule') }}</component>
    <CollectionState :loading="loading" :error="error" :count="editors.length" @retry="load">
      <SegmentedControl
        v-model="group"
        :aria-label="tr('alerts.alertRulesSettings.alertRuleLeiBie')"
        class="rule-group"
        :options="[
          { value: 'basic', label: tr('alerts.alertRulesSettings.jiChuMonitoring') },
          { value: 'smart', label: tr('alerts.alertRulesSettings.ciPanJianKang') },
        ]"
      />
      <div v-loading="loading">
        <el-form
          v-for="editor in visibleEditors"
          :key="editor.draft.kind"
          :ref="(form: unknown) => setForm(editor.draft.kind, form)"
          :model="editor.draft"
          :rules="validation(editor)"
          :disabled="readonly || editor.saving || editor.loading"
          :aria-label="tr('alerts.alertRulesSettings.rule', { alertKindLabel: alertKindLabel(editor.draft.kind) })"
          label-position="top"
          class="alert-rule"
          @submit.prevent="save(editor)"
        >
          <div class="rule-name">
            <component :is="hostId ? 'h3' : 'h4'" class="rule-title">{{ alertKindLabel(editor.draft.kind) }}</component>
            <SegmentedControl
              v-if="hostId && !readonly"
              v-model="editor.draft.inherited"
              :aria-label="tr('alerts.alertRulesSettings.ruleLaiYuan', { alertKindLabel: alertKindLabel(editor.draft.kind) })"
              size="small"
              class="rule-source"
              @change="applyInheritance(editor)"
              :options="[
                { value: true, label: tr('alerts.alertRulesSettings.jiChengQuanJu') },
                { value: false, label: tr('alerts.alertRulesSettings.ziDingYi') },
              ]"
            />
            <span v-else-if="hostId" class="rule-inherited-state">{{ editor.draft.inherited ? tr('alerts.alertRulesSettings.jiChengQuanJu') : tr('alerts.alertRulesSettings.ziDingYi') }}</span>
            <span v-if="hostId && (editor.draft.inherited || readonly)" class="rule-inherited-state">{{ editor.draft.enabled ? tr('alerts.alertRulesSettings.enabled') : tr('alerts.alertRulesSettings.disabled') }}</span>
            <el-switch v-else v-model="editor.draft.enabled" :active-text="hostId ? tr('alerts.alertRulesSettings.enable') : ''" :aria-label="tr('alerts.alertRulesSettings.enableAlertKindLabel', { alertKindLabel: alertKindLabel(editor.draft.kind) })" />
          </div>
          <dl v-if="hostId && (editor.draft.inherited || readonly)" class="rule-values">
            <div><dt>{{ tr('alerts.alertRulesSettings.chuFa') }}</dt><dd>{{ alertValue(editor.draft.kind, editor.draft.threshold) }}</dd></div>
            <div><dt>{{ tr('alerts.alertRulesSettings.restore') }}</dt><dd>{{ alertRecovery(editor.draft) }}</dd></div>
            <div><dt>{{ tr('alerts.alertRulesSettings.chiXu') }}</dt><dd>{{ tr('alerts.alertRulesSettings.miao', { holdSeconds: editor.draft.hold_seconds }) }}</dd></div>
          </dl>
          <template v-else>
            <el-form-item :label="alertBinary(editor.draft.kind) ? tr('alerts.alertRulesSettings.chuFaTiaoJian') : tr('alerts.alertRulesSettings.chuFaYuZhi', { alertUnit: alertUnit(editor.draft.kind) })" prop="threshold">
              <span v-if="alertBinary(editor.draft.kind)">{{ alertValue(editor.draft.kind, 1) }}</span>
              <el-input-number
                v-else
                v-model="editor.draft.threshold"
                :key="`threshold-${Boolean(editor.draft.inherited)}-${Boolean(readonly)}`"
                :min="smartRuleLimits(editor.draft.kind).min"
                :max="smartRuleLimits(editor.draft.kind).max"
                :controls="false"
                :disabled="Boolean(hostId && editor.draft.inherited)"
                :inputmode="editor.draft.kind === 'agent_data_timeout' ? 'numeric' : 'decimal'"
                :aria-label="tr('alerts.alertRulesSettings.chuFaYuZhiAlertKindLabel', { alertKindLabel: alertKindLabel(editor.draft.kind) })"
              />
            </el-form-item>
            <el-form-item :label="alertBinary(editor.draft.kind) || alertGrowth(editor.draft.kind) ? tr('alerts.alertRulesSettings.restoreTiaoJian') : tr('alerts.alertRulesSettings.restoreYuZhi', { alertUnit: alertUnit(editor.draft.kind) })" prop="recovery_threshold">
              <span v-if="alertBinary(editor.draft.kind) || alertGrowth(editor.draft.kind)">{{ alertRecovery(editor.draft) }}</span>
              <el-input-number
                v-else
                v-model="editor.draft.recovery_threshold"
                :key="`recovery_threshold-${Boolean(editor.draft.inherited)}-${Boolean(readonly)}`"
                :min="editor.draft.kind === 'agent_data_timeout' ? 1 : 0"
                :max="editor.draft.kind === 'smart_health' || editor.draft.kind === 'smart_self_test' || (editor.draft.kind.startsWith('smart_') && !['smart_temperature', 'smart_life', 'smart_spare'].includes(editor.draft.kind)) ? 0 : smartRuleLimits(editor.draft.kind).max"
                :controls="false"
                :disabled="Boolean(hostId && editor.draft.inherited)"
                :inputmode="editor.draft.kind === 'agent_data_timeout' ? 'numeric' : 'decimal'"
                :aria-label="tr('alerts.alertRulesSettings.restoreYuZhiAlertKindLabel', { alertKindLabel: alertKindLabel(editor.draft.kind) })"
              />
            </el-form-item>
            <el-form-item :label="tr('alerts.alertRulesSettings.chiXuTimeMiao')" prop="hold_seconds">
              <el-input-number
                v-model="editor.draft.hold_seconds"
                :key="`hold_seconds-${Boolean(editor.draft.inherited)}-${Boolean(readonly)}`"
                :min="0"
                :max="3600"
                :precision="0"
                :controls="false"
                :disabled="Boolean(hostId && editor.draft.inherited)"
                inputmode="numeric"
                :aria-label="tr('alerts.alertRulesSettings.chiXuTime', { alertKindLabel: alertKindLabel(editor.draft.kind) })"
              />
            </el-form-item>
          </template>
          <el-button
            v-if="!readonly && (!hostId || dirty(editor) || editor.saving || editor.error || editor.saveConfirmed)"
            class="rule-save oc-save-feedback"
            native-type="submit"
            type="primary"
            :loading="editor.saving"
            :aria-busy="editor.saving"
            :disabled="!dirty(editor) || editor.conflict || editor.loading"
          >{{ editor.saveConfirmed && !dirty(editor) ? tr('alerts.alertRulesSettings.saved') : tr('alerts.alertRulesSettings.save') }}</el-button>
          <span class="oc-visually-hidden" role="status">{{ editor.saveConfirmed && !dirty(editor) ? tr('alerts.alertRulesSettings.savedRuleFor', { kind: alertKindLabel(editor.draft.kind) }) : '' }}</span>
          <div v-if="editor.error" class="rule-message rule-error" role="alert">
            <span>{{ editor.error }}</span>
            <el-button v-if="editor.conflict" link type="primary" :loading="editor.loading" @click="reload(editor)">{{ tr('alerts.alertRulesSettings.readSavedRule') }}</el-button>
          </div>
          <p v-if="editor.reloaded && dirty(editor)" class="rule-message" role="status">
            {{ tr('alerts.alertRulesSettings.currentSaveChuFaRestoreChiXuMiao', { description: editor.saved.enabled ? tr('alerts.alertRulesSettings.enabled') : tr('alerts.alertRulesSettings.yiTingYong'), alertValue: alertValue(editor.saved.kind, editor.saved.threshold), alertRecovery: alertRecovery(editor.saved), holdSeconds: editor.saved.hold_seconds }) }}
          </p>
        </el-form>
      </div>
    </CollectionState>
  </section>
</template>

<style scoped>
.host-alert-rules {
  --el-disabled-bg-color: var(--oc-hover);
  --el-disabled-text-color: var(--oc-secondary);
  --el-disabled-border-color: var(--oc-border);
}

.alert-rules {
  max-width: 1080px;
}

#alert-rules-title {
  margin: 0 0 20px;
  font-size: 14px;
  font-weight: 600;
}

.rule-group {
  margin-bottom: 20px;
}

.alert-rule {
  display: grid;
  grid-template-columns: minmax(150px, 1.2fr) repeat(3, minmax(100px, 1fr)) auto;
  align-items: start;
  gap: 16px;
  padding: 20px 0;
  border-bottom: 1px solid var(--oc-border);
}

.alert-rule:first-child {
  padding-top: 0;
}

.rule-source {
  margin-bottom: 8px;
  margin-right: 8px;
}
.rule-inherited-state {
  font-size: 12px;
  color: var(--oc-secondary);
}
.rule-values {
  grid-column: span 3;
  display: flex;
  flex-wrap: wrap;
  gap: 12px 28px;
  margin: 0;
  padding-top: 4px;
}
.rule-values > div {
  display: flex;
  gap: 8px;
}
.rule-values dt {
  color: var(--oc-secondary);
}
.rule-values dd {
  margin: 0;
  color: var(--oc-text);
  font-variant-numeric: tabular-nums;
}
.alert-rule :deep(.el-input.is-disabled .el-input__inner) {
  -webkit-text-fill-color: var(--oc-secondary);
}

.rule-name .rule-title {
  margin: 0 0 9px;
  font-size: 13px;
  font-weight: 500;
}

.alert-rule :deep(.el-form-item) {
  margin-bottom: 0;
}

.alert-rule :deep(.el-input-number) {
  width: 100%;
}

.rule-save {
  margin-top: 30px;
}

.rule-message {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  grid-column: 1 / -1;
  margin: 0;
  color: var(--oc-secondary);
  overflow-wrap: anywhere;
}

.rule-error {
  color: var(--el-color-danger);
}

@media (max-width: 850px) {
  .rule-values {
    grid-column: 1 / -1;
  }
  .alert-rule {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .rule-name {
    grid-column: 1 / -1;
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .rule-name .rule-title {
    margin: 0;
  }

  .rule-save {
    margin-top: 30px;
  }
}

@media (max-width: 600px) {
  .host-alert-rules :deep(.el-button) {
    min-height: 44px;
  }
  .host-alert-rules :deep(.el-input) {
    --el-input-height: 42px;
  }
  .host-alert-rules :deep(.el-input-number),
  .host-alert-rules :deep(.el-input__wrapper) {
    min-height: 42px;
  }
  .host-alert-rules :deep(.el-input__inner) {
    height: 40px;
    line-height: 40px;
  }
  .alert-rule :deep(.el-input),
  .alert-rule :deep(.el-input-number),
  .alert-rule :deep(.el-switch),
  .rule-save {
    min-height: 40px;
  }

  .alert-rule {
    gap: 12px;
    padding: 18px 0;
  }
  .host-alert-rules .rule-name {
    flex-wrap: wrap;
    justify-content: flex-start;
    gap: 8px;
  }
  .host-alert-rules .rule-name .rule-title {
    flex: 1 1 auto;
  }
  .host-alert-rules .rule-source {
    margin: 0;
  }
  .rule-values {
    gap: 8px 18px;
    padding: 0;
  }

  .alert-rule :deep(.el-form-item__label) {
    height: auto;
    line-height: 1.5;
  }

  .alert-rule :deep(.el-form-item__error) {
    position: static;
    line-height: 1.5;
    padding-top: 6px;
  }

  .rule-save {
    align-self: end;
    margin: 0;
  }
}
</style>
