<script setup lang="ts">
import { tr } from '@/i18n'
import { onMounted, reactive, ref, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { confirmDialog, useAlertDialog } from '@/utils/dialogs'
import { RouterLink } from 'vue-router'
import { sshApi, type SSHConnection, type SSHConnectionInput } from '@/apis/ssh'
import { credentialApi, type Credential } from '@/apis/credentials'
import AppIcon from './AppIcon.vue'
import GatewaySelector from './GatewaySelector.vue'
import { usesGateway, directPath } from '@/apis/gateways'
import ResourceSelect from './ResourceSelect.vue'
import CollectionState from './CollectionState.vue'
import FormDialog from './FormDialog.vue'
import { formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'

const showAlert = useAlertDialog()
const props = defineProps<{ hostId: string; address?: string }>()
const emit = defineEmits<{ changed: []; busy: [value: boolean] }>()
const connections = ref<SSHConnection[]>([])
const credentials = ref<Credential[]>([])
const enabled = ref(false)
const loading = ref(true)
const failed = ref(false)
const saveError = ref('')
const formRef = ref<FormInstance>()
const saving = ref(false)
const editing = ref<string | undefined>()
const showForm = ref(false)
const form = reactive<SSHConnectionInput>({
  gateway: directPath(),
  name: '',
  address: props.address ?? '',
  port: 22,
  credential_id: '',
})

const draft = useDraft(() => form)
const rules: FormRules = {
  name: [requiredText(() => tr('workspace.sshConnectionList.connectionName'))],
  address: [requiredText(() => tr('workspace.sshConnectionList.muBiaoAddress'))],
  credential_id: [{ required: true, get message() { return tr('workspace.sshConnectionList.choosePingTaiPingJu') }, trigger: 'change' }],
  port: [{ type: 'integer', required: true, min: 1, max: 65535, get message() { return tr('workspace.sshConnectionList.enter165535DeDuanKou') }, trigger: 'change' }],
}
watch(() => showForm.value || saving.value, value => emit('busy', value))

onMounted(load)

async function load() {
  loading.value = true
  failed.value = false
  try {
    const [result, keys] = await Promise.all([sshApi.list(props.hostId), credentialApi.list()])
    connections.value = result.connections
    credentials.value = keys.credentials
    enabled.value = result.enabled
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

function edit(connection?: SSHConnection) {
  if (showForm.value || saving.value) return
  editing.value = connection?.id
  Object.assign(form, {
    gateway: connection?.gateway ?? directPath(),
    name: connection?.name ?? '',
    address: connection?.address ?? props.address ?? '',
    port: connection?.port ?? 22,
    credential_id: connection?.credential_id ?? '',
  })
  saveError.value = ''
  draft.capture()
  showForm.value = true
}

async function save() {
  if (saving.value || !(await validateAndFocus(formRef.value)) || saving.value) return
  saveError.value = ''
  saving.value = true
  try {
    if (editing.value) await sshApi.update(props.hostId, editing.value, { ...form })
    else await sshApi.create(props.hostId, { ...form })
    showForm.value = false
    await load()
    emit('changed')
  } catch (error) {
    saveError.value = formError(error)
  } finally {
    saving.value = false
  }
}

async function remove(connection: SSHConnection) {
  if (saving.value) return
  const confirmed = await confirmDialog(
    tr('workspace.sshConnectionList.deleteGaiConnectionDeHuoDongHuiBaoLiu', { name: connection.name }),
    tr('workspace.sshConnectionList.deleteConnection'),
    {
      type: 'warning',
      tone: 'danger',
      confirmButtonText: tr('workspace.sshConnectionList.delete'),
      cancelButtonText: tr('workspace.sshConnectionList.cancel'),
    },
  ).then(
    () => true,
    () => false,
  )
  if (!confirmed) return
  saving.value = true
  try {
    await sshApi.remove(props.hostId, connection.id)
    await load()
    emit('changed')
  } catch (cause) {
    void showAlert(formError(cause, tr('workspace.sshConnectionList.deleteResultWeiConfirmQingAgainListHeShi')), tr('workspace.sshConnectionList.deleteSshConnection', { name: connection.name }))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section v-loading="loading" class="ssh-list">
    <div class="section-heading">
      <div>
        <h3>{{ tr('workspace.sshConnectionList.sshConnection') }}</h3>
      </div>
      <el-button :disabled="!enabled || loading || failed || saving" @click="edit()">
        <AppIcon name="plus" :size="15" />
        {{ tr('workspace.sshConnectionList.tianJiaConnection') }}
      </el-button>
    </div>
    <CollectionState :loading="loading" :error="failed ? tr('workspace.sshConnectionList.sshConnectionHuoPingJuLoadFailed') : ''" :unavailable="!enabled ? tr('workspace.sshConnectionList.sshWeiEnableQingLianXiZhuMiYao') : ''" :count="connections.length" :empty-text="tr('workspace.sshConnectionList.notYetConfigSshConnection')" @retry="load">
      <el-table v-responsive-table :data="connections" :empty-text="tr('workspace.sshConnectionList.notYetConfigSshConnection')" class="connection-table oc-list-surface">
        <el-table-column class-name="oc-mobile-primary" prop="name" :label="tr('workspace.sshConnectionList.connectionName')" min-width="120" show-overflow-tooltip />
        <el-table-column class-name="oc-mobile-full" :label="tr('workspace.sshConnectionList.connectionTarget')" min-width="180" show-overflow-tooltip>
          <template #default="{ row }">
            <span class="mono">{{ row.username }}@{{ row.address }}:{{ row.port }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="tr('workspace.sshConnectionList.renZheng')" width="70">
          <template #default="{ row }">
            {{ row.auth_type === 'ssh_password' ? tr('workspace.sshConnectionList.password') : tr('workspace.sshConnectionList.siYao') }}
          </template>
        </el-table-column>
        <el-table-column :label="tr('workspace.sshConnectionList.actions')" width="130" fixed="right" class-name="oc-actions">
          <template #default="{ row }">
            <el-button link type="primary" :disabled="saving" @click="edit(row)">{{ tr('workspace.sshConnectionList.edit') }}</el-button>
            <el-button link type="danger" :disabled="saving" @click="remove(row)">{{ tr('workspace.sshConnectionList.delete') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
    </CollectionState>
    <Teleport to="body">
      <FormDialog
        v-model="showForm"
        :title="editing ? tr('workspace.sshConnectionList.editConnection') : tr('workspace.sshConnectionList.xinJianConnection')"
        width="640px"
        :busy="saving"
        :dirty="draft.dirty.value"
      >
        <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
        <el-form ref="formRef" class="ssh-connection-fields" :model="form" :rules="rules" label-position="top" :disabled="saving">
          <div class="oc-form-grid">
            <el-form-item :label="tr('workspace.sshConnectionList.connectionName')" prop="name">
              <el-input v-model="form.name" maxlength="128" :placeholder="tr('workspace.sshConnectionList.liRuRootManageConnection')" />
            </el-form-item>
            <el-form-item :label="tr('workspace.sshConnectionList.signInPingJu')" prop="credential_id">
              <ResourceSelect v-model="form.credential_id" filterable :placeholder="tr('workspace.sshConnectionList.choosePingTaiPingJu2')">
                <el-option
                  v-for="item in credentials"
                  :key="item.id"
                  :value="item.id"
                  :label="`${item.name} · ${item.username} · ${item.kind === 'ssh_password' ? tr('workspace.sshConnectionList.password') : tr('workspace.sshConnectionList.siYao')}`"
                />
              </ResourceSelect>
              <RouterLink
                v-if="!credentials.length"
                to="/credentials"
                target="_blank"
                class="oc-text-link"
              >
                {{ tr('workspace.sshConnectionList.xianChuangJianPingTaiPingJu') }}
              </RouterLink>
            </el-form-item>
            <GatewaySelector v-model="form.gateway" :excludeSSH="editing" />
            <el-form-item :label="tr('workspace.sshConnectionList.muBiaoAddress')" prop="address">
              <el-input v-model="form.address" maxlength="253" />
              <span v-if="usesGateway(form.gateway)" class="oc-help">{{ tr('workspace.sshConnectionList.tianXieWangGuanKeFangMuBiaoIp') }}</span>
            </el-form-item>
            <el-form-item :label="tr('workspace.sshConnectionList.duanKou')" prop="port">
              <el-input-number v-model="form.port" :min="1" :max="65535" :controls="false" />
            </el-form-item>
          </div>
          <p class="oc-help">{{ editing ? tr('workspace.sshConnectionList.saveJiangDuanKaiShiYongConnectionDeTerminal') : tr('workspace.sshConnectionList.shouCiConnectionHuiJiLuQiShenFen') }}</p>
        </el-form>
        <template #footer="{ close }">
          <el-button :disabled="saving" @click="close">{{ tr('workspace.sshConnectionList.cancel') }}</el-button>
          <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" @click="save">{{ tr('workspace.sshConnectionList.saveConnection') }}</el-button>
        </template>
      </FormDialog>
    </Teleport>
  </section>
</template>

<style scoped>
:deep(.oc-collection-state) {
  min-height: 120px;
}

.section-heading {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin: 8px 0 18px;
}

h3 {
  margin: 0 0 6px;
  font-size: 14px;
  font-weight: 600;
}

.ssh-connection-fields :deep(.oc-resource-select .el-select__wrapper:not(.is-disabled)) {
  background: var(--el-fill-color-blank);
}

.ssh-connection-fields :deep(.el-form-item:not(.is-error) .oc-resource-select .el-select__wrapper:not(.is-disabled, .is-focused)) {
  box-shadow: 0 0 0 1px var(--el-border-color) inset;
}

@media (max-width: 600px) {
  .section-heading {
    align-items: center;
    flex-wrap: wrap;
    gap: 12px;
  }
}
</style>
