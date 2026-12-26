<script setup lang="ts">
import { tr } from '@/i18n'
import { useReveal } from '@/directives/reveal'
import { computed, reactive, ref, watch } from 'vue'
import type { FormInstance } from 'element-plus'
import { assetApi, groupTree, type AssetGroup, type AssetInput } from '@/apis/assets'
import type { Host } from '@/apis/types'
import SSHConnectionList from './SSHConnectionList.vue'
import AgentEnrollment from './AgentEnrollment.vue'
import HostIconPicker from './HostIconPicker.vue'
import DesktopConnectionList from './DesktopConnectionList.vue'
import { canDiscard, formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'

const props = defineProps<{ modelValue: boolean; host?: Host; groups: AssetGroup[] }>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean]; changed: [] }>()
const savedHost = ref<Pick<Host, 'host_id' | 'name' | 'address'>>()
const id = computed(() => savedHost.value?.host_id)
const tab = ref('basic')
const { vReveal, fadeOut, cancelFade } = useReveal()
const saving = ref(false)
const form = reactive<AssetInput & { icon_key: string }>({ icon_key: '', name: '', address: '', description: '', group_id: null, allow_personal_space_mount: false, smart_enabled: false })
const formRef = ref<FormInstance>()
const saveError = ref('')
const sshBusy = ref(false)
const draft = useDraft(() => form)
const tree = computed(() => groupTree(props.groups))

watch(
  () => props.modelValue,
  (open) => {
    cancelFade()
    if (!open) return
    savedHost.value = props.host
    tab.value = 'basic'
    saveError.value = ''
    sshBusy.value = false
    Object.assign(form, {
      name: props.host?.name ?? '',
      icon_key: props.host?.icon_key ?? '',
      address: props.host?.address ?? '',
      description: props.host?.description ?? '',
      group_id: props.host?.group_id ?? null,
      allow_personal_space_mount: props.host?.allow_personal_space_mount ?? false,
      smart_enabled: props.host?.smart_enabled ?? false,
    })
    draft.capture()
  },
)

async function save() {
  if (saving.value || !(await validateAndFocus(formRef.value)) || saving.value) return
  saveError.value = ''
  saving.value = true
  try {
    const created = !id.value
    const result = await assetApi.save(id.value, { ...form })
    savedHost.value = { host_id: result.host_id, name: form.name, address: form.address }
    draft.capture()
    emit('changed')
    if (created) tab.value = 'ssh'
  } catch (error) {
    saveError.value = formError(error)
  } finally {
    saving.value = false
  }
}
async function close() {
  if (await canDiscard(draft.dirty.value, saving.value || sshBusy.value)) {
    emit('update:modelValue', false)
  }
}

async function changeTab(next: string | number) {
  if (next === tab.value) return true
  if (saving.value || sshBusy.value || !await fadeOut()) return false
  if (props.modelValue && !saving.value && !sshBusy.value) return true
  cancelFade()
  return false
}
</script>

