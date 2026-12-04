<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, ref } from 'vue'
import { assetApi } from '@/apis/assets'
import type { Host } from '@/apis/types'
import FormDialog from './FormDialog.vue'
import { formError } from '@/utils/forms'
import { confirmDialog } from '@/utils/dialogs'
import { directPath, usesGateway } from '@/apis/gateways'
import GatewaySelector from './GatewaySelector.vue'

const props = defineProps<{ host: Pick<Host, 'host_id' | 'name' | 'address'>; connectionId?: string }>()
const open = defineModel<boolean>({ required: true })
const emit = defineEmits<{ changed: [] }>()
const savedPort = ref(0)
const name = ref('')
const hasPassword = ref(false)
const password = ref('')
const clearPassword = ref(false)
const address = ref(props.host.address || '')
const port = ref<number | undefined>(5901)
const gateway = ref(directPath())
const savedTarget = ref('')
const savedName = ref('')
const targetKey = computed(() => JSON.stringify([address.value.trim(), port.value, gateway.value.ssh_connection_id, gateway.value.agent_host_id]))
const targetChanged = computed(() => savedTarget.value !== targetKey.value)
const loading = ref(true)
const busy = ref(false)
const ready = ref(false)
const error = ref('')

onMounted(async () => {
  try {
    if (!props.connectionId) {
      savedTarget.value = targetKey.value
      ready.value = true
      return
    }
    const settings = await assetApi.vnc(props.host.host_id, props.connectionId)
    name.value = savedName.value = settings.name
    savedPort.value = settings.port
    hasPassword.value = settings.has_password
    if (savedPort.value) {
      address.value = settings.address
      port.value = settings.port
      gateway.value = { ssh_connection_id: settings.ssh_connection_id, agent_host_id: settings.agent_host_id }
    }
    savedTarget.value = targetKey.value
    ready.value = true
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    loading.value = false
  }
})

async function save(remove = false) {
  if (busy.value || !ready.value) return
  const value = port.value
  if (!remove && !address.value.trim()) {
    error.value = tr('workspace.vncConfig.enterTargetIP')
    return
  }
  if (!remove && (value === undefined || !Number.isInteger(value) || value < 1 || value > 65535)) {
    error.value = tr('workspace.vncConfig.enter165535ZhiJianDeDuanKou')
    return
  }
  if (remove && !(await confirmDialog(tr('workspace.vncConfig.yiChuHouCurrentVncSessionJiangDuanKai'), tr('workspace.vncConfig.yiChuVncConfig'), { tone: 'danger' })
    .then(() => true, () => false))) return

  busy.value = true
  error.value = ''
  try {
    if (remove && props.connectionId) await assetApi.removeVnc(props.host.host_id, props.connectionId)
    else {
      await assetApi.saveVnc(props.host.host_id, props.connectionId, {
        name: name.value.trim(),
        address: address.value.trim(),
        port: value!,
        ...gateway.value,
        password: clearPassword.value ? '' : password.value || undefined,
      })
    }
    password.value = ''
    emit('changed')
    open.value = false
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <FormDialog
    v-model="open"
    :title="tr('workspace.vncConfig.vncZhuoMian', { name: host.name })"
    width="520px"
    :busy="busy"
    :dirty="ready && (name !== savedName || targetChanged || !!password || clearPassword)"
  >
    <el-alert v-if="error" :title="error" type="error" :closable="false" class="oc-form-error" />
    <p v-if="loading" role="status" class="oc-muted">{{ tr('workspace.vncConfig.ongoingReadConfig') }}</p>
    <el-form v-if="ready" label-position="top" :disabled="busy" @submit.prevent="save()">
      <el-form-item :label="tr('workspace.sshConnectionList.connectionName')" for="vnc-name">
        <el-input id="vnc-name" v-model="name" maxlength="128" placeholder="VNC" />
      </el-form-item>
      <div class="oc-form-grid vnc-endpoint">
        <el-form-item :label="tr('workspace.rdpConfig.muBiaoIp')" for="vnc-address">
          <el-input id="vnc-address" v-model="address" autocomplete="off" />
          <span v-if="usesGateway(gateway)" class="oc-help">{{ tr('workspace.rdpConfig.tianXieWangGuanKeFangMuBiaoIp') }}</span>
        </el-form-item>
        <el-form-item :label="tr('workspace.rdpConfig.duanKou')" for="vnc-port">
          <el-input-number id="vnc-port" v-model="port" :min="1" :max="65535" :controls="false" />
        </el-form-item>
      </div>
      <GatewaySelector v-model="gateway" />
      <el-form-item :label="tr('workspace.vncConfig.vncMiMaKeXuan')" for="vnc-saved-password">
        <el-input
          id="vnc-saved-password"
          v-model="password"
          type="password"
          autocomplete="new-password"
          :maxlength="8"
          :disabled="clearPassword"
          :placeholder="hasPassword ? tr('workspace.vncConfig.savedLiuKongBaoLiu') : tr('workspace.vncConfig.liuKongZeConnectionShiShouDongInput')"
        />
        <el-checkbox v-if="hasPassword" v-model="clearPassword" :disabled="!!password">
          {{ tr('workspace.vncConfig.qingChuSavedDeMiMa') }}
        </el-checkbox>
        <p v-if="hasPassword && targetChanged && !password" class="oc-help">{{ tr('workspace.vncConfig.targetChangeClearsPassword') }}</p>
      </el-form-item>
    </el-form>
    <template #footer="{ close }">
      <el-button v-if="savedPort" type="danger" plain :disabled="busy" @click="save(true)">{{ tr('workspace.vncConfig.yiChuConfig') }}</el-button>
      <el-button :disabled="busy" @click="close">{{ tr('workspace.vncConfig.cancel') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :disabled="!ready" :loading="busy" :aria-busy="busy" @click="save()">{{ tr('workspace.vncConfig.save') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.vnc-endpoint .el-input-number {
  width: 100%;
}

@media (min-width: 601px) {
  .vnc-endpoint {
    grid-template-columns: minmax(0, 2fr) minmax(0, 1fr);
  }
}
</style>
