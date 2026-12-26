import { useTemplateRef, watch } from 'vue'
import type { TableInstance } from 'element-plus'

export function useListTable(name: string) {
  const table = useTemplateRef<TableInstance>(name)
  // Element Plus registers columns after mount but defers their layout to a frame.
  // Measure once they exist so the first paint already has the final widths.
  watch(() => table.value?.columns?.length, count => {
    if (count) table.value?.doLayout()
  }, { flush: 'post' })
}
