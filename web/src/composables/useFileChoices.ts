import { onMounted, onUnmounted, ref } from 'vue'
import { filesApi, type FileTarget } from '@/apis/files'
import { hostApi } from '@/apis/hosts'
import { sshApi } from '@/apis/ssh'

export interface AssetFileChoice {
  id: string
  label: string
  target: FileTarget
}

// One manager owns one detection run. Share only its in-flight results between
// the panes, without retaining authorization or reachability across managers.
export function useFileChoices() {
  const choices = ref<AssetFileChoice[]>([])
  const loading = ref(false)
  const loadError = ref(false)
  let detection: AbortController | undefined

  async function refresh() {
    detection?.abort()
    const controller = new AbortController()
    detection = controller
    loading.value = true
    loadError.value = false
    const { signal } = controller
    choices.value = []

    async function probe(choice: AssetFileChoice) {
      try {
        await filesApi.probe(choice.target, signal)
        if (signal.aborted) return
        choices.value = [...choices.value, choice].sort((a, b) => a.label.localeCompare(b.label))
      } catch {
        // An unreachable or unauthorized connection is excluded from the picker.
      }
    }

    try {
      const hosts = (await hostApi.list(signal)).filter((host) =>
        (host.agent_id && host.online && host.can_agent_terminal) ||
        (host.can_ssh_terminal && host.ssh_count > 0))
      let index = 0
      async function worker() {
        while (!signal.aborted && index < hosts.length) {
          const host = hosts[index++]!
          if (host.agent_id && host.online && host.can_agent_terminal) {
            await probe({
              id: `agent:${host.agent_id}`,
              label: `${host.name} · Agent`,
              target: { hostId: host.host_id, agentId: host.agent_id },
            })
          }
          if (signal.aborted || !host.can_ssh_terminal || !host.ssh_count) continue
          try {
            const { connections } = await sshApi.list(host.host_id, signal)
            for (const connection of connections) {
              if (signal.aborted) break
              await probe({
                id: `ssh:${connection.id}`,
                label: `${host.name} · SSH · ${connection.name}`,
                target: { hostId: host.host_id, connectionId: connection.id },
              })
            }
          } catch {
            // Other assets can still be probed when a connection list fails.
          }
        }
      }
      await Promise.all(Array.from({ length: Math.min(4, hosts.length) }, worker))
      if (signal.aborted) return
    } catch {
      if (!signal.aborted) loadError.value = true
    } finally {
      if (!signal.aborted) loading.value = false
    }
  }

  onMounted(refresh)
  onUnmounted(() => detection?.abort())
  return { choices, loading, loadError, refresh }
}

export type FileChoices = ReturnType<typeof useFileChoices>
