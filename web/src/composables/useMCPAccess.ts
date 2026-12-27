import { computed, reactive, ref, watch } from 'vue'
import type { GrantAccess, MCPScope } from '@/apis/mcp'
import { useMCPResources } from '@/composables/useMCPResources'
import { tr } from '@/i18n'
import { availableScopes, consentAccess, scopeTargets } from '@/utils/mcp'

export function useMCPAccess(supported: () => MCPScope[], original?: GrantAccess) {
  const grant = reactive<GrantAccess>({
    scopes: [...(original?.scopes ?? [])],
    all_resources: original?.all_resources ?? false,
    host_ids: [...(original?.host_ids ?? [])],
    database_ids: [...(original?.database_ids ?? [])],
  })
  const choices = computed(() => availableScopes(supported()))
  const originalScopes = original && new Set(original.scopes)
  watch(() => grant.scopes.includes('files.read'), readable => {
    if (!readable) grant.scopes = grant.scopes.filter(scope => scope !== 'files.write')
  }, { flush: 'sync' })

  const targets = computed(() => scopeTargets(grant.scopes))
  const { hosts, databases } = useMCPResources()
  const selectors = computed(() => [
    {
      field: 'host_ids' as const, label: tr('settings.mcp.hosts'), list: hosts, visible: targets.value.hosts,
      required: targets.value.requireHosts,
    },
    {
      field: 'database_ids' as const, label: tr('settings.mcp.databases'), list: databases,
      visible: targets.value.databases, required: true,
    },
  ].filter(item => item.visible))

  // "All" must not silently extend from hosts to databases or vice versa.
  const reselect = ref(false)
  watch(targets, (current, previous) => {
    if (!current.hosts) grant.host_ids = []
    if (!current.databases) grant.database_ids = []
    const added = (current.hosts && !previous.hosts) || (current.databases && !previous.databases)
    if (added || (!current.hosts && !current.databases)) {
      reselect.value = added && grant.all_resources
      grant.all_resources = false
    }
  }, { flush: 'sync' })
  watch(() => grant.all_resources, all => {
    if (all) reselect.value = false
  })
  watch([selectors, () => grant.all_resources], () => {
    if (!grant.all_resources) for (const item of selectors.value) void item.list.load()
  }, { immediate: true })

  const fields = computed(() => selectors.value.map(item => {
    const options = item.list.state.labels
    const unavailable = options ? grant[item.field].filter(id => !options.has(id)) : []
    return { ...item, options, unavailable }
  }))

  const access = computed(() => consentAccess(grant))
  const tooMany = computed(() => access.value.host_ids.length + access.value.database_ids.length > 1000)
  const valid = computed(() => {
    if (!grant.scopes.length || grant.scopes.some(scope => !choices.value.includes(scope))) return false
    if (grant.scopes.includes('files.write') && !grant.scopes.includes('files.read')) return false
    if (grant.all_resources) return true
    if (tooMany.value) return false
    return fields.value.every(item => {
      if (!grant[item.field].length) return !item.required
      return !original || (!!item.options && !item.unavailable.length)
    })
  })

  return reactive({ originalScopes, grant, choices, fields, reselect, tooMany, access, valid })
}
