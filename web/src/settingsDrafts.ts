import { inject, onScopeDispose, provide, type InjectionKey } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { canDiscard } from '@/utils/forms'

interface SettingsDraft {
  dirty: () => boolean
  busy: () => boolean
}

const settingsDrafts: InjectionKey<Set<SettingsDraft>> = Symbol('settingsDrafts')

export function useSettingsLeaveGuard() {
  const drafts = new Set<SettingsDraft>()
  provide(settingsDrafts, drafts)
  onBeforeRouteLeave(to => {
    if (to.meta.settings) return true
    const entries = [...drafts]
    return canDiscard(entries.some(draft => draft.dirty()), entries.some(draft => draft.busy()))
  })
}

export function useSettingsDraft(dirty: () => boolean, busy: () => boolean) {
  const drafts = inject(settingsDrafts)
  if (!drafts) throw new Error('Settings form must be mounted in the settings page')
  const draft = { dirty, busy }
  drafts.add(draft)
  onScopeDispose(() => drafts.delete(draft))
}
