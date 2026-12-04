<script setup lang="ts">
import { tr } from '@/i18n'
import { ref } from 'vue'
import FormDialog from './FormDialog.vue'
import SSHConnectionList from './SSHConnectionList.vue'

defineProps<{ modelValue: boolean; hostId: string }>()
const busy = ref(false)
const emit = defineEmits<{ 'update:modelValue': [value: boolean]; changed: [] }>()
</script>

<template>
  <FormDialog
    :model-value="modelValue"
    :title="tr('workspace.sshConnections.sshConnectionManage')"
    width="760px"
    :busy="busy"
    @closed="busy = false"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <SSHConnectionList v-if="modelValue" :host-id="hostId" @changed="emit('changed')" @busy="busy = $event" />
    <template #footer="{ close }">
      <el-button :disabled="busy" @click="close">{{ tr('workspace.sshConnections.close') }}</el-button>
    </template>
  </FormDialog>
</template>
