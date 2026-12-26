<script setup lang="ts">
import { isAxiosError } from 'axios'
import SegmentedControl from '@/components/SegmentedControl.vue'
import DatabaseGrantControl from '@/components/DatabaseGrantControl.vue'
import DatabaseEngineIcon from '@/components/DatabaseEngineIcon.vue'
import { databaseEngineLabel } from '@/apis/databases'
import { tr } from '@/i18n'
import { useListTable } from '@/composables/useListTable'
import { useReveal } from '@/directives/reveal'
import { useActionFeedback } from '@/utils/useActionFeedback'
import MFAResetDialog from '@/components/MFAResetDialog.vue'
import ActionVerificationDialog from '@/components/ActionVerificationDialog.vue'
import PasswordChange from '@/components/PasswordChange.vue'
import { computed, onMounted, reactive, ref, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { confirmDialog, useAlertDialog } from '@/utils/dialogs'
import { userApi, type Grant, type UserDatabaseGrant, type UserUpdate } from '@/apis/users'
import { desktopApi, type DesktopConnection } from '@/apis/desktops'
import { hostApi } from '@/apis/hosts'
import { sshApi, type SSHConnection } from '@/apis/ssh'
import ResourceSelect from '@/components/ResourceSelect.vue'
import { personalSpaceApi } from '@/apis/personalSpace'
import AppIcon from '@/components/AppIcon.vue'
import AppDropdown from '@/components/AppDropdown.vue'
import AppDropdownItem from '@/components/AppDropdownItem.vue'
import FormDialog from '@/components/FormDialog.vue'
import CollectionState from '@/components/CollectionState.vue'
import PersonalSpaceCapacity from '@/components/PersonalSpaceCapacity.vue'
import { formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'
import type { User } from '@/apis/types'
import { useAuth } from '@/stores/auth'

interface GrantRow {
  host_id: string
  name: string
  visible: boolean
  agent_terminal: boolean
  ssh_connection_ids: string[]
  sshChoices: SSHConnection[]
  desktopChoices: DesktopConnection[]
  vnc_connection_ids: string[]
  rdp_connection_ids: string[]
  docker_view: boolean
  docker_logs: boolean
  docker_control: boolean
}

useListTable('listTable')

const { user: currentUser } = useAuth()
const users = ref<User[]>([])
let refreshRevision = 0
const removing = ref(false)
const loading = ref(true)
const failed = ref(false)
const saveError = ref('')
const formRef = ref<FormInstance>()
const saving = ref(false)
const mfaTarget = ref<User>()
const ownPasswordOpen = ref(false)
const resetVerification = ref<InstanceType<typeof ActionVerificationDialog>>()
const showAlert = useAlertDialog()
const passwordReset = useActionFeedback()
const mfaReset = useActionFeedback()
const dialog = ref<'create' | 'edit' | 'password' | ''>('')
const target = ref<User>()
const form = reactive({ username: '', role: 'user' as User['role'], enabled: true, sshAccess: false, password: '' })
let initialSSHAccess = false
const draft = useDraft(() => form)
const rules: FormRules = {
  username: [requiredText(() => tr('account.usersView.username')), { pattern: /^[a-zA-Z0-9._-]{2,64}$/, get message() { return tr('account.usersView.shiYong264WeiZiDuanHengXian') }, trigger: 'blur' }],
  password: [{ get required() { return dialog.value === 'create' }, validator: (_rule, value: string, callback) => {
    callback(value.length < 12 || new TextEncoder().encode(value).length > 72
      ? new Error(tr('account.usersView.miMaZhiShao12Ge72ZiJie')) : undefined)
  }, trigger: 'blur' }],
}
type GrantPane = 'assets' | 'databases'

const granting = ref(false)
const grantPane = ref<GrantPane>('assets')
const visiblePane = ref(grantPane.value)
const { vReveal, fadeOut, cancelFade } = useReveal()
const grantPanes = computed(() => [
  { value: 'assets' as const, label: tr('account.usersView.asset') },
  { value: 'databases' as const, label: tr('database.databasesView.database') },
])
const grantRows = ref<GrantRow[]>([])
const databaseRows = ref<UserDatabaseGrant[]>([])
const assetBaseline = ref<Grant[]>([])
const databaseBaseline = ref(new Map<string, UserDatabaseGrant['access']>())
const paneState = reactive({
  assets: { loading: false, ready: false, error: '' },
  databases: { loading: false, ready: false, error: '' },
})
let grantLoad = 0

watch([granting, grantPane, () => paneState[grantPane.value].loading], async ([open, next, loading]) => {
  if (!open || next === visiblePane.value || loading) return cancelFade()
  if (await fadeOut()) visiblePane.value = next
})

const assetPayload = computed<Grant[]>(() => grantRows.value.filter((row) => row.visible).map((row) => ({
  host_id: row.host_id,
  agent_terminal: row.agent_terminal,
  ssh_connection_ids: row.ssh_connection_ids,
  vnc_connection_ids: row.vnc_connection_ids,
  rdp_connection_ids: row.rdp_connection_ids,
  docker_view: row.docker_view,
  docker_logs: row.docker_logs,
  docker_control: row.docker_control,
})))
const assetDraft = useDraft(() => assetPayload.value)
const databaseEdits = computed(() => databaseRows.value.flatMap(({ id, access }) => {
  const expected = databaseBaseline.value.get(id)
  return expected && access !== expected ? [{ id, expected, access }] : []
}))
const assetDirty = computed(() => paneState.assets.ready && assetDraft.dirty.value)
const grantsDirty = computed(() => assetDirty.value || databaseEdits.value.length > 0)
const personalSpaceEnabled = ref(false)
const capacityUser = ref<User>()
const capacityOpen = ref(false)

function refreshPage() {
  void refresh()
  void loadCapacityStatus()
}
onMounted(refreshPage)

async function loadCapacityStatus() {
  try {
    const status = await personalSpaceApi.status()
    personalSpaceEnabled.value = status.enabled && status.can_manage_capacity
  } catch (cause) {
    void showAlert(formError(cause, tr('account.usersView.qingRefreshUserListAgainRead')), tr('account.usersView.geRenSpaceEDuStatusReadFailed'))
  }
}

async function refresh() {
  const revision = ++refreshRevision
  loading.value = true
  failed.value = false
  try {
    const rows = await userApi.list()
    if (revision === refreshRevision) users.value = rows
  } catch {
    if (revision === refreshRevision) failed.value = true
  } finally {
    if (revision === refreshRevision) loading.value = false
  }
}

function openCapacity(user: User) {
  capacityUser.value = user
  capacityOpen.value = true
}

function open(mode: 'create' | 'edit' | 'password', user?: User) {
  target.value = user
  initialSSHAccess = user?.ssh_access_enabled ?? false
  Object.assign(form, {
    username: user?.username ?? '', role: user?.role ?? 'user', enabled: user?.enabled ?? true,
    sshAccess: initialSSHAccess, password: '',
  })
  saveError.value = ''
  draft.capture()
  dialog.value = mode
}

function handleUserAction(user: User, action: string) {
  if (action === 'change-password') ownPasswordOpen.value = true
  else if (action === 'password' && user.id !== currentUser.value?.id) open('password', user)
  else if (action === 'mfa' && user.role !== 'admin') mfaTarget.value = user
  else if (action === 'remove') void removeUser(user)
}

async function removeUser(user: User) {
  if (removing.value || user.id === currentUser.value?.id) return
  removing.value = true
  const title = tr('account.usersView.removeAccountTitle', { name: user.username })
  try {
    const confirmed = await confirmDialog(tr('account.usersView.removeAccountConfirm'), title, {
      tone: 'danger',
      confirmButtonText: tr('account.usersView.removeAccount'),
      cancelButtonText: tr('assets.hostsView.cancel'),
    }).then(() => true, () => false)
    if (!confirmed) return
    await userApi.remove(user.id)
    users.value = users.value.filter(row => row.id !== user.id)
    await refresh()
  } catch (cause) {
    const code = isAxiosError<{ code?: string }>(cause) ? cause.response?.data?.code : undefined
    let message: string
    if (code === 'user_remove_self') message = tr('account.usersView.removeAccountSelf')
    else if (code === 'user_remove_last_admin') message = tr('account.usersView.removeAccountLastAdmin')
    else message = formError(cause, tr('account.usersView.removeAccountUnconfirmed'))
    void showAlert(message, title)
  } finally {
    removing.value = false
  }
}

async function save() {
  if (saving.value || !(await validateAndFocus(formRef.value)) || saving.value) return
  saveError.value = ''
  saving.value = true
  try {
    let created: User | undefined
    if (dialog.value === 'create') {
      created = await userApi.create(form.username, form.role, form.password)
    } else if (dialog.value === 'edit' && target.value) {
      const update: UserUpdate = { role: form.role, enabled: form.enabled }
      if (form.sshAccess !== initialSSHAccess) update.ssh_access_enabled = form.sshAccess
      await userApi.update(target.value.id, update)
    } else if (dialog.value === 'password' && target.value) {
      const { id } = target.value
      const password = form.password
      const completed = await resetVerification.value?.run(async proof => {
        await userApi.resetPassword(id, password, proof.ticket)
        return true
      })
      if (!completed) return
      passwordReset.mark(id)
      dialog.value = ''
      return
    }
    dialog.value = ''
    await refresh()
    if (created?.role === 'user') await openGrants(created)
  } catch (error) {
    saveError.value = formError(error)
  } finally {
    if (dialog.value !== 'password') form.password = ''
    saving.value = false
  }
}

async function openGrants(user: User) {
  grantLoad++
  target.value = user
  grantPane.value = visiblePane.value = 'assets'
  grantRows.value = []
  databaseRows.value = []
  databaseBaseline.value = new Map()
  granting.value = true
  await Promise.all([loadGrants('assets', user), loadGrants('databases', user)])
}

async function loadGrants(pane: GrantPane, user: User) {
  const request = grantLoad
  const current = () => request === grantLoad && granting.value
  const state = paneState[pane]
  Object.assign(state, { loading: true, ready: false, error: '' })
  try {
    if (pane === 'databases') {
      const rows = await userApi.databaseGrants(user.id)
      if (!current()) return
      databaseRows.value = rows
      databaseBaseline.value = new Map(rows.map(({ id, access }) => [id, access]))
    } else {
      const [hosts, grants] = await Promise.all([hostApi.list(), userApi.grants(user.id)])
      const rows = await Promise.all(hosts.map(async (host) => {
        const grant = grants.find((item) => item.host_id === host.host_id)
        const [ssh, desktops] = await Promise.all([host.ssh_count ? sshApi.list(host.host_id) : null, host.can_rdp || host.can_vnc ? desktopApi.list(host.host_id) : []])
        return {
          host_id: host.host_id,
          sshChoices: ssh?.connections ?? [],
          desktopChoices: desktops,
          name: host.name,
          visible: !!grant,
          agent_terminal: grant?.agent_terminal ?? false,
          ssh_connection_ids: grant?.ssh_connection_ids ?? [],
          vnc_connection_ids: grant?.vnc_connection_ids ?? [],
          rdp_connection_ids: grant?.rdp_connection_ids ?? [],
          docker_view: grant?.docker_view ?? false,
          docker_logs: grant?.docker_logs ?? false,
          docker_control: grant?.docker_control ?? false,
        }
      }))
      if (!current()) return
      grantRows.value = rows
      assetBaseline.value = grants
      assetDraft.capture()
    }
    state.ready = true
  } catch {
    if (current()) state.error = pane === 'assets'
      ? tr('account.usersView.assetGrantLoadFailed')
      : tr('database.databasesView.databaseGrantLoadFailed')
  } finally {
    if (current()) state.loading = false
  }
}

async function saveGrants() {
  const user = target.value
  if (!user || !grantsDirty.value || saving.value) return
  saving.value = true
  try {
    if (assetDirty.value) {
      const confirmed = await confirmDialog(
        tr('account.usersView.saveDeAssetGrantBeiCheJiangDuanKai', { username: user.username }),
        tr('account.usersView.saveAssetGrant'),
        { confirmButtonText: tr('account.usersView.save'), cancelButtonText: tr('account.usersView.cancel'), type: 'warning' },
      ).then(() => true, () => false)
      if (!confirmed) return
    }
    const pending: { pane: GrantPane; save: Promise<void> }[] = []
    if (assetDirty.value) {
      pending.push({ pane: 'assets', save: userApi.replaceGrants(user.id, assetPayload.value, assetBaseline.value) })
    }
    if (databaseEdits.value.length) {
      const edits = databaseEdits.value
      pending.push({ pane: 'databases', save: userApi.patchDatabaseGrants(user.id, edits).then(() => {
        for (const { id, access } of edits) databaseBaseline.value.set(id, access)
      }) })
    }
    const results = await Promise.allSettled(pending.map(({ pane, save }) => {
      paneState[pane].error = ''
      return save
    }))
    let failedPane: GrantPane | undefined
    let assetsSaved = false
    results.forEach((result, index) => {
      const pane = pending[index].pane
      if (result.status === 'fulfilled') {
        if (pane === 'assets') assetsSaved = true
        return
      }
      paneState[pane].error = formError(result.reason)
      failedPane ??= pane
    })
    if (failedPane) {
      grantPane.value = failedPane
      if (assetsSaved) await loadGrants('assets', user)
    } else granting.value = false
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="oc-page">
    <div class="oc-collection">
      <div class="oc-toolbar oc-list-toolbar">
        <span class="oc-count">{{ !loading && !failed ? tr('account.usersView.geZhangHao', { count: users.length }) : '' }}</span>
        <div class="oc-list-actions">
          <el-button :loading="loading" @click="refreshPage">
            <template #icon>
              <AppIcon name="refresh" :size="15" />
            </template>
            {{ tr('account.usersView.refresh') }}
          </el-button>
          <el-button type="primary" @click="open('create')">
            <AppIcon name="plus" :size="16" />
            {{ tr('account.usersView.chuangJianUser') }}
          </el-button>
        </div>
      </div>
      <CollectionState :loading="loading" :error="failed ? tr('account.usersView.userListLoadFailed') : ''" :count="users.length" :empty-text="tr('account.usersView.zanWuUser')" @retry="refresh">
        <el-table ref="listTable" class="oc-list-surface" v-responsive-table v-loading="loading" :data="users" :empty-text="tr('account.usersView.zanWuUser')">
          <el-table-column class-name="oc-mobile-primary" prop="username" :label="tr('account.usersView.username')" min-width="160" show-overflow-tooltip />
          <el-table-column :label="tr('account.usersView.jiaoSe')" width="130">
            <template #default="{ row }">
              <span class="user-role" :class="{ 'is-admin': row.role === 'admin' }">{{ tr(row.role === 'admin' ? 'account.usersView.manageYuan' : 'account.usersView.puTongUser') }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="tr('account.usersView.status')" width="100">
            <template #default="{ row }">
              <span class="user-state" :class="{ 'is-enabled': row.enabled }">
                <span class="user-state-dot" aria-hidden="true" />
                {{ tr(row.enabled ? 'account.usersView.enable' : 'account.usersView.disable') }}
              </span>
            </template>
          </el-table-column>
          <el-table-column class-name="oc-mobile-full" :label="tr('account.usersView.grants')" min-width="150">
            <template #default="{ row }">
              <span v-if="row.role === 'admin'">{{ tr('account.usersView.quanBuAssetYuManagePermission') }}</span>
              <el-button v-else link type="primary" @click="openGrants(row)">{{ tr('account.usersView.configGrant') }}</el-button>
            </template>
          </el-table-column>
          <el-table-column v-if="personalSpaceEnabled" class-name="oc-table-cell-surface" :label="tr('account.usersView.personalSpace')" width="130">
            <template #default="{ row }">
              <el-button link type="primary" @click="openCapacity(row)">{{ tr('account.usersView.rongLiangEDu') }}</el-button>
            </template>
          </el-table-column>
          <el-table-column :label="tr('account.usersView.actions')" width="96" fixed="right" class-name="oc-actions">
            <template #default="{ row }">
              <div class="user-actions">
                <el-button class="user-action" link type="primary" @click="open('edit', row)">{{ tr('account.usersView.edit') }}</el-button>
                <AppDropdown @command="(action: string) => handleUserAction(row, action)">
                  <template #trigger="{ trigger }">
                    <el-button
                      v-bind="trigger"
                      class="user-action"
                      :class="{ 'user-action-confirmed': passwordReset.confirmed.has(row.id) || mfaReset.confirmed.has(row.id) }"
                      text
                      circle
                      :aria-label="tr('assets.hostsView.gengDuoAction', { name: row.username })"
                    ><AppIcon name="more" :size="18" /></el-button>
                  </template>
                  <AppDropdownItem
                    v-if="row.id === currentUser?.id"
                    command="change-password"
                  >{{ tr('account.passwordChange.editMiMa') }}</AppDropdownItem>
                  <AppDropdownItem
                    v-else
                    command="password"
                    :class="passwordReset.confirmed.has(row.id) ? 'user-action-confirmed' : 'oc-action-danger'"
                    :aria-label="passwordReset.confirmed.has(row.id) ? tr('account.usersView.miMaYiZhongZhiZaiZhiMiMa') : undefined"
                  >{{ tr(passwordReset.confirmed.has(row.id) ? 'account.usersView.miMaYiZhongZhi' : 'account.usersView.zhongZhiMiMa') }}</AppDropdownItem>
                  <AppDropdownItem
                    v-if="row.role !== 'admin'"
                    command="mfa"
                    :class="mfaReset.confirmed.has(row.id) ? 'user-action-confirmed' : 'oc-action-danger'"
                    :aria-label="mfaReset.confirmed.has(row.id) ? tr('account.usersView.verifyYinSuYiZhongZhiVerifyYinSu') : undefined"
                  >{{ tr(mfaReset.confirmed.has(row.id) ? 'account.usersView.verifyYinSuYiZhongZhi' : 'account.usersView.zhongZhiVerifyYinSu') }}</AppDropdownItem>
                  <AppDropdownItem
                    v-if="row.id !== currentUser?.id"
                    command="remove"
                    divided
                    class="oc-action-danger user-remove-action"
                    :disabled="removing"
                  >{{ tr('account.usersView.removeAccount') }}</AppDropdownItem>
                </AppDropdown>
              </div>
              <span class="oc-visually-hidden" role="status">{{ passwordReset.confirmed.has(row.id) ? tr('account.usersView.passwordResetNotice', { username: row.username }) : '' }}</span>
              <span class="oc-visually-hidden" role="status">{{ mfaReset.confirmed.has(row.id) ? tr('account.usersView.mfaResetNotice', { username: row.username }) : '' }}</span>
            </template>
          </el-table-column>
        </el-table>
      </CollectionState>
    </div>

    <PersonalSpaceCapacity v-model="capacityOpen" :user-id="capacityUser?.id" :username="capacityUser?.username" />

    <PasswordChange v-model="ownPasswordOpen" />
    <ActionVerificationDialog v-if="dialog === 'password'" ref="resetVerification" />
    <MFAResetDialog
      :target="mfaTarget"
      @close="mfaTarget = undefined"
      @completed="mfaReset.mark"
    />
    <FormDialog :model-value="!!dialog" @update:model-value="!$event && (dialog = '')" :title="dialog === 'create' ? tr('account.usersView.chuangJianUser') : dialog === 'edit' ? tr('account.usersView.editUser') : tr('account.usersView.zhongZhiMiMa')" width="460px" :dirty="draft.dirty.value" :busy="saving" @closed="form.password = ''">
      <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
      <el-form ref="formRef" :model="form" :rules="rules" label-position="top" :hide-required-asterisk="dialog === 'edit'" :disabled="saving" autocomplete="off">
        <el-form-item :label="tr('account.usersView.username')" prop="username">
          <el-input v-model="form.username" :disabled="dialog !== 'create'" maxlength="64" :placeholder="tr('account.usersView.value264WeiZiMuDuanHengXian')" />
        </el-form-item>
        <template v-if="dialog !== 'password'">
          <el-form-item :label="tr('account.usersView.jiaoSe')">
            <SegmentedControl
              v-model="form.role"
              :options="[
                { value: 'user', label: tr('account.usersView.puTongUser') },
                { value: 'admin', label: tr('account.usersView.manageYuan') },
              ]"
            />
          </el-form-item>
          <template v-if="dialog === 'edit'">
            <el-form-item :label="tr('account.usersView.zhangHaoStatus')">
              <el-switch v-model="form.enabled" :active-text="tr('account.usersView.enable')" :inactive-text="tr('account.usersView.disable')" />
            </el-form-item>
            <el-form-item :label="tr('account.usersView.allowSSHAccess')">
              <el-switch v-model="form.sshAccess" :active-text="tr('account.usersView.enable')" :inactive-text="tr('account.usersView.disable')" />
            </el-form-item>
          </template>
        </template>
        <el-form-item v-if="dialog !== 'edit'" :label="tr('account.usersView.password')" prop="password">
          <el-input v-model="form.password" type="password" show-password autocomplete="new-password" :aria-required="dialog === 'create' || undefined" :placeholder="tr('account.usersView.zhiShao12GeZiFu72ZiJie')" />
        </el-form-item>
        <el-alert v-if="dialog === 'password'" :title="tr('account.usersView.zhongZhiJiangTuiChuGaiDuanKaiTerminal')" type="warning" :closable="false" />
        <el-alert v-else-if="dialog === 'create' && form.role === 'user'" :title="tr('account.usersView.xinUserZanWuAssetPermission')" type="info" :closable="false" />
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('account.usersView.close') }}</el-button>
        <el-button class="oc-stable-loading" :type="dialog === 'password' ? 'danger' : 'primary'" :loading="saving" :aria-busy="saving" @click="save">{{ tr('account.usersView.save') }}</el-button>
      </template>
    </FormDialog>

    <FormDialog v-model="granting" :title="tr('account.usersView.grantTitle', { name: target?.username ?? '' })" width="1240px" :dirty="grantsDirty" :busy="saving">
      <SegmentedControl
        v-model="grantPane"
        :options="grantPanes"
        :disabled="saving"
        :aria-busy="grantPane !== visiblePane"
        :aria-label="tr('account.usersView.grantTitle', { name: target?.username ?? '' })"
      />
      <section
        v-show="visiblePane === 'assets'"
        v-reveal:content.change="{ key: visiblePane, ready: visiblePane === 'assets' }"
        :inert="grantPane !== visiblePane"
        class="grant-panel"
      >
        <el-alert v-if="paneState.assets.ready && paneState.assets.error" :title="paneState.assets.error" type="error" :closable="false" class="oc-form-error" />
        <CollectionState :loading="paneState.assets.loading" :error="!paneState.assets.ready ? paneState.assets.error : ''" :count="grantRows.length" :empty-text="tr('account.usersView.zanWuAsset')" @retry="target && loadGrants('assets', target)">
          <el-table v-responsive-table v-loading="paneState.assets.loading" :data="grantRows" class="grant-table oc-list-surface" :empty-text="tr('account.usersView.zanWuAsset')">
            <el-table-column class-name="oc-mobile-primary" prop="name" :label="tr('account.usersView.asset')" min-width="180" show-overflow-tooltip />
            <el-table-column class-name="oc-mobile-full" :label="tr('account.usersView.viewAsset')" width="120">
              <template #default="{ row }">
                <el-checkbox v-model="row.visible" :disabled="saving" :aria-label="tr('account.usersView.chaKan', { name: row.name })" />
              </template>
            </el-table-column>
            <el-table-column :label="tr('account.usersView.terminal')" min-width="168">
              <template #default="{ row }">
                <div class="permission-options">
                  <el-checkbox v-model="row.agent_terminal" :disabled="!row.visible || saving" :aria-label="tr('account.usersView.agentTerminal', { name: row.name })">Agent</el-checkbox>
                </div>
              </template>
            </el-table-column>
            <el-table-column class-name="oc-mobile-full grant-ssh-cell" :label="tr('workspace.sshConnectionList.sshConnection')" min-width="200">
              <template #default="{ row }">
                <ResourceSelect v-if="row.sshChoices.length" v-model="row.ssh_connection_ids" multiple filterable collapse-tags :disabled="!row.visible || saving" :aria-label="tr('account.usersView.sshTerminal', { name: row.name })">
                  <el-option v-for="connection in row.sshChoices" :key="connection.id" :label="`${connection.name} · ${connection.username}`" :value="connection.id" />
                </ResourceSelect>
                <span v-else>—</span>
              </template>
            </el-table-column>
            <el-table-column class-name="oc-mobile-full" :label="tr('account.usersView.zhuoMian')" min-width="220">
              <template #default="{ row }">
                <div v-if="row.desktopChoices.length" class="desktop-grant-selectors">
                  <template v-for="protocol in (['rdp', 'vnc'] as const)" :key="protocol">
                    <ResourceSelect v-if="row.desktopChoices.some((item: DesktopConnection) => item.protocol === protocol)" v-model="row[`${protocol}_connection_ids`]" multiple filterable collapse-tags :placeholder="protocol.toUpperCase()" :aria-label="protocol.toUpperCase()" :disabled="!row.visible || saving">
                      <el-option v-for="desktop in row.desktopChoices.filter((item: DesktopConnection) => item.protocol === protocol)" :key="desktop.id" :label="desktop.username ? `${desktop.name} · ${desktop.username}` : desktop.name" :value="desktop.id" />
                    </ResourceSelect>
                  </template>
                </div>
                <span v-else>—</span>
              </template>
            </el-table-column>
            <el-table-column class-name="oc-mobile-full" :label="tr('account.usersView.container')" min-width="230">
              <template #default="{ row }">
                <div class="permission-options">
                  <el-checkbox v-model="row.docker_view" :disabled="!row.visible || saving" :aria-label="tr('account.usersView.dockerChaKan', { name: row.name })">{{ tr('account.usersView.view') }}</el-checkbox>
                  <el-checkbox v-model="row.docker_logs" :disabled="!row.visible || !row.docker_view || saving" :aria-label="tr('account.usersView.dockerRiZhi', { name: row.name })">{{ tr('account.usersView.riZhi') }}</el-checkbox>
                  <el-checkbox v-model="row.docker_control" :disabled="!row.visible || !row.docker_view || saving" :aria-label="tr('account.usersView.dockerKongZhi', { name: row.name })">{{ tr('account.usersView.kongZhi') }}</el-checkbox>
                </div>
              </template>
            </el-table-column>
          </el-table>
        </CollectionState>
      </section>

      <section
        v-show="visiblePane === 'databases'"
        v-reveal:content.change="{ key: visiblePane, ready: visiblePane === 'databases' }"
        :inert="grantPane !== visiblePane"
        class="grant-panel"
      >
        <el-alert v-if="paneState.databases.ready && paneState.databases.error" :title="paneState.databases.error" type="error" :closable="false" class="oc-form-error" />
        <p v-if="databaseRows.some((row) => row.engine === 'oracle')" class="database-grant-note">{{ tr('database.databasesView.oracleAccessNote') }}</p>
        <CollectionState :loading="paneState.databases.loading" :error="!paneState.databases.ready ? paneState.databases.error : ''" :count="databaseRows.length" :empty-text="tr('database.databasesView.zanWuKeFangWenDeDatabaseConnection')" @retry="target && loadGrants('databases', target)">
          <el-table v-responsive-table class="oc-list-surface" row-key="id" :data="databaseRows" :empty-text="tr('database.databasesView.zanWuKeFangWenDeDatabaseConnection')">
            <el-table-column class-name="oc-mobile-primary" :label="tr('database.databasesView.connectionName')" min-width="260">
              <template #default="{ row }">
                <div class="database-grant-name">
                  <DatabaseEngineIcon :engine="row.engine" />
                  <div>
                    <div>{{ row.name }}</div>
                    <div class="database-grant-engine">{{ databaseEngineLabel(row.engine) }}</div>
                  </div>
                </div>
              </template>
            </el-table-column>
            <el-table-column class-name="oc-mobile-full" :label="tr('database.databasesView.databasePermissions')" min-width="290">
              <template #default="{ row }">
                <DatabaseGrantControl
                  v-model="row.access"
                  :engine="row.engine"
                  :disabled="saving"
                  :aria-label="tr('database.databasesView.databasePermission', { username: row.name })"
                />
              </template>
            </el-table-column>
          </el-table>
        </CollectionState>
      </section>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('account.usersView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :disabled="!grantsDirty" :loading="saving" :aria-busy="saving" @click="saveGrants">{{ tr('account.usersView.saveGrant') }}</el-button>
      </template>
    </FormDialog>
  </section>
</template>

<style scoped>
.user-role {
  color: var(--oc-secondary);
}

.user-role.is-admin {
  color: var(--oc-text);
  font-weight: 600;
}

.user-state {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  color: var(--oc-secondary);
  white-space: nowrap;
}

.user-state-dot {
  flex: 0 0 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--oc-muted);
}

.user-state.is-enabled,
.user-action-confirmed {
  color: color-mix(in srgb, var(--oc-success) 75%, var(--oc-text));
}

.user-state.is-enabled .user-state-dot {
  background: var(--oc-success);
}

.user-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.user-action {
  min-height: 32px;
  margin: 0;
}

:global(.app-dropdown-item.user-remove-action:not(:disabled)) {
  color: var(--oc-danger-ink);
}

@media (width > 900px) {
  .user-action.is-link {
    justify-content: flex-start;
    padding-inline-start: 0;
    border-inline-start-width: 0;
  }
}

@media (max-width: 900px), (pointer: coarse) {
  .user-action {
    min-width: 44px;
    min-height: 44px;
  }
}

.grant-panel {
  margin-top: 16px;
}

.database-grant-note {
  margin: 0 0 12px;
  color: var(--oc-muted);
}

.database-grant-name {
  display: flex;
  align-items: center;
  gap: 8px;
  overflow-wrap: anywhere;
}

.database-grant-engine {
  color: var(--oc-muted);
  font-size: 12px;
}

@media (max-width: 1024px) {
  .grant-table :deep(td.el-table__cell:not([data-mobile-primary])) {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .grant-table :deep(td.el-table__cell:not([data-mobile-primary])::before) {
    margin-bottom: 0;
  }

  .grant-table :deep(.grant-ssh-cell::before) {
    flex-shrink: 0;
  }

  .grant-table :deep(.grant-ssh-cell > .cell) {
    flex: 1;
    min-width: 0;
  }

  .grant-table :deep(.el-checkbox) {
    justify-content: center;
    min-width: 40px;
    margin-right: 0;
  }
}
.desktop-grant-selectors { display: grid; gap: 6px; }

.permission-options { display: flex; gap: 4px 12px; flex-wrap: wrap; }
.permission-options :deep(.el-checkbox) { margin: 0; }
</style>
