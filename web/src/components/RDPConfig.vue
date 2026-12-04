<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onMounted, reactive, ref } from 'vue'
import type { Host } from '@/apis/types'
import { rdpApi } from '@/apis/rdp'
import { usesGateway, directPath, type GatewayPath } from '@/apis/gateways'
import { formError } from '@/utils/forms'
import { confirmDialog } from '@/utils/dialogs'
import FormDialog from './FormDialog.vue'
import GatewaySelector from './GatewaySelector.vue'

const props = defineProps<{ host: Pick<Host, 'host_id' | 'name' | 'address'>; connectionId?: string }>()
const open = defineModel<boolean>({ required: true })
const emit = defineEmits<{ changed: [] }>()
const form = reactive({ name: '', address: props.host.address || '', port: 3389, username: '', domain: '', certificate_sha256: '', ...directPath() })
const password = ref('')
const saved = ref('')
const hasConfig = ref(false)
const hasPassword = ref(false)
const loading = ref(true)
const ready = ref(false)
const busy = ref(false)
const error = ref('')
const dirty = computed(() => ready.value && (!!password.value || JSON.stringify(form) !== saved.value))
const gateway = computed<GatewayPath>({
  get: () => ({ ssh_connection_id: form.ssh_connection_id, agent_host_id: form.agent_host_id }),
  set: (value) => Object.assign(form, value),
})

onMounted(async () => {
  try {
    if (!props.connectionId) {
      saved.value = JSON.stringify(form)
      ready.value = true
      return
    }
    const result = await rdpApi.config(props.host.host_id, props.connectionId)
    hasConfig.value = result.port > 0
    hasPassword.value = result.has_password
    if (hasConfig.value) {
      for (const key of ['name', 'address', 'username', 'domain', 'certificate_sha256', 'ssh_connection_id', 'agent_host_id'] as const) form[key] = result[key]
      form.port = result.port
    }
    saved.value = JSON.stringify(form)
    ready.value = true
  } catch (cause) {
    error.value = formError(cause)
  } finally {
    loading.value = false
  }
})

async function save(remove = false) {
  if (busy.value || !ready.value) return
  if (remove) {
    if (!(await confirmDialog(tr('workspace.rdpConfig.yiChuHouCurrentRdpSessionJiangDuanKai'), tr('workspace.rdpConfig.yiChuRdpConfig'), { tone: 'danger' }).then(() => true, () => false))) return
  } else if (!form.address.trim() || !form.username.trim() || !Number.isInteger(form.port) || form.port < 1 || form.port > 65535) {
    error.value = tr('workspace.rdpConfig.qingTianXieMuBiaoIpHeZhangHao')
    return
  } else if (!hasPassword.value && !password.value) {
    error.value = tr('workspace.rdpConfig.qingTianXieRdpMiMa')
    return
  }
  busy.value = true
  error.value = ''
  try {
    if (remove && props.connectionId) await rdpApi.remove(props.host.host_id, props.connectionId)
    else await rdpApi.save(props.host.host_id, props.connectionId, { ...form, password: password.value || undefined })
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
  <FormDialog v-model="open" :title="tr('workspace.rdpConfig.rdpZhuoMian', { name: host.name })" width="640px" class="rdp-config-dialog" :busy="busy" :dirty="dirty">
    <el-alert v-if="error" :title="error" type="error" :closable="false" class="oc-form-error" />
    <p v-if="loading" role="status" class="oc-muted">{{ tr('workspace.rdpConfig.ongoingReadConfig') }}</p>
    <el-form v-if="ready" label-position="top" :disabled="busy" @submit.prevent="save()">
      <el-form-item :label="tr('workspace.sshConnectionList.connectionName')" for="rdp-name">
        <el-input id="rdp-name" v-model="form.name" maxlength="128" placeholder="RDP" />
      </el-form-item>
      <div class="rdp-config-row">
        <el-form-item :label="tr('workspace.rdpConfig.muBiaoIp')" for="rdp-address">
          <el-input id="rdp-address" v-model="form.address" autocomplete="off" />
            <span v-if="usesGateway(gateway)" class="oc-help">{{ tr('workspace.rdpConfig.tianXieWangGuanKeFangMuBiaoIp') }}</span>
          </el-form-item>
        <el-form-item :label="tr('workspace.rdpConfig.duanKou')" for="rdp-port">
          <el-input-number id="rdp-port" v-model="form.port" :min="1" :max="65535" :controls="false" />
        </el-form-item>
      </div>
      <GatewaySelector v-model="gateway" />
      <div class="rdp-config-row">
        <el-form-item :label="tr('workspace.rdpConfig.windowsZhangHao')" for="rdp-username">
          <el-input id="rdp-username" v-model="form.username" autocomplete="off" :maxlength="256" />
        </el-form-item>
        <el-form-item :label="tr('workspace.rdpConfig.yuHuoJiSuanJiMingKeXuan')" for="rdp-domain">
          <el-input id="rdp-domain" v-model="form.domain" autocomplete="off" :maxlength="256" />
        </el-form-item>
      </div>
      <el-form-item :label="tr('workspace.rdpConfig.rdpMiMa')" for="rdp-password">
        <el-input id="rdp-password" v-model="password" type="password" autocomplete="new-password" :maxlength="1024" :placeholder="hasPassword ? tr('workspace.rdpConfig.savedLiuKongBaoLiu') : tr('workspace.rdpConfig.inputConnectionMiMa')" />
        <p v-if="hasPassword" class="oc-help">{{ tr('workspace.rdpConfig.editMuBiaoHuoZhangHaoXieMiMa') }}</p>
      </el-form-item>
      <p class="oc-help">{{ tr('workspace.rdpConfig.shouCiConnectionHuiJiLuDuiZhiWen') }}</p>
    </el-form>
    <template #footer="{ close }">
      <el-button v-if="hasConfig" type="danger" plain :disabled="busy" @click="save(true)">{{ tr('workspace.rdpConfig.yiChuConfig') }}</el-button>
      <el-button :disabled="busy" @click="close">{{ tr('workspace.rdpConfig.cancel') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :disabled="!ready" :loading="busy" :aria-busy="busy" @click="save()">{{ tr('workspace.rdpConfig.save') }}</el-button>
    </template>
  </FormDialog>
</template>

<style scoped>
.rdp-config-row {
  display: grid;
  grid-template-columns: minmax(0, 2fr) minmax(0, 1fr);
  gap: 16px;
}
.rdp-config-row .el-input-number {
  width: 100%;
}
@media (max-width: 480px) {
  .rdp-config-row {
    grid-template-columns: minmax(0, 1fr);
    gap: 0;
  }
}
</style>

<style>
@media (max-width: 480px) {
  .rdp-config-dialog .el-input__wrapper,
  .rdp-config-dialog .el-select__wrapper,
  .rdp-config-dialog .el-button {
    min-height: 40px;
  }
}
</style>
