import { computed, shallowRef } from 'vue'

export function useDirectoryHistory() {
  const state = shallowRef<{ paths: string[]; index: number }>({ paths: [], index: -1 })
  const previous = computed(() => state.value.index > 0
    ? { path: state.value.paths[state.value.index - 1]!, index: state.value.index - 1 } : undefined)
  const next = computed(() => state.value.index + 1 < state.value.paths.length
    ? { path: state.value.paths[state.value.index + 1]!, index: state.value.index + 1 } : undefined)

  // Call only after the current directory request succeeds. Refreshing the same
  // directory neither duplicates entries nor discards an available forward path.
  function commit(path: string, index?: number) {
    if (index !== undefined) {
      if (index < 0 || index >= state.value.paths.length) return
      const paths = [...state.value.paths]
      paths[index] = path
      state.value = { paths, index }
    } else if (state.value.paths[state.value.index] !== path) {
      const paths = [...state.value.paths.slice(0, state.value.index + 1), path]
      state.value = { paths, index: paths.length - 1 }
    }
  }
  function reset() {
    state.value = { paths: [], index: -1 }
  }
  return { previous, next, commit, reset }
}
