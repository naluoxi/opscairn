<script setup lang="ts">
import ConsoleContextLink from '@/components/ConsoleContextLink.vue'
import DatabaseGrantControl from '@/components/DatabaseGrantControl.vue'
import { punctuation, tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { confirmDialog, useAlertDialog } from '@/utils/dialogs'
import { useActionFeedback } from '@/utils/useActionFeedback'
import AppIcon from '@/components/AppIcon.vue'
import DatabaseEngineIcon from '@/components/DatabaseEngineIcon.vue'
import AppDropdown from '@/components/AppDropdown.vue'
import AppDropdownItem from '@/components/AppDropdownItem.vue'
import FormDialog from '@/components/FormDialog.vue'
import AssetOrderHandle from '@/components/AssetOrderHandle.vue'
import { useAssetOrder } from '@/composables/useAssetOrder'
import CollectionState from '@/components/CollectionState.vue'
import { formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'
import GatewaySelector from '@/components/GatewaySelector.vue'
import { usesGateway, directPath } from '@/apis/gateways'
import {
  databaseApi,
  databaseEngineLabel,
  databaseAccessLabel,
  type DatabaseAccess,
  type DatabaseConnection,
  type DatabaseInput,
  type DatabaseDriver,
} from '@/apis/databases'
import { userApi } from '@/apis/users'
import { useAuth } from '@/stores/auth'
import type { User } from '@/apis/types'

const showAlert = useAlertDialog()
const { user } = useAuth()
const admin = computed(
  () => user.value?.role === 'admin' && user.value.id !== '0',
)
const items = ref<DatabaseConnection[]>([])
const search = ref('')
const loading = ref(true)
const failed = ref(false)
const testing = reactive(new Map<string, number>())
const testResult = useActionFeedback()
const collection = ref<HTMLElement>()
const testDetails = shallowRef<{
  item: DatabaseConnection
  anchor: HTMLElement
  serverVersion?: string
}>()
let latestTest: DatabaseConnection | undefined
let listRevision = 0
let grantRevision = 0
const formRef = ref<FormInstance>()
const grantsLoading = ref(false)
const grantsError = ref('')
const grantsReady = ref(false)
const saving = ref(false)
const drivers = ref<DatabaseDriver[]>([])
const driversLoading = ref(false)
const driversError = ref('')
const downloading = ref(false)
const engineDrivers = computed(() => drivers.value.filter((item) => item.engine === form.engine))
const selectedDriver = computed(() => engineDrivers.value.find((item) => item.id === form.jdbc_driver_id))
const driverSelection = computed({
  get: () => form.jdbc_driver_id || 'builtin',
  set: (value: string) => { form.jdbc_driver_id = value === 'builtin' ? '' : value },
})
const dialog = ref(false)
const editing = ref<string>()
const grantTarget = ref<DatabaseConnection>()
const users = ref<User[]>([])
const levels = reactive<Record<string, DatabaseAccess>>({})
const savedLevels = ref<Record<string, DatabaseAccess>>({})
const grantEdits = computed(() => users.value.flatMap(({ id }) => {
  const access = levels[id]
  const expected = savedLevels.value[id]
  return access !== expected ? [{ id, expected, access }] : []
}))
const filtered = computed(() =>
  items.value.filter((item) =>
    `${item.name} ${item.address} ${item.database}`
      .toLowerCase()
      .includes(search.value.toLowerCase()),
  ),
)
const { enabled: canOrder, saving: savingOrder, handleProps } = useAssetOrder(
  'databases', items, filtered, row => row.id, loading, load,
)

const form = reactive<DatabaseInput>({
  gateway: directPath(),
  name: '',
  engine: 'postgres',
  address: '',
  port: 5432,
  database: '',
  username: '',
  tls_mode: 'verify-full',
  password: '',
  oracle_mode: '',
  oracle_client_profile: '',
  jdbc_driver_id: '',
})

const draft = useDraft(() => form)
const rules: FormRules = {
  name: [requiredText(() => tr('database.databasesView.connectionName'))],
  address: [requiredText(() => tr('database.databasesView.address'))],
  database: [requiredText(() => tr('database.databasesView.database'))],
  username: [requiredText(() => tr('database.databasesView.zhangHao'))],
  port: [{ type: 'integer', required: true, min: 1, max: 65535, get message() { return tr('database.databasesView.enter165535DeDuanKou') }, trigger: 'change' }],
}

async function load() {
  const revision = ++listRevision
  closeTestDetails()
  testing.clear()
  for (const id of testResult.confirmed) testResult.clear(id)
  loading.value = true
  failed.value = false
  try {
    const connections = await databaseApi.list()
    if (revision === listRevision) items.value = connections
  } catch {
    if (revision === listRevision) failed.value = true
  } finally {
    if (revision === listRevision) loading.value = false
  }
}

function edit(item?: DatabaseConnection) {
  editing.value = item?.id
  Object.assign(form, {
    gateway: item?.gateway ?? directPath(),
    name: item?.name ?? '',
    engine: item?.engine ?? 'postgres',
    address: item?.address ?? '',
    port: item?.port ?? 5432,
    database: item?.database ?? '',
    username: item?.username ?? '',
    tls_mode: item?.tls_mode ?? 'verify-full',
    password: '',
    oracle_mode: item?.oracle_mode ?? '',
    oracle_client_profile: item?.oracle_client_profile ?? '',
    jdbc_driver_id: item?.jdbc_driver_id ?? '',
  })
  draft.capture()
  dialog.value = true
  void loadDrivers()
}

defineExpose({ openCreate: edit })

async function loadDrivers() {
  driversLoading.value = true
  driversError.value = ''
  try {
    drivers.value = await databaseApi.drivers()
  } catch {
    driversError.value = tr('database.databasesView.quDongInformationLoadFailedQingZhongShi')
  } finally {
    driversLoading.value = false
  }
}

async function downloadDriver() {
  const driver = selectedDriver.value
  if (!driver || downloading.value) return
  try {
    await confirmDialog(
      tr('database.databasesView.congYiConfigDeMavenCangDirectoryXuKe', { databaseEngineLabel: databaseEngineLabel(driver.engine), version: driver.version, items: driver.licenses.join(punctuation.value.list) }),
      driver.status === 'damaged' ? tr('database.databasesView.againXiaZaiDatabaseQuDong') : tr('database.databasesView.xiaZaiDatabaseQuDong'),
      { confirmButtonText: tr('database.databasesView.download'), cancelButtonText: tr('database.databasesView.cancel') },
    )
  } catch {
    return
  }
  downloading.value = true
  try {
    await databaseApi.installDriver(driver.id)
    await loadDrivers()
  } catch (error) {
    driversError.value = formError(error)
  } finally {
    downloading.value = false
  }
}

function changeEngine() {
  form.port = form.engine === 'postgres' ? 5432 : form.engine === 'oracle' ? 1521 : 3306
  form.oracle_mode = form.engine === 'oracle' ? 'thin' : ''
  form.oracle_client_profile = ''
  form.jdbc_driver_id = ''
}

async function save() {
  if (saving.value || downloading.value || !(await validateAndFocus(formRef.value)) || saving.value) return
  if (form.jdbc_driver_id && selectedDriver.value?.status !== 'installed') {
    void showAlert(tr('database.databasesView.qingXianXiaZaiBingXiaoXuanQuDong'), tr('database.databasesView.cannotSaveConnection'))
    return
  }
  const trigger = document.activeElement
  let failure = ''
  saving.value = true
  try {
    const input = { ...form }
    if (editing.value && !input.password) delete input.password
    await databaseApi.save(editing.value, input)
    form.password = ''
    dialog.value = false
    await load()
  } catch (error) {
    failure = formError(error)
  } finally {
    saving.value = false
  }
  if (failure) {
    await nextTick()
    if (dialog.value && trigger instanceof HTMLElement && trigger.isConnected && document.activeElement === document.body) {
      trigger.focus({ preventScroll: true })
    }
    void showAlert(failure, tr('database.databasesView.saveConnectionFailed', { name: form.name }))
  }
}

function closeTestDetails() {
  latestTest = undefined
  testDetails.value = undefined
}

function actionAnchor(id: string) {
  return collection.value?.querySelector<HTMLElement>(`[data-database-actions="${CSS.escape(id)}"]`)
}

async function menuVisibilityChanged(item: DatabaseConnection, open: boolean) {
  if (open) {
    closeTestDetails()
    return
  }
  if (latestTest !== item) return
  await nextTick()
  if (latestTest === item) actionAnchor(item.id)?.querySelector('button')?.focus({ preventScroll: true })
}

function dismissOutside(event: Event) {
  const target = event.target
  if (!latestTest || !(target instanceof Element) || target.closest('.database-test-popover')) return
  if (target.closest<HTMLElement>('[data-database-actions]')?.dataset.databaseActions === latestTest.id) return
  closeTestDetails()
}

function dismissOnKey(event: KeyboardEvent) {
  if (event.key === 'Escape' || event.key === 'Tab') closeTestDetails()
}

async function test(item: DatabaseConnection) {
  if (testing.has(item.id)) return
  closeTestDetails()
  latestTest = item
  const revision = listRevision
  const current = () => revision === listRevision && admin.value && filtered.value.includes(item)
  testResult.clear(item.id)
  testing.set(item.id, revision)
  try {
    const result = await databaseApi.test(item.id)
    if (!current()) return
    testResult.mark(item.id)
    // An earlier request can confirm its own row without taking over the open result.
    if (latestTest !== item) return
    const anchor = actionAnchor(item.id)
    if (anchor) testDetails.value = { item, anchor, serverVersion: result?.server_version?.trim() }
  } catch (cause) {
    if (current()) void showAlert(formError(cause, ''), tr('database.databasesView.connectionTestFailed', { name: item.name }))
  } finally {
    if (testing.get(item.id) === revision) testing.delete(item.id)
  }
}

async function remove(item: DatabaseConnection) {
  try {
    await confirmDialog(
      tr('database.databasesView.deleteConnectionExecuteJiLuHuiJiangShiXiao', { name: item.name }),
      tr('database.databasesView.deleteDatabaseConnection'),
      { type: 'warning', tone: 'danger', confirmButtonText: tr('database.databasesView.delete'), cancelButtonText: tr('database.databasesView.cancel') },
    )
  } catch {
    return
  }
  try {
    await databaseApi.remove(item.id)
    await load()
  } catch (cause) {
    void showAlert(formError(cause, tr('database.databasesView.deleteResultWeiConfirmQingRefreshListHeShi')), tr('database.databasesView.deleteConnection', { name: item.name }))
  }
}

async function grant(item: DatabaseConnection) {
  const revision = ++grantRevision
  grantTarget.value = item
  const current = () => revision === grantRevision && grantTarget.value?.id === item.id
  grantsLoading.value = true
  grantsReady.value = false
  grantsError.value = ''
  users.value = []
  for (const id of Object.keys(levels)) delete levels[id]
  savedLevels.value = {}
  try {
    const [allUsers, grants] = await Promise.all([
      userApi.list(),
      databaseApi.grants(item.id),
    ])
    if (!current()) return
    users.value = allUsers.filter((entry) => entry.role === 'user')
    for (const entry of users.value) levels[entry.id] = 'none'
    for (const entry of grants)
      levels[entry.user_id] = entry.access
    savedLevels.value = { ...levels }
    grantsReady.value = true
  } catch {
    if (current()) grantsError.value = tr('database.databasesView.databaseGrantLoadFailed')
  } finally {
    if (current()) grantsLoading.value = false
  }
}

async function saveGrants() {
  if (!grantTarget.value || !grantsReady.value || !grantEdits.value.length || saving.value) return
  saving.value = true
  try {
    await databaseApi.patchGrants(grantTarget.value.id, grantEdits.value)
    grantTarget.value = undefined
  } catch (error) {
    grantsError.value = formError(error)
  } finally {
    saving.value = false
  }
}

watch([search, admin], closeTestDetails)

onMounted(() => {
  void load()
  document.addEventListener('pointerdown', dismissOutside, true)
  document.addEventListener('keydown', dismissOnKey, true)
})
onBeforeUnmount(() => {
  listRevision++
  closeTestDetails()
  document.removeEventListener('pointerdown', dismissOutside, true)
  document.removeEventListener('keydown', dismissOnKey, true)
})
</script>

<template>
  <section>
    <div ref="collection" class="oc-collection">
      <div class="oc-toolbar oc-list-toolbar">
        <el-input
          v-model="search"
          class="oc-search"
          :placeholder="tr('database.databasesView.searchNameAddressHuoDatabase')"
          clearable
        >
          <template #prefix><AppIcon name="search" :size="16" /></template>
        </el-input>
        <span class="oc-count">{{ !loading && !failed ? tr('database.databasesView.geConnection', { count: filtered.length }) : '' }}</span>
        <el-button :loading="loading" :disabled="savingOrder" @click="load">{{ tr('database.databasesView.refresh') }}</el-button>
      </div>
      <CollectionState :loading="loading" :error="failed ? tr('database.databasesView.databaseConnectionLoadFailed') : ''" :count="filtered.length" :searching="!!search" :empty-text="tr('database.databasesView.zanWuKeFangWenDeDatabaseConnection')" @retry="load" @clear="search = ''">
        <el-table class="oc-list-surface"
          v-responsive-table
          v-loading="loading"
          :data="filtered"
          row-key="id"
          :empty-text="tr('database.databasesView.zanWuKeFangWenDeDatabaseConnection')"
        >
          <el-table-column class-name="oc-mobile-primary" prop="name" :label="tr('database.databasesView.connectionName')" :min-width="canOrder ? 190 : 170">
            <template #default="{ row }">
              <div class="oc-cell-identity">
                <AssetOrderHandle v-if="canOrder" :name="row.name" v-bind="handleProps(row.id)" />
                <DatabaseEngineIcon :engine="row.engine" />
                <span class="database-row-name" :title="row.name">{{ row.name }}</span>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="tr('database.databasesView.type')" width="130">
            <template #default="{ row }">{{
              databaseEngineLabel(row.engine)
            }}</template>
          </el-table-column>
          <el-table-column class-name="oc-mobile-full" :label="tr('database.databasesView.address')" min-width="180" show-overflow-tooltip>
            <template #default="{ row }"
              >{{ row.address }}:{{ row.port }}</template
            >
          </el-table-column>
          <el-table-column prop="database" :label="tr('database.databasesView.database')" min-width="130" show-overflow-tooltip />
          <el-table-column prop="username" :label="tr('database.databasesView.connectionZhangHao')" min-width="110" show-overflow-tooltip />
          <el-table-column :label="tr('database.databasesView.permission')" width="150">
            <template #default="{ row }">{{ databaseAccessLabel(row.access) }}</template>
          </el-table-column>
          <el-table-column :label="tr('database.databasesView.actions')" width="170" align="right" fixed="right" class-name="oc-actions">
            <template #default="{ row }">
              <span v-if="row.jdbc_driver_id && row.sql_capability === 'unavailable'" class="driver-unavailable">{{ tr('database.databasesView.zanBuKeExecute') }}</span>
              <ConsoleContextLink v-else class="open-workspace" :to="`/workspace/database/${row.id}`">
                {{ tr('database.databasesView.workspace') }}
              </ConsoleContextLink>
              <AppDropdown
                v-if="admin"
                :disabled="testing.has(row.id)"
                :data-database-actions="row.id"
                @visible-change="(open: boolean) => menuVisibilityChanged(row, open)"
                @command="
                  (command: string) => {
                    if (command === 'edit') edit(row)
                    if (command === 'test') test(row)
                    if (command === 'grant') grant(row)
                    if (command === 'remove') remove(row)
                  }
                "
              >
                <template #trigger="{ trigger }">
                  <el-button v-bind="trigger"
                    text
                    class="connection-actions"
                    :aria-label="testing.has(row.id) ? tr('database.databasesView.ongoingCeShi', { name: row.name }) : tr('database.databasesView.gengDuoAction', { name: row.name })"
                    :aria-describedby="testDetails?.item.id === row.id ? 'database-test-details' : undefined"
                    :aria-busy="testing.has(row.id)"
                    :aria-disabled="testing.has(row.id)"
                  >
                    <AppIcon v-if="testing.has(row.id)" name="refresh" class="connection-testing" :size="18" />
                    <AppIcon v-else-if="testDetails?.item.id === row.id || testResult.confirmed.has(row.id)" name="check" class="connection-success" :size="18" />
                    <AppIcon v-else name="more" :size="18" />
                  </el-button>
                </template>
                <AppDropdownItem command="edit">{{ tr('database.databasesView.editConnection') }}</AppDropdownItem>
                <AppDropdownItem v-if="!row.jdbc_driver_id || row.sql_capability === 'manual' || row.sql_capability === 'full'" command="test">{{ tr('database.databasesView.testConnection') }}</AppDropdownItem>
                <AppDropdownItem command="grant">{{ tr('database.databasesView.grant') }}</AppDropdownItem>
                <AppDropdownItem command="remove" class="oc-action-danger" divided
                  >{{ tr('database.databasesView.delete') }}</AppDropdownItem
                >
              </AppDropdown>
              <span class="oc-visually-hidden" role="status" aria-atomic="true">
                {{ testDetails?.item.id === row.id || testResult.confirmed.has(row.id) ? tr('database.databasesView.connectionTestPassed', { name: row.name }) : '' }}
                {{ testDetails && testDetails.item.id === row.id && testDetails.serverVersion ? tr('database.databasesView.serverVersion', { version: testDetails.serverVersion }) : '' }}
              </span>
            </template>
          </el-table-column>
        </el-table>
      </CollectionState>
    </div>

    <el-popover
      v-if="testDetails"
      :visible="true"
      :virtual-ref="testDetails.anchor"
      virtual-triggering
      placement="bottom-end"
      :fallback-placements="['top-end', 'bottom-start', 'top-start']"
      :tabindex="-1"
      :width="236"
      popper-class="database-test-popover"
    >
      <div id="database-test-details" class="connection-details">
        <strong>{{ tr('database.databasesView.connectionSuccess') }}</strong>
        <dl>
          <dt>{{ tr('database.databasesView.type') }}</dt>
          <dd>{{ databaseEngineLabel(testDetails.item.engine) }}</dd>
          <template v-if="testDetails.serverVersion">
            <dt>{{ tr('database.databasesView.version2') }}</dt>
            <dd>{{ testDetails.serverVersion }}</dd>
          </template>
          <template v-if="testDetails.item.database">
            <dt>{{ testDetails.item.engine === 'oracle' ? tr('database.databasesView.fuWuMing') : tr('database.databasesView.database') }}</dt>
            <dd>{{ testDetails.item.database }}</dd>
          </template>
        </dl>
      </div>
    </el-popover>

    <FormDialog
      v-model="dialog"
      :title="editing ? tr('database.databasesView.editDatabaseConnection') : tr('database.databasesView.xinJianDatabaseConnection')"
      width="620px"
      :dirty="draft.dirty.value"
      :busy="saving || downloading"
      @closed="form.password = ''"
    >
      <el-form ref="formRef" :model="form" :rules="rules" :disabled="saving || downloading" label-position="top" @submit.prevent="save">
        <el-form-item :label="tr('database.databasesView.connectionName')" prop="name"
          ><el-input v-model="form.name" maxlength="120"
        /></el-form-item>
        <div class="oc-form-grid">
          <el-form-item :label="tr('database.databasesView.databaseType')">
            <el-select v-model="form.engine" @change="changeEngine">
              <el-option label="PostgreSQL" value="postgres" />
              <el-option label="MySQL" value="mysql" />
              <el-option label="MariaDB" value="mariadb" />
              <el-option label="Oracle" value="oracle" />
            </el-select>
          </el-form-item>
          <el-form-item :label="tr('database.databasesView.databaseQuDong')">
            <div class="driver-selection">
              <el-select v-model="driverSelection" :loading="driversLoading">
                <el-option :label="tr('database.databasesView.neiZhiQuDong')" value="builtin" />
                <el-option
                  v-for="driver in engineDrivers"
                  :key="driver.id"
                  :value="driver.id"
                  :label="`JDBC ${driver.version} · ${driver.status === 'installed' ? tr('database.databasesView.yiXiaZai') : driver.status === 'damaged' ? tr('database.databasesView.xiaoYanFailed') : tr('database.databasesView.weiXiaZai')}`"
                />
              </el-select>
              <el-button v-if="selectedDriver && selectedDriver.status !== 'installed'"
                :disabled="!selectedDriver.can_download" :loading="downloading" @click="downloadDriver">
                {{ selectedDriver.status === 'damaged' ? tr('database.databasesView.againXiaZai') : tr('database.databasesView.xiaZaiQuDong') }}
              </el-button>
            </div>
            <div v-if="driversError" class="driver-feedback" role="alert">
              <span>{{ driversError }}</span><el-button link type="primary" @click="loadDrivers">{{ tr('database.databasesView.retry') }}</el-button>
            </div>
            <div v-else-if="selectedDriver && !selectedDriver.can_download" class="driver-feedback">{{ tr('database.databasesView.manageDuanNotYetConfigQuDongSaveDirectory') }}</div>
            <div v-else-if="selectedDriver?.status === 'installed' && !selectedDriver.executable" class="driver-feedback">{{ tr('database.databasesView.keXiaZaiBingSaveQuBuKeExecute') }}</div>
          </el-form-item>
          <el-form-item v-if="form.engine === 'oracle'" :label="tr('database.databasesView.oracleConnectionFangShi')">
            <span>{{ tr('database.databasesView.thinWuXuBenDeKeHuDuan') }}</span>
          </el-form-item>
          <el-form-item :label="tr('database.databasesView.address')" prop="address"
            ><el-input v-model="form.address" :placeholder="tr('database.databasesView.databaseYuMingHuoIp')"
          />
            <span v-if="usesGateway(form.gateway)" class="oc-help">{{ tr('database.databasesView.tianXieWangGuanKeFangMuBiaoIp') }}</span>
          </el-form-item>
          <el-form-item :label="tr('database.databasesView.duanKou')" prop="port"
            ><el-input-number v-model="form.port" :min="1" :max="65535" :controls="false"
          /></el-form-item>
          <el-form-item :label="form.engine === 'oracle' ? tr('database.databasesView.fuWuMing') : tr('database.databasesView.database')" prop="database"
            ><el-input v-model="form.database"
          /></el-form-item>
          <el-form-item :label="tr('database.databasesView.zhangHao')" prop="username"
            ><el-input v-model="form.username" autocomplete="off"
          /></el-form-item>
        </div>
        <div class="oc-form-grid">
          <el-form-item label="TLS">
            <el-radio-group v-model="form.tls_mode" class="tls-options">
              <el-radio value="verify-full">{{ tr('database.databasesView.verifyZhengShuYuHostMing') }}</el-radio>
              <el-radio value="require">{{ tr('database.databasesView.jiaMiDanBuVerifyZhengShu') }}</el-radio>
              <el-radio value="disable">{{ tr('database.databasesView.jinYongMingWenConnection') }}</el-radio>
            </el-radio-group>
          </el-form-item>
          <GatewaySelector v-model="form.gateway" />
        </div>
        <el-form-item :label="editing ? tr('database.databasesView.xinMiMaLiuKongBaoYuanMiMa') : tr('database.databasesView.password')">
          <el-input
            v-model="form.password"
            type="password"
            show-password
            autocomplete="new-password"
          />
        </el-form-item>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="saving || downloading" @click="close">{{ tr('database.databasesView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :disabled="downloading" :loading="saving" :aria-busy="saving" @click="save"
          >{{ tr('database.databasesView.saveConnection') }}</el-button
        >
      </template>
    </FormDialog>

    <FormDialog
      :model-value="!!grantTarget"
      :title="tr('database.databasesView.databaseGrant', { name: grantTarget?.name ?? '' })"
      width="650px"
      :dirty="grantEdits.length > 0"
      :busy="saving"
      @update:model-value="!$event && (grantTarget = undefined)"
    >
      <el-alert v-if="grantsReady && grantsError" :title="grantsError" type="error" :closable="false" class="oc-form-error" />
      <p v-if="grantTarget?.engine === 'oracle'" class="database-grant-note">{{ tr('database.databasesView.oracleAccessNote') }}</p>
      <CollectionState :loading="grantsLoading" :error="!grantsReady ? grantsError : ''" :count="users.length" :empty-text="tr('database.databasesView.zanWuPuTongUser')" @retry="grantTarget && grant(grantTarget)">
        <el-table v-responsive-table class="oc-list-surface" v-loading="grantsLoading" :data="users" :empty-text="tr('database.databasesView.zanWuPuTongUser')">
          <el-table-column class-name="oc-mobile-primary" prop="username" :label="tr('database.databasesView.user')" min-width="160" show-overflow-tooltip />
          <el-table-column class-name="oc-mobile-full" :label="tr('database.databasesView.databasePermissions')" min-width="360">
            <template #default="{ row }">
              <DatabaseGrantControl
                v-if="grantTarget"
                v-model="levels[row.id]"
                :engine="grantTarget.engine"
                :disabled="saving"
                :aria-label="tr('database.databasesView.databasePermission', { username: row.username })"
              />
            </template>
          </el-table-column>
        </el-table>
      </CollectionState>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('database.databasesView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :disabled="!grantsReady || !grantEdits.length" :loading="saving" :aria-busy="saving" @click="saveGrants"
          >{{ tr('database.databasesView.saveGrant') }}</el-button
        >
      </template>
    </FormDialog>
  </section>
</template>

<style scoped>
:global(.database-test-popover.el-popover) {
  max-width: calc(100vw - 24px);
}
:global(.database-test-popover[data-popper-reference-hidden="true"]) {
  visibility: hidden;
}
.connection-details strong {
  color: var(--oc-text);
  font-size: 14px;
}
.connection-details dl {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: 4px 12px;
  margin: 8px 0 0;
  font-size: 13px;
}
.connection-details dt {
  color: var(--oc-muted);
}
.connection-details dd {
  margin: 0;
  color: var(--oc-text);
  overflow-wrap: anywhere;
}
.connection-success {
  color: var(--oc-success);
}
.el-button.connection-actions:focus-visible {
  outline-offset: -2px;
}

@media (prefers-reduced-motion: no-preference) {
  .connection-testing {
    animation: connection-test 1s linear infinite;
  }

  @keyframes connection-test {
    to { transform: rotate(360deg); }
  }
}

.driver-selection {
  display: flex;
  gap: 8px;
  width: 100%;
}

.driver-selection .el-select {
  flex: 1;
  min-width: 0;
}

.driver-feedback {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  margin-top: 6px;
  color: var(--oc-muted);
  font-size: 12px;
  line-height: 1.5;
}

.database-row-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.driver-unavailable {
  color: var(--oc-muted);
  margin-right: 8px;
}

.tls-options {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
}

.open-workspace {
  color: var(--oc-primary);
  text-decoration: none;
  margin-right: 8px;
  font-size: 13px;
}

.database-grant-note {
  margin: 0 0 12px;
  color: var(--oc-muted);
}

@media (max-width: 760px) {
  .open-workspace {
    display: inline-flex;
    align-items: center;
    min-height: 44px;
  }
}
</style>
