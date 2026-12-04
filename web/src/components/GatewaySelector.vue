<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, ref } from 'vue'
import ResourceSelect from './ResourceSelect.vue'
import { directPath, gatewayApi, type GatewayChoice, type GatewayPath } from '@/apis/gateways'

const props = defineProps<{ modelValue?: GatewayPath; excludeSSH?: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: GatewayPath] }>()
const choices = ref<GatewayChoice[]>([])
const loading = ref(false)
const failed = ref(false)
const available = computed(() => choices.value.filter((item) => item.ssh_connection_id !== props.excludeSSH))
const selected = computed({
  get: () => {
    if (props.modelValue?.ssh_connection_id && props.modelValue.ssh_connection_id !== '0') {
      return `ssh:${props.modelValue.ssh_connection_id}`
    }
    if (props.modelValue?.agent_host_id && props.modelValue.agent_host_id !== '0') {
      return `agent:${props.modelValue.agent_host_id}`
    }
    return 'direct'
  },
  set: (value: string) => {
    const path = directPath()
    const [kind, id] = value.split(':')
    if (kind === 'ssh' && id) path.ssh_connection_id = id
    if (kind === 'agent' && id) path.agent_host_id = id
    emit('update:modelValue', path)
  },
})

function key(item: GatewayChoice) {
  return item.ssh_connection_id !== '0'
    ? `ssh:${item.ssh_connection_id}`
    : `agent:${item.agent_host_id}`
}

async function load() {
  failed.value = false
  loading.value = true
  try {
    choices.value = await gatewayApi.list()
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}
onMounted(load)
</script>

<template>
  <el-form-item :label="tr('common.gatewaySelector.fangWenLuJing')">
    <ResourceSelect v-model="selected" :loading="loading" filterable>
      <el-option value="direct" :label="tr('common.gatewaySelector.zhiLian')" />
      <el-option
        v-for="item in available"
        :key="key(item)"
        :value="key(item)"
        :label="tr('common.gatewaySelector.wangGuan', { description: item.ssh_connection_id !== '0' ? 'SSH' : 'Agent', name: item.name, description2: item.available ? '' : tr('common.gatewaySelector.liXianHuoXuYaoUpdateAgent') })"
      />
    </ResourceSelect>
    <div v-if="failed" class="oc-state-error" role="alert">
      {{ tr('common.gatewaySelector.wangGuanListLoadFailed') }}
      <el-button link type="primary" @click="load">{{ tr('common.gatewaySelector.retry') }}</el-button>
    </div>
  </el-form-item>
</template>