<template>
  <el-drawer
    :model-value="modelValue"
    :title="id ? tr('assets.assetEditor.editAsset', { name: form.name }) : tr('assets.assetEditor.xinJianAsset')"
    size="min(760px, 100vw)"
    class="oc-asset-drawer"
    destroy-on-close
    :close-on-click-modal="false"
    :before-close="close"
    :close-on-press-escape="!saving && !sshBusy"
    :show-close="!saving && !sshBusy"
  >
    <el-tabs v-model="tab" class="editor-tabs" :before-leave="changeTab" @tab-click="cancelFade()">
      <el-tab-pane v-reveal:content.change="{ key: tab, ready: tab === 'basic' }" :label="tr('assets.assetEditor.jiBenInformation')" name="basic">
        <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
        <el-form ref="formRef" :model="form" :rules="{ name: [requiredText(() => tr('assets.assetEditor.assetName'))] }" label-position="top" :disabled="saving">
          <el-form-item :label="tr('assets.assetEditor.assetName')" prop="name">
            <div class="asset-name-field">
              <HostIconPicker v-model="form.icon_key" :disabled="saving" />
              <el-input v-model="form.name" maxlength="128" :placeholder="tr('assets.assetEditor.liRuShengChanYingYongFuWuQi')" />
            </div>
          </el-form-item>
          <div class="oc-form-grid">
            <el-form-item :label="tr('assets.assetEditor.hostAddress')">
              <el-input
                v-model="form.address"
                maxlength="253"
                :placeholder="tr('assets.assetEditor.ipHuoHostMingKeZaiDuZhiDing')"
              />
            </el-form-item>
            <el-form-item :label="tr('assets.assetEditor.suoShuFenZu')">
              <el-tree-select
                v-model="form.group_id"
                class="oc-resource-select"
                popper-class="oc-resource-options oc-tree-options"
                :data="tree"
                node-key="id"
                :props="{ label: 'name', value: 'id' }"
                check-strictly
                clearable
                :placeholder="tr('assets.assetEditor.ungrouped')"
              />
            </el-form-item>
          </div>
          <el-form-item :label="tr('assets.assetEditor.beiZhu')">
            <el-input
              v-model="form.description"
              type="textarea"
              :rows="4"
              maxlength="2000"
              show-word-limit
              :placeholder="tr('assets.assetEditor.jiLuYongTuFuZeTaShuoMing')"
            />
          </el-form-item>
          <el-form-item :label="tr('assets.assetEditor.ciPanJianKangCaiJi')">
            <div class="mount-setting">
              <el-switch v-model="form.smart_enabled" :aria-label="tr('assets.assetEditor.caiJiCiPanJianKang')" />
              <p>{{ tr('assets.assetEditor.guanBiJiangTingZhiCaiYuanShiOutput') }}</p>
            </div>
          </el-form-item>
          <el-form-item v-if="props.host?.agent_os !== 'windows'" :label="tr('assets.assetEditor.allowAgentPersonalSpaceMount')">
            <el-switch v-model="form.allow_personal_space_mount" :aria-label="tr('assets.assetEditor.allowAgentPersonalSpaceMount')" />
          </el-form-item>

        </el-form>
      </el-tab-pane>
      <el-tab-pane v-reveal:content.change="{ key: tab, ready: tab === 'ssh' }" label="SSH" name="ssh" :disabled="!id">
        <SSHConnectionList
          v-if="id && tab === 'ssh'"
          :key="id"
          :host-id="id"
          :address="form.address"
          @changed="emit('changed')"
          @busy="sshBusy = $event"
        />
      </el-tab-pane>
      <el-tab-pane v-reveal:content.change="{ key: tab, ready: tab === 'rdp' }" label="RDP" name="rdp" :disabled="!id">
        <DesktopConnectionList v-if="savedHost && tab === 'rdp'" :host="savedHost" protocol="rdp" @busy="sshBusy = $event" @changed="emit('changed')" />
      </el-tab-pane>
      <el-tab-pane v-reveal:content.change="{ key: tab, ready: tab === 'vnc' }" label="VNC" name="vnc" :disabled="!id">
        <DesktopConnectionList v-if="savedHost && tab === 'vnc'" :host="savedHost" protocol="vnc" @busy="sshBusy = $event" @changed="emit('changed')" />
      </el-tab-pane>
      <el-tab-pane v-reveal:content.change="{ key: tab, ready: tab === 'agent' }" label="Agent" name="agent" :disabled="!id">
        <AgentEnrollment
          v-if="id && tab === 'agent'"
          :key="id"
          :host-id="id"
          :host-name="host?.name ?? form.name"
          @busy="sshBusy = $event"
          @changed="emit('changed')"
        />
      </el-tab-pane>
    </el-tabs>
    <template #footer>
      <span v-if="draft.dirty.value && tab !== 'basic'" class="oc-help">{{ tr('assets.assetEditor.jiBenInformationNotYetSave') }}</span>
      <el-button :disabled="saving || sshBusy" @click="close">{{ tr('assets.assetEditor.close') }}</el-button>
      <el-button class="oc-stable-loading" v-if="tab === 'basic'" type="primary" :disabled="!!id && !draft.dirty.value" :loading="saving" :aria-busy="saving" @click="save">
        {{ id ? tr('assets.assetEditor.saveJiBenInformation') : tr('assets.assetEditor.chuangJianBingConfigConnection') }}
      </el-button>
    </template>
  </el-drawer>
</template>

<style scoped>
.editor-tabs {
  padding: 0 8px;
}

.asset-name-field {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
}

.mount-setting {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  column-gap: 10px;
}

h3 {
  margin: 0 0 6px;
  color: var(--oc-text);
  font-size: 15px;
}

p {
  margin: 0;
  color: var(--oc-muted);
  font-size: 12px;
}

@media (max-width: 600px) {
  .editor-tabs {
    padding: 0;
  }

  .editor-tabs :deep(.el-tabs__item) {
    padding: 0 16px;
  }
}

</style>
