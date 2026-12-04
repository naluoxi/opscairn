<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { locale, tr } from '@/i18n'
import { computed, onMounted, reactive, ref } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { confirmDialog, useAlertDialog } from '@/utils/dialogs'
import { credentialApi, type Credential, type CredentialInput } from '@/apis/credentials'
import AppIcon from '@/components/AppIcon.vue'
import FormDialog from '@/components/FormDialog.vue'
import CollectionState from '@/components/CollectionState.vue'
import { formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'

const showAlert = useAlertDialog()
const items = ref<Credential[]>([])
const loading = ref(true)
const enabled = ref(false)
const failed = ref(false)
const search = ref('')
const opened = ref(false)
const renaming = ref<Credential>()
const renameValue = ref('')
const renameError = ref('')
const saving = ref(false)
const form = reactive<CredentialInput>(empty())
const formRef = ref<FormInstance>()
const saveError = ref('')
const draft = useDraft(() => form)
const rules: FormRules = {
  name: [requiredText(() => tr('credentials.credentialsView.credentialName'))],
  username: [requiredText(() => tr('credentials.credentialsView.signInZhangHao'))],
  password: [{ required: true, get message() { return tr('credentials.credentialsView.enterSignInMiMa') }, trigger: 'blur' }],
  private_key: [requiredText(() => tr('credentials.credentialsView.siYaoContent'))],
}
const filtered = computed(() =>
  items.value.filter((item) =>
    `${item.name} ${item.username}`.toLowerCase().includes(search.value.toLowerCase()),
  ),
)

function empty(): CredentialInput {
  return {
    name: '',
    username: 'root',
    kind: 'ssh_private_key',
    password: '',
    private_key: '',
    passphrase: '',
  }
}

onMounted(refresh)
async function refresh() {
  loading.value = true
  failed.value = false
  try {
    const result = await credentialApi.list()
    items.value = result.credentials
    enabled.value = result.enabled
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

function create() {
  Object.assign(form, empty())
  saveError.value = ''
  draft.capture()
  opened.value = true
}

function clearSecrets() {
  form.password = ''
  form.private_key = ''
  form.passphrase = ''
}

async function save() {
  if (saving.value || !(await validateAndFocus(formRef.value)) || saving.value) return
  saveError.value = ''
  saving.value = true
  try {
    await credentialApi.create({ ...form })
    opened.value = false
    await refresh()
  } catch (error) {
    saveError.value = tr('credentials.credentialsView.qingAgainTianXieRenZhengCaiLiao', { formError: formError(error) })
  } finally {
    clearSecrets()
    saving.value = false
  }
}

function rename(item: Credential) {
  renaming.value = item
  renameValue.value = item.name
  renameError.value = ''
}

async function saveName() {
  if (!renaming.value || saving.value) return
  if (!renameValue.value.trim() || renameValue.value.length > 128) {
    renameError.value = tr('credentials.credentialsView.enter1128GeZiFu')
    return
  }
  saving.value = true
  renameError.value = ''
  try {
    await credentialApi.rename(renaming.value.id, renameValue.value)
    renaming.value = undefined
    await refresh()
  } catch (cause) {
    renameError.value = formError(cause, tr('credentials.credentialsView.nameSaveResultWeiConfirmQingPingJuList'))
  } finally {
    saving.value = false
  }
}

async function remove(item: Credential) {
  const confirmed = await confirmDialog(tr('credentials.credentialsView.deleteCiActionCannotRestore', { name: item.name }), tr('credentials.credentialsView.deletePingJu'), {
    type: 'warning',
    tone: 'danger',
    confirmButtonText: tr('credentials.credentialsView.delete'),
    cancelButtonText: tr('credentials.credentialsView.cancel'),
  }).then(
    () => true,
    () => false,
  )
  if (!confirmed || saving.value) return
  saving.value = true
  try {
    await credentialApi.remove(item.id)
    await refresh()
  } catch (cause) {
    void showAlert(formError(cause, tr('credentials.credentialsView.deleteResultWeiConfirmQingRefreshListHeShi')), tr('credentials.credentialsView.deletePingJuName', { name: item.name }))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="oc-page">
    <div class="oc-collection">
      <div class="oc-toolbar oc-list-toolbar">
        <el-input v-model="search" :placeholder="tr('credentials.credentialsView.searchNameHuoSignInZhangHao')" clearable class="oc-search">
          <template #prefix><AppIcon name="search" :size="16" /></template>
        </el-input>
        <span class="oc-count">{{ !loading && !failed && enabled ? tr('credentials.credentialsView.fenPingJu', { count: filtered.length }) : '' }}</span>
        <div class="oc-list-actions">
          <el-button :loading="loading" @click="refresh">
            <template #icon>
              <AppIcon name="refresh" :size="15" />
            </template>
            {{ tr('credentials.credentialsView.refresh') }}
          </el-button>
          <el-button type="primary" :disabled="!enabled || failed || loading || saving" @click="create">
            <AppIcon name="plus" :size="16" />
            {{ tr('credentials.credentialsView.xinJianPingJu') }}
          </el-button>
        </div>
      </div>
      <CollectionState
        :loading="loading"
        :error="failed ? tr('credentials.credentialsView.pingJuListLoadFailed') : ''"
        :unavailable="!enabled ? tr('credentials.credentialsView.pingJuCunChuNotYetZhuMiYao') : ''"
        :count="filtered.length"
        :searching="!!search"
        :empty-text="tr('credentials.credentialsView.zanWuPingJuChuangJianConnectionZhongChoose')"
        @retry="refresh"
        @clear="search = ''"
      >
        <el-table class="oc-list-surface"
          v-responsive-table
          v-loading="loading"
          :data="filtered"
          :empty-text="tr('credentials.credentialsView.zanWuPingJuChuangJianConnectionZhongChoose')"
        >
          <el-table-column class-name="oc-mobile-primary" :label="tr('credentials.credentialsView.credentialName')" min-width="220">
            <template #default="{ row }">
              <div class="oc-cell-identity">
                <span class="oc-cell-icon"><AppIcon name="key" /></span>
                <strong :title="row.name">{{ row.name }}</strong>
              </div>
            </template>
          </el-table-column>
          <el-table-column prop="username" :label="tr('credentials.credentialsView.signInZhangHao')" min-width="140" show-overflow-tooltip />
          <el-table-column :label="tr('credentials.credentialsView.renZhengType')" width="130">
            <template #default="{ row }">
              <el-tag type="info" effect="plain" size="small">
                {{ row.kind === 'ssh_password' ? tr('credentials.credentialsView.zhangHaoMiMa') : tr('credentials.credentialsView.sshSiYao') }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="tr('credentials.credentialsView.shiYongQingKuang')" width="130">
            <template #default="{ row }"><el-tooltip v-if="row.references" :content="tr('credentials.credentialsView.updateRenZhengCaiLiaoShiConnectionYinYong')">
                <span tabindex="0">{{ tr('credentials.credentialsView.geConnectionYinYong', { references: row.references }) }}</span>
              </el-tooltip>
              <span v-else>{{ tr('credentials.credentialsView.weiYinYong') }}</span></template>
          </el-table-column>
          <el-table-column :label="tr('credentials.credentialsView.chuangJianTime')" min-width="160">
            <template #default="{ row }">{{ new Date(row.created_at).toLocaleString(locale) }}</template>
          </el-table-column>
          <el-table-column :label="tr('credentials.credentialsView.actions')" width="150" fixed="right" class-name="oc-actions">
            <template #default="{ row }">
              <el-button link type="primary" :disabled="saving" @click="rename(row)">{{ tr('credentials.credentialsView.zhongMingMing') }}</el-button>
              <el-button link type="danger" :disabled="saving || row.references > 0" :title="row.references > 0 ? tr('credentials.credentialsView.rengYouConnectionYinYongQingConnectionPingJu') : tr('credentials.credentialsView.deletePingJu')" @click="remove(row)">
                {{ tr('credentials.credentialsView.delete') }}
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </CollectionState>
    </div>
    <FormDialog
      :model-value="!!renaming"
      :title="tr('credentials.credentialsView.zhongMingMingPingJu')"
      width="420px"
      :busy="saving"
      :dirty="!!renaming && renameValue !== renaming.name"
      @update:model-value="!$event && (renaming = undefined)"
    >
      <el-form label-position="top" @submit.prevent="saveName">
        <el-form-item :label="tr('credentials.credentialsView.credentialName')" for="credential-name" :error="renameError">
          <el-input id="credential-name" v-model="renameValue" autofocus maxlength="128" :disabled="saving" />
        </el-form-item>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('credentials.credentialsView.cancel') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" :disabled="renameValue === renaming?.name" @click="saveName">{{ tr('credentials.credentialsView.save') }}</el-button>
      </template>
    </FormDialog>
    <FormDialog
      v-model="opened"
      :title="tr('credentials.credentialsView.xinJianPingJu')"
      width="560px"
      :dirty="draft.dirty.value"
      :busy="saving"
      @closed="clearSecrets"
    >
      <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
      <el-form ref="formRef" :model="form" :rules="rules" label-position="top" :disabled="saving" autocomplete="off">
        <div class="oc-form-grid">
          <el-form-item :label="tr('credentials.credentialsView.credentialName')" prop="name">
            <el-input v-model="form.name" maxlength="128" :placeholder="tr('credentials.credentialsView.liRuShiYanHuanJingRootSiYao')" />
          </el-form-item>
          <el-form-item :label="tr('credentials.credentialsView.signInZhangHao')" prop="username">
            <el-input v-model="form.username" maxlength="128" autocomplete="off" />
          </el-form-item>
        </div>
        <el-form-item :label="tr('credentials.credentialsView.renZhengFangShi')">
          <SegmentedControl
            v-model="form.kind"
            @change="clearSecrets"
            :options="[
              { value: 'ssh_private_key', label: tr('credentials.credentialsView.sshSiYao') },
              { value: 'ssh_password', label: tr('credentials.credentialsView.zhangHaoMiMa') },
            ]"
          />
        </el-form-item>
        <el-form-item v-if="form.kind === 'ssh_password'" :label="tr('credentials.credentialsView.signInMiMa')" prop="password">
          <el-input
            v-model="form.password"
            type="password"
            show-password
            autocomplete="new-password"
          />
        </el-form-item>
        <template v-else>
          <el-form-item :label="tr('credentials.credentialsView.siYaoContent')" prop="private_key">
            <el-input
              v-model="form.private_key"
              type="textarea"
              :rows="7"
              :placeholder="tr('credentials.credentialsView.zhanTiePemHuoOpensshSiYao')"
              autocomplete="off"
            />
          </el-form-item>
          <el-form-item :label="tr('credentials.credentialsView.siYaoKouLingKeXuan')">
            <el-input
              v-model="form.passphrase"
              type="password"
              show-password
              autocomplete="new-password"
            />
          </el-form-item>
        </template>
        <p class="oc-help">{{ tr('credentials.credentialsView.saveHouCannotZaiCiChaPingJuContent') }}</p>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('credentials.credentialsView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" @click="save">{{ tr('credentials.credentialsView.savePingJu') }}</el-button>
      </template>
    </FormDialog>
  </section>
</template>

<style scoped>
@media (max-width: 1024px) {
  .oc-cell-identity {
    align-items: flex-start;
  }

  .oc-cell-identity strong {
    white-space: normal;
    overflow-wrap: anywhere;
    font-size: 14px;
  }
}
</style>
