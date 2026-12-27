import { isAxiosError } from 'axios'
import { computed, onMounted, onScopeDispose, ref, shallowRef, useTemplateRef, watch, type Ref } from 'vue'
import type ActionVerificationDialog from '@/components/ActionVerificationDialog.vue'
import { tr, type MessageKey } from '@/i18n'
import { useSettingsDraft } from '@/settingsDrafts'
import { confirmDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'

interface SSHSettingsActions<Config, Settings> {
  project: (value: Config) => Config
  validate: (value: Config) => MessageKey | undefined
  read: (signal: AbortSignal) => Promise<Settings>
  write: (value: Config, ticket?: string) => Promise<Settings>
  rotate?: (version: string, ticket?: string) => Promise<Settings>
  warning: (input: Config, current: Settings, rotating: boolean) => { message: string; title: string } | undefined
  changed: (current: Settings, previous: Settings) => void
}

// Each key has its own version, draft and challenge, even when its settings tab is hidden.
export function useSSHSettings<Config extends { version: string }, Settings extends Config>(actions: SSHSettingsActions<Config, Settings>) {
  const verification = useTemplateRef<InstanceType<typeof ActionVerificationDialog>>('verification')
  const saved = shallowRef<Settings>()
  const form: Ref<Config | undefined> = ref()
  const config = computed(() => form.value && actions.project(form.value))
  const dirty = computed(() => !!saved.value && JSON.stringify(actions.project(saved.value)) !== JSON.stringify(config.value))
  const invalid = computed(() => config.value && actions.validate(config.value))
  const loading = ref(false)
  const action = ref<'save' | 'rotate'>()
  const busy = computed(() => loading.value || !!action.value)
  const error = ref('')
  const confirmed = ref(false)
  const needsReload = ref(false)
  const controller = new AbortController()
  const { signal } = controller

  useSettingsDraft(() => dirty.value, () => !!action.value)
  watch(form, () => {
    confirmed.value = false
    if (!needsReload.value) error.value = ''
  }, { deep: true, flush: 'sync' })

  function apply(settings: Settings) {
    const previous = saved.value
    saved.value = settings
    form.value = actions.project(settings)
    error.value = ''
    needsReload.value = false
    if (previous) actions.changed(settings, previous)
  }

  async function load() {
    if (busy.value || (dirty.value && !needsReload.value)) return
    loading.value = true
    confirmed.value = false
    try {
      const settings = await actions.read(signal)
      if (!signal.aborted) apply(settings)
    } catch {
      if (!signal.aborted) {
        error.value = tr('common.forms.requestFailed')
        needsReload.value = true
      }
    } finally {
      loading.value = false
    }
  }

  async function update(kind: 'save' | 'rotate') {
    const input = config.value
    if (!saved.value || !input || busy.value || needsReload.value) return
    const rotate = kind === 'rotate' ? actions.rotate : undefined
    if (kind === 'rotate' ? !rotate || dirty.value : (!dirty.value || invalid.value)) return
    action.value = kind
    error.value = ''
    confirmed.value = false
    try {
      const warning = actions.warning(input, saved.value, !!rotate)
      if (warning) {
        try {
          await confirmDialog(warning.message, warning.title, {
            tone: 'danger', type: 'warning',
            confirmButtonText: rotate ? warning.title : tr('settings.iconServiceSettings.save'),
          })
        } catch { return }
      }
      if (signal.aborted) return
      const settings = await verification.value?.run(proof => rotate
        ? rotate(input.version, proof.ticket)
        : actions.write(input, proof.ticket))
      if (!settings || signal.aborted) return
      apply(settings)
      confirmed.value = true
    } catch (cause) {
      const status = isAxiosError(cause) ? cause.response?.status : undefined
      needsReload.value = !status || status >= 500 || status === 409
      if (status === 409) error.value = tr('workspace.terminalSettings.settingsYiGengGaiJiaZaiHuanCurrentInput')
      else error.value = formError(cause, tr(needsReload.value ? 'common.forms.unknownOutcome' : 'common.forms.requestFailed'))
    } finally {
      action.value = undefined
    }
  }

  onMounted(load)
  onScopeDispose(() => controller.abort())

  return { saved, form, dirty, invalid, loading, action, busy, error, confirmed, needsReload, load, update }
}
