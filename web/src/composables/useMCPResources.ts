import { onScopeDispose, reactive, shallowRef } from 'vue'
import { databaseApi } from '@/apis/databases'
import { hostApi } from '@/apis/hosts'

// Resolve names only when a user opens a restricted grant or chooses resources.
// Deleted resources and resources no longer visible to this user keep their ID.
function resourceList(list: () => Promise<Map<string, string>>) {
  const labels = shallowRef<Map<string, string>>()
  const state = reactive({ loading: false, failed: false, labels })
  async function load() {
    if (state.loading || labels.value) return
    state.failed = false
    state.loading = true
    try {
      labels.value = await list()
    } catch {
      state.failed = true
    } finally {
      state.loading = false
    }
  }
  return { state, load }
}

export function useMCPResources() {
  const controller = new AbortController()
  onScopeDispose(() => controller.abort())
  const hosts = resourceList(async () => new Map((await hostApi.list(controller.signal))
    .map(host => [host.host_id, [host.name, host.address].filter(Boolean).join(' · ')])))
  const databases = resourceList(async () => new Map((await databaseApi.list())
    .map(db => [db.id, `${db.name} · ${db.address}:${db.port}/${db.database}`])))
  return { hosts, databases }
}
