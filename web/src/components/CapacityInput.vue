<script setup lang="ts">
import { tr } from '@/i18n'
import { capacityUnits, type CapacityUnit } from '@/capacity'
import ResourceSelect from './ResourceSelect.vue'

defineProps<{ amount: string; unit: CapacityUnit; label?: string }>()
const emit = defineEmits<{ 'update:amount': [value: string]; 'update:unit': [value: CapacityUnit] }>()
</script>

<template>
  <div class="capacity-input">
    <el-input :model-value="amount" inputmode="decimal" :aria-label="label ?? tr('common.capacityInput.rongLiangEDu')" @update:model-value="emit('update:amount', $event)" />
    <ResourceSelect :model-value="unit" :aria-label="tr('common.capacityInput.eDuDanWei')" @update:model-value="emit('update:unit', $event)">
      <el-option v-for="(_, name) in capacityUnits" :key="name" :value="name" :label="name" />
    </ResourceSelect>
  </div>
</template>

<style scoped>
.capacity-input {
  display: flex;
  gap: 10px;
  width: 100%;
  min-width: 0;
}

.capacity-input > .el-input {
  flex: 1;
  min-width: 0;
}

.capacity-input .oc-resource-select {
  width: 100px;
  flex-shrink: 0;
}
</style>
