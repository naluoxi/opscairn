<script setup lang="ts">
import { computed } from 'vue'
import SegmentedControl from '@/components/SegmentedControl.vue'
import { type DatabaseAccess, type DatabaseEngine, databaseAccessLabel } from '@/apis/databases'

const access = defineModel<DatabaseAccess>({ required: true })
const props = defineProps<{ engine: DatabaseEngine; disabled?: boolean }>()
const options = computed(() => {
  const levels: DatabaseAccess[] = props.engine === 'oracle' ? ['none', 'read_write'] : ['none', 'read_only', 'read_write']
  return levels.map((value) => ({ value, label: databaseAccessLabel(value) }))
})
</script>

<template>
  <SegmentedControl
    v-model="access"
    class="database-grant-options"
    :class="{ 'is-oracle': engine === 'oracle' }"
    size="small"
    :disabled="disabled"
    :options="options"
  />
</template>

<style scoped>
@media (max-width: 1024px) {
  .database-grant-options {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    width: 100%;
  }

  .database-grant-options.is-oracle {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
