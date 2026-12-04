<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { tr } from '@/i18n'
import { desktopApi, type DesktopConnection, type DesktopProtocol } from '@/apis/desktops'
import type { Host } from '@/apis/types'
import { formError } from '@/utils/forms'
import AppIcon from './AppIcon.vue'
import CollectionState from './CollectionState.vue'
import RDPConfig from './RDPConfig.vue'
import VNCConfig from './VNCConfig.vue'

const props = defineProps<{ protocol: DesktopProtocol; host: Pick<Host, 'host_id' | 'name' | 'address'> }>()
const emit = defineEmits<{ changed: []; busy: [value: boolean] }>()
const connections = ref<DesktopConnection[]>([])
const loading = ref(true)
const error = ref('')
const open = ref(false)
const connectionId = ref<string>()

async function load() {
  loading.value = true
  error.value = ''
  try {
    connections.value = (await desktopApi.list(props.host.host_id)).filter(item => item.protocol === props.protocol)
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    loading.value = false
  }
}

function edit(item?: DesktopConnection) {
  connectionId.value = item?.id
  open.value = true
  emit('busy', true)
}

function changed() {
  emit('changed')
  void load()
}

function close(value: boolean) {
  open.value = value
  emit('busy', value)
}

onMounted(load)
</script>

<template>
  <div class="desktop-toolbar">
    <el-button :disabled="loading || !!error" @click="edit()">
      <AppIcon name="plus" :size="15" />
      {{ tr('workspace.sshConnectionList.tianJiaConnection') }}
    </el-button>
  </div>
  <CollectionState :loading="loading" :error="error" :count="connections.length" :empty-text="tr('assets.assetEditor.noDesktopConnections')" @retry="load">
    <el-table v-responsive-table class="oc-list-surface" :data="connections" row-key="id">
      <el-table-column prop="name" :label="tr('workspace.sshConnectionList.connectionName')" class-name="oc-mobile-primary" min-width="130" />
      <el-table-column :label="tr('workspace.sshConnectionList.connectionTarget')" class-name="oc-mobile-full" min-width="180">
        <template #default="{ row }">
          {{ row.username ? row.username + '@' : '' }}{{ row.address.includes(':') ? '[' + row.address + ']' : row.address }}:{{ row.port }}
        </template>
      </el-table-column>
      <el-table-column :label="tr('workspace.sshConnectionList.actions')" class-name="oc-actions" width="90">
        <template #default="{ row }">
          <el-button link type="primary" @click="edit(row)">{{ tr('workspace.sshConnectionList.edit') }}</el-button>
        </template>
      </el-table-column>
    </el-table>
  </CollectionState>
  <Teleport to="body">
    <RDPConfig v-if="open && protocol === 'rdp'" :model-value="open" :host="host" :connection-id="connectionId" @update:model-value="close" @changed="changed" />
    <VNCConfig v-if="open && protocol === 'vnc'" :model-value="open" :host="host" :connection-id="connectionId" @update:model-value="close" @changed="changed" />
  </Teleport>
</template>

<style scoped>
.desktop-toolbar {
  display: flex;
  justify-content: flex-end;
  margin: 8px 0 16px;
}
</style>
