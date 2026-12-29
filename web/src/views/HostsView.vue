<script setup lang="ts">
import { isAxiosError } from 'axios'
import { locale, tr } from '@/i18n'
import { useListTable } from '@/composables/useListTable'
import { useReveal } from '@/directives/reveal'
import { computed, onMounted, onBeforeUnmount, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import type { FormInstance } from 'element-plus'
import { confirmDialog, useAlertDialog } from '@/utils/dialogs'
import { desktopApi, type DesktopConnection } from '@/apis/desktops'
import { hostApi } from '@/apis/hosts'
import { databaseApi } from '@/apis/databases'
import { sshApi, type SSHConnection } from '@/apis/ssh'
import { userApi } from '@/apis/users'
import {
  assetApi,
  groupTree,
  type AssetGroup,
  type AssetGrantRow,
  type AssetGatewayDependency,
  type GroupNode,
} from '@/apis/assets'
import type { Host } from '@/apis/types'
import * as consoleRuntime from '@/consoleRuntime'
import { useAuth } from '@/stores/auth'
import { rdpWorkspaceURL, sessionIcons, vncWorkspaceURL, workspaceURL } from '@/workspace'
import AppIcon from '@/components/AppIcon.vue'
import HostIcon from '@/components/HostIcon.vue'
import AppDropdown from '@/components/AppDropdown.vue'
import AppDropdownItem from '@/components/AppDropdownItem.vue'
import HostAlertSettings from '@/components/HostAlertSettings.vue'
import { alertTime } from '@/alertPresentation'
import AssetEditor from '@/components/AssetEditor.vue'
import FormDialog from '@/components/FormDialog.vue'
import AssetOrderHandle from '@/components/AssetOrderHandle.vue'
import { useAssetOrder } from '@/composables/useAssetOrder'
import CollectionState from '@/components/CollectionState.vue'
import ResourceSelect from '@/components/ResourceSelect.vue'
import { canDiscard, formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'

useListTable('listTable')

const { user } = useAuth()
const router = useRouter()
const admin = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
const removingHost = ref<string>()
const showAlert = useAlertDialog()
const hosts = ref<Host[]>([])
const alertHost = ref<Host>()
const alertOpen = ref(false)
const clock = ref(Date.now())
const maintenanceTimer = window.setInterval(() => { clock.value = Date.now() }, 1000)
onBeforeUnmount(() => window.clearInterval(maintenanceTimer))
const underMaintenance = (host: Host) => Boolean(host.maintenance_ends_at && Date.parse(host.maintenance_ends_at) > clock.value)
const hostConnections = ref<Record<string, SSHConnection[]>>({})
const groups = ref<AssetGroup[]>([])
const search = ref('')
const treeSearch = ref('')
const groupsExpanded = ref(false)
const selected = ref('all')
const displayedGroup = ref(selected.value)
const { vReveal, fadeOut, cancelFade } = useReveal()
const loading = ref(true)
const failed = ref(false)
const editing = ref(false)
const target = ref<Host>()
const moveOpen = ref(false)
const moveHost = ref<Host>()
const moveGroupID = ref('ungrouped')
const moveBusy = ref(false)
const moveError = ref('')
const groupDialog = ref(false)
const saving = ref(false)
const groupID = ref<string>()
const groupRef = ref<FormInstance>()
const groupError = ref('')
const grantsError = ref('')
const grantsLoading = ref(false)
const groupForm = reactive({ name: '', parent_id: null as string | null })
const groupDraft = useDraft(() => groupForm)
const connecting = ref(false)
const connectError = ref('')
const connectLoading = ref(false)
const connectHost = ref<Host>()
const sshChoices = ref<SSHConnection[]>([])
const desktopChoices = ref<DesktopConnection[]>([])
const granting = ref(false)
const grantsReady = ref(false)
const grantRows = ref<AssetGrantRow[]>([])
const grantUser = ref('')
const grantSSHChoices = ref<SSHConnection[]>([])
const grantDesktops = ref<DesktopConnection[]>([])
const grantForm = reactive({ visible: true, agent_terminal: false, ssh_connection_ids: [] as string[], vnc_connection_ids: [] as string[], rdp_connection_ids: [] as string[], docker_view: false, docker_logs: false, docker_control: false })
const selectedGrant = computed(() => grantRows.value.find(row => row.id === grantUser.value))
const revokesAccess = computed(() => {
  const previous = selectedGrant.value
  return previous?.visible && (!grantForm.visible || (Object.keys(grantForm) as (keyof typeof grantForm)[])
    .some(key => previous[key] && !grantForm[key]) ||
    (['ssh_connection_ids', 'rdp_connection_ids', 'vnc_connection_ids'] as const).some(key =>
      previous[key].some(id => !grantForm[key].includes(id))))
})
const grantDraft = useDraft(() => grantForm)
const tree = computed(() => groupTree(groups.value))
const moveChoices = computed(() => [
  { id: 'ungrouped', name: tr('assets.hostsView.ungrouped'), children: [] },
  ...tree.value,
])
const canMove = computed(() =>
  !!moveHost.value && moveGroupID.value !== (moveHost.value.group_id ?? 'ungrouped'),
)
const groupNames = computed(() => new Map(groups.value.map((group) => [group.id, group.name])))
const selectedGroup = computed(() => groups.value.find((group) => group.id === selected.value))
const title = computed(() =>
  displayedGroup.value === 'all'
    ? tr('assets.hostsView.quanBuAsset')
    : displayedGroup.value === 'ungrouped'
      ? tr('assets.hostsView.ungrouped')
      : (groupNames.value.get(displayedGroup.value) ?? tr('assets.hostsView.quanBuAsset')),
)

async function selectGroup(id: string) {
  if (id === selected.value) return
  selected.value = id
  if (id === displayedGroup.value) return cancelFade()
  if (await fadeOut()) displayedGroup.value = id
}

function descendants(id: string): Set<string> {
  const result = new Set([id])
  for (const group of groups.value) {
    if (group.parent_id === id) for (const child of descendants(group.id)) result.add(child)
  }
  return result
}

const filtered = computed(() => {
  const ids = descendants(displayedGroup.value)
  const query = search.value.toLowerCase()
  return hosts.value.filter((host) => {
    const inGroup =
      displayedGroup.value === 'all' ||
      (displayedGroup.value === 'ungrouped' ? !host.group_id : !!host.group_id && ids.has(host.group_id))
    return (
      inGroup && `${host.name} ${host.address} ${host.description}`.toLowerCase().includes(query)
    )
  })
})

const { enabled: canOrder, saving: savingOrder, handleProps } = useAssetOrder(
  'hosts', hosts, filtered, row => row.host_id, loading, refresh,
)

function count(id: string): number {
  const ids = descendants(id)
  return hosts.value.filter((host) => !!host.group_id && ids.has(host.group_id)).length
}

function matchingTree(nodes: GroupNode[]): GroupNode[] {
  const query = treeSearch.value.toLowerCase()
  return nodes.flatMap((node) => {
    const children = matchingTree(node.children)
    return node.name.toLowerCase().includes(query)
      ? [node]
      : children.length
        ? [{ ...node, children }]
        : []
  })
}
const visibleTree = computed(() => matchingTree(tree.value))

onMounted(async () => {
  const entry = router.currentRoute.value
  const actor = user.value?.id
  await refresh()
  if (entry.path !== '/assets' || admin.value || hosts.value.length || failed.value || router.currentRoute.value !== entry) {
    return
  }
  loading.value = true
  try {
    // Only the general entry can switch tabs. An explicit host link stays there.
    const databases = await databaseApi.list()
    if (databases.length && router.currentRoute.value === entry && user.value?.id === actor) {
      await router.replace({ name: 'databases', query: entry.query, hash: entry.hash })
    }
  } catch {
    // The host list loaded successfully even if database discovery is unavailable.
  } finally {
    loading.value = false
  }
})
async function refresh() {
  loading.value = true
  failed.value = false
  try {
    const [assets, categories] = await Promise.all([hostApi.list(), assetApi.groups()])
    hosts.value = assets
    groups.value = categories
    const results = await Promise.allSettled(
      assets
        .filter((host) => host.can_ssh_terminal && host.ssh_count > 0)
        .map(async (host) => {
          const result = await sshApi.list(host.host_id)
          return [host.host_id, result.connections] as const
        }),
    )
    hostConnections.value = {}
    for (const result of results)
      if (result.status === 'fulfilled') hostConnections.value[result.value[0]] = result.value[1]
    if (target.value) target.value = assets.find((host) => host.host_id === target.value?.host_id)
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

function edit(host?: Host) {
  target.value = host
  editing.value = true
}

defineExpose({ openCreate: edit })

function groupPath(id: string): AssetGroup[] {
  const path: AssetGroup[] = []
  let group = groups.value.find(item => item.id === id)
  while (group) {
    path.unshift(group)
    const parentID = group.parent_id
    group = groups.value.find(item => item.id === parentID)
  }
  return path
}

const parentChoices = computed(() => {
  const moving = groupID.value ? descendants(groupID.value) : new Set<string>()
  const rootDepth = groupID.value ? groupPath(groupID.value).length : 0
  const height = Math.max(1, ...Array.from(moving, id => groupPath(id).length - rootDepth + 1))
  return groupTree(groups.value.filter(group => !moving.has(group.id) && groupPath(group.id).length + height <= 3))
})
const groupOccupied = computed(() => !!selectedGroup.value && (
  groups.value.some(group => group.parent_id === selected.value) || count(selected.value) > 0
))

function canConnect(host: Host): boolean {
  return host.can_rdp || host.can_vnc || (host.can_ssh_terminal && host.ssh_count > 0) ||
    (!!host.agent_id && host.online && host.can_agent_terminal)
}

function newGroup(group?: AssetGroup) {
  groupID.value = group?.id
  groupForm.name = group?.name ?? ''
  groupForm.parent_id = group ? group.parent_id : (groupPath(selected.value).length < 3 ? selectedGroup.value?.id ?? null : null)
  groupError.value = ''
  groupDraft.capture()
  groupDialog.value = true
}

async function saveGroup() {
  if (saving.value || !(await validateAndFocus(groupRef.value)) || saving.value) return
  groupError.value = ''
  saving.value = true
  try {
    await assetApi.saveGroup(groupID.value, { ...groupForm })
    groupDialog.value = false
    await refresh()
  } catch (error) {
    groupError.value = formError(error)
  } finally {
    saving.value = false
  }
}

async function deleteGroup() {
  const group = selectedGroup.value
  if (!group || groupOccupied.value) return
  const confirmed = await confirmDialog(
    groupPath(group.id).map(item => item.name).join(' / '),
    tr('assets.hostsView.deleteFenZu', { name: group.name }),
    {
      type: 'warning',
      tone: 'danger',
      confirmButtonText: tr('assets.hostsView.delete'),
      cancelButtonText: tr('assets.hostsView.cancel'),
    },
  ).then(
    () => true,
    () => false,
  )
  if (!confirmed) return
  try {
    await assetApi.deleteGroup(group.id)
    await selectGroup('all')
    await refresh()
  } catch (cause) {
    void showAlert(formError(cause, tr('assets.hostsView.deleteResultWeiConfirmQingRefreshZuHeShi')), tr('assets.hostsView.deleteFenZuName', { name: group.name }))
  }
}

async function removeHost(host: Host) {
  if (removingHost.value) return
  removingHost.value = host.host_id
  const title = tr('assets.hostsView.removeAssetTitle', { name: host.name })
  try {
    const confirmed = await confirmDialog(tr('assets.hostsView.removeAssetConfirm'), title, {
      tone: 'danger',
      confirmButtonText: tr('assets.hostsView.removeAsset'),
      cancelButtonText: tr('assets.hostsView.cancel'),
    }).then(() => true, () => false)
    if (!confirmed) return
    await assetApi.removeHost(host.host_id)
    await refresh()
  } catch (cause) {
    const data = isAxiosError<{ code?: string; dependencies?: AssetGatewayDependency[] }>(cause) ? cause.response?.data : undefined
    const resultTitle = `${tr('assets.hostsView.removeAsset')} · ${host.name}`
    if (data?.code === 'asset_gateway_in_use' && data.dependencies?.length) {
      const dependencies = data.dependencies.map(({ kind, name, connection }) => {
        const label = kind === 'database' ? tr('assets.hostsView.databaseGatewayDependency') : kind.toUpperCase()
        return [label, name, connection].filter(Boolean).join(' · ')
      })
      void showAlert([tr('assets.hostsView.activeGatewayDependencies'), ...dependencies].join('\n'), resultTitle)
    } else {
      void showAlert(formError(cause, tr('assets.hostsView.removeAssetUnconfirmed')), resultTitle)
    }
  } finally {
    removingHost.value = undefined
  }
}

async function access(host: Host) {
  if (!canConnect(host)) return
  connectHost.value = host
  const choices = hostConnections.value[host.host_id]
  if (!host.agent_id && !host.can_rdp && !host.can_vnc && choices?.length === 1) {
    await consoleRuntime.openConsoleContext(router, workspaceURL(host.host_id, choices[0]!.id))
    return
  }
  if (
    host.agent_id &&
    host.online &&
    host.can_agent_terminal &&
    !host.can_vnc &&
    !host.can_rdp &&
    (!host.can_ssh_terminal || host.ssh_count === 0)
  ) {
    await consoleRuntime.openConsoleContext(router, workspaceURL(host.host_id))
    return
  }
  connecting.value = true
  sshChoices.value = []
  desktopChoices.value = []
  connectLoading.value = true
  connectError.value = ''
  try {
    const [ssh, desktops] = await Promise.all([
      host.can_ssh_terminal ? sshApi.list(host.host_id) : null,
      host.can_rdp || host.can_vnc ? desktopApi.list(host.host_id) : [],
    ])
    sshChoices.value = ssh?.connections ?? []
    desktopChoices.value = desktops
  } catch {
    connectError.value = tr('assets.hostsView.connectionListLoadFailed')
  } finally {
    connectLoading.value = false
  }
}

function manageAsset(host: Host, action: string) {
  if (action === 'alerts') { alertHost.value = host; alertOpen.value = true }
  else if (action === 'edit') edit(host)
  else if (action === 'remove') void removeHost(host)
  else if (action === 'move') {
    moveHost.value = host
    moveGroupID.value = host.group_id ?? 'ungrouped'
    moveError.value = ''
    moveOpen.value = true
  }
  else if (action === 'grant') void openGrants(host)
}

async function saveMove() {
  const host = moveHost.value
  if (!host || !admin.value || !canMove.value || moveBusy.value) return
  const groupID = moveGroupID.value === 'ungrouped' ? null : moveGroupID.value
  moveBusy.value = true
  moveError.value = ''
  try {
    await assetApi.moveHost(host.host_id, groupID)
    const current = hosts.value.find(item => item.host_id === host.host_id)
    if (current) current.group_id = groupID
    moveOpen.value = false
  } catch (cause) {
    moveError.value = formError(cause)
  } finally {
    moveBusy.value = false
  }
}

async function openGrants(host: Host) {
  target.value = host
  grantsReady.value = false
  grantRows.value = []
  grantUser.value = ''
  grantSSHChoices.value = []
  grantDesktops.value = []
  granting.value = true
  grantsLoading.value = true
  grantsError.value = ''
  Object.assign(grantForm, { visible: true, agent_terminal: false, ssh_connection_ids: [] as string[], vnc_connection_ids: [] as string[], rdp_connection_ids: [] as string[], docker_view: false, docker_logs: false, docker_control: false })
  grantDraft.capture()
  try {
    const [allUsers, ssh, desktops] = await Promise.all([userApi.list(), host.ssh_count ? sshApi.list(host.host_id) : null, desktopApi.list(host.host_id)])
    grantDesktops.value = desktops
    grantSSHChoices.value = ssh?.connections ?? []
    const users = allUsers.filter((item) => item.role === 'user')
    grantRows.value = await Promise.all(
      users.map(async (item) => {
        const grant = (await userApi.grants(item.id)).find(
          (entry) => entry.host_id === host.host_id,
        )
        return {
          ...item,
          visible: !!grant,
          agent_terminal: grant?.agent_terminal ?? false,
          ssh_connection_ids: grant?.ssh_connection_ids ?? [],
          vnc_connection_ids: grant?.vnc_connection_ids ?? [],
          rdp_connection_ids: grant?.rdp_connection_ids ?? [],
          docker_view: grant?.docker_view ?? false,
          docker_logs: grant?.docker_logs ?? false,
          docker_control: grant?.docker_control ?? false,
        }
      }),
    )
    grantsReady.value = true
  } catch {
    grantsError.value = tr('assets.hostsView.assetGrantLoadFailed')
  } finally {
    grantsLoading.value = false
  }
}

async function selectGrant(id: string) {
  if (!(await canDiscard(!!grantUser.value && grantDraft.dirty.value, saving.value))) return
  grantUser.value = id
  const row = grantRows.value.find((item) => item.id === id)
  if (row)
    Object.assign(grantForm, {
      visible: row.visible,
      agent_terminal: row.agent_terminal,
      ssh_connection_ids: row.ssh_connection_ids,
      vnc_connection_ids: row.vnc_connection_ids,
      rdp_connection_ids: row.rdp_connection_ids,
      docker_view: row.docker_view,
      docker_logs: row.docker_logs,
      docker_control: row.docker_control,
    })
  grantDraft.capture()
}

async function saveGrant() {
  if (!target.value || !grantUser.value || saving.value) return
  saving.value = true
  try {
    await assetApi.setGrant(target.value.host_id, grantUser.value, { ...grantForm })
    const row = grantRows.value.find((item) => item.id === grantUser.value)
    if (row) Object.assign(row, grantForm)
    grantDraft.capture()
    grantsError.value = ''
  } catch (error) {
    grantsError.value = formError(error)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="asset-page">
    <div class="asset-layout oc-collection">
      <button
        class="group-toggle"
        :aria-expanded="groupsExpanded"
        aria-controls="asset-group-navigation"
        @click="groupsExpanded = !groupsExpanded"
      >
        <AppIcon name="folder" :size="17" />
        <span>{{ tr('assets.hostsView.fenZu', { title }) }}</span>
        <AppIcon name="chevronDown" :size="16" :class="{ 'group-toggle-open': groupsExpanded }" />
      </button>
      <aside id="asset-group-navigation" class="group-sidebar" :class="{ 'is-expanded': groupsExpanded }">
        <div class="group-heading">
          <strong>{{ tr('assets.hostsView.assetFenZu') }}</strong>
          <el-button
            v-if="admin"
            text
            circle
            :aria-label="tr('assets.hostsView.xinJianFenZu')"
            :title="tr('assets.hostsView.xinJianFenZu')"
            @click="newGroup()"
          >
            <AppIcon name="plus" :size="16" />
          </el-button>
        </div>
        <el-input v-model="treeSearch" :placeholder="tr('assets.hostsView.searchFenZu')" clearable size="small">
          <template #prefix><AppIcon name="search" :size="14" /></template>
        </el-input>
        <div class="group-navigation">
          <button
            :class="['group-link', { selected: selected === 'all' }]"
            @click="selectGroup('all')"
          >
            <AppIcon name="server" :size="16" />
            <span>{{ tr('assets.hostsView.quanBuAsset') }}</span>
            <span v-if="!loading && !failed" class="group-count">{{ hosts.length }}</span>
          </button>
          <button
            :class="['group-link', { selected: selected === 'ungrouped' }]"
            @click="selectGroup('ungrouped')"
          >
            <AppIcon name="folder" :size="16" />
            <span>{{ tr('assets.hostsView.ungrouped') }}</span>
            <span v-if="!loading && !failed" class="group-count">{{ hosts.filter((host) => !host.group_id).length }}</span>
          </button>
          <el-tree
            :data="visibleTree"
            node-key="id"
            :props="{ label: 'name' }"
            :current-node-key="selected"
            highlight-current
            default-expand-all
            :expand-on-click-node="false"
            @node-click="(node: AssetGroup) => selectGroup(node.id)"
          >
            <template #default="{ data }">
              <div class="group-node">
                <AppIcon name="folder" :size="15" />
                <span class="group-name" :title="data.name">{{ data.name }}</span>
                <span v-if="!loading && !failed" class="group-count">{{ count(data.id) }}</span>
              </div>
            </template>
          </el-tree>
        </div>
        <div v-if="admin && selectedGroup" class="group-actions">
          <el-button text size="small" @click="newGroup(selectedGroup)">{{ tr('assets.hostsView.editFenZu') }}</el-button>
          <el-tooltip
            :disabled="!groupOccupied"
            :content="tr('assets.hostsView.qingXianYiChuAssetHeZiFenZu')"
            :trigger="['hover', 'focus', 'click']"
            placement="top"
          >
            <el-button
              text
              type="danger"
              size="small"
              :class="{ 'is-disabled': groupOccupied }"
              :aria-disabled="groupOccupied || undefined"
              @click="deleteGroup"
            >{{ tr('assets.hostsView.delete') }}</el-button>
          </el-tooltip>
        </div>
      </aside>
      <div v-reveal:content.change="{ key: displayedGroup }" class="asset-content">
        <div class="oc-toolbar oc-list-toolbar">
          <strong class="table-heading">{{ title }}</strong>
          <el-input
            v-model="search"
            :aria-label="tr('assets.hostsView.searchAssetNameAddressHuoBeiZhu')"
            :placeholder="tr('assets.hostsView.searchAssetNameAddressHuoBeiZhu')"
            clearable
            class="oc-search"
          >
            <template #prefix><AppIcon name="search" :size="16" /></template>
          </el-input>
          <el-button :loading="loading" :disabled="savingOrder" :aria-label="tr('assets.hostsView.refresh')" @click="refresh">
            <template #icon>
              <AppIcon name="refresh" :size="15" />
            </template>
            {{ tr('assets.hostsView.refresh') }}
          </el-button>
        </div>
        <CollectionState :loading="loading" :error="failed ? tr('assets.hostsView.assetLoadFailed') : ''" :count="filtered.length" :searching="!!search" :empty-text="tr('assets.hostsView.currentFenZuZanWuKeJianAsset')" @retry="refresh" @clear="search = ''">
          <el-table ref="listTable" class="oc-list-surface host-table"
            v-responsive-table
            v-loading="loading"
            :data="filtered"
            :empty-text="tr('assets.hostsView.currentFenZuZanWuKeJianAsset')"
            row-key="host_id"
          >
            <el-table-column class-name="oc-mobile-primary" :label="tr('assets.hostsView.assetName')" :min-width="canOrder ? 235 : 215">
              <template #default="{ row }">
                <div class="oc-cell-identity">
                  <AssetOrderHandle v-if="canOrder" :name="row.name" v-bind="handleProps(row.host_id)" />
                  <HostIcon :icon-key="row.icon_key" framed />
                  <div class="asset-identity-text">
                    <span v-if="!canConnect(row)" class="asset-name">{{ row.name }}</span>
                    <button v-else class="asset-name" :title="row.name" @click="access(row)">{{ row.name }}</button>
                    <span v-if="underMaintenance(row)" class="asset-maintenance" :title="tr('assets.hostsView.weiHuZhi', { time: alertTime(row.maintenance_ends_at) })" :aria-label="tr('assets.hostsView.weiHuZhongZhi', { time: alertTime(row.maintenance_ends_at) })"><AppIcon name="pause" :size="12" />{{ tr('assets.hostsView.weiHuZhong') }}</span>
                    <span v-if="row.description" class="oc-cell-secondary" :title="row.description">{{ row.description }}</span>
                  </div>
                </div>
              </template>
            </el-table-column>
            <el-table-column :label="tr('assets.hostsView.address')" min-width="150" show-overflow-tooltip>
              <template #default="{ row }">
                <AppIcon class="field-icon" name="globe" :size="14" />
                <span class="mono">{{ row.address || hostConnections[row.host_id]?.[0]?.address || '—' }}</span>
              </template>
            </el-table-column>
            <el-table-column :label="tr('assets.hostsView.fenZu2')" min-width="110" show-overflow-tooltip>
              <template #default="{ row }">
                <AppIcon class="field-icon" name="folder" :size="14" />
                <span>{{ groupNames.get(row.group_id) || tr('assets.hostsView.ungrouped') }}</span>
              </template>
            </el-table-column>
            <el-table-column class-name="oc-mobile-full asset-connections" :label="tr('assets.hostsView.connectionFangShi')" min-width="205">
              <template #default="{ row }">
                <div class="connection-badges">
                  <span v-if="row.agent_id" class="connection-badge connection-badge-agent" :class="{ 'is-online': row.online }">
                    <span class="status-dot" :class="{ 'oc-status-ripple': row.online }" aria-hidden="true" />
                    <span>Agent {{ row.online ? tr('assets.hostsView.online') : tr('assets.hostsView.offline') }}</span>
                  </span>
                  <span v-if="row.ssh_count" class="connection-badge">SSH</span>
                  <span v-if="row.can_vnc" class="connection-badge">VNC</span>
                  <span v-if="row.can_rdp" class="connection-badge">RDP</span>
                  <span v-if="!row.agent_id && !row.ssh_count && !row.can_vnc && !row.can_rdp" class="oc-muted">{{ admin ? tr('assets.hostsView.daiConfig') : tr('assets.hostsView.wuAvailableConnection') }}</span>
                </div>
              </template>
            </el-table-column>
            <el-table-column
              :label="tr('assets.hostsView.actions')"
              :width="['zh-CN', 'zh-TW', 'ja-JP', 'ko-KR'].includes(locale) ? 140 : 240"
              fixed="right"
              class-name="oc-actions"
            >
              <template #default="{ row }">
                <el-button
                  class="asset-connection-action"
                  link
                  type="primary"
                  :disabled="!canConnect(row)"
                  @click="access(row)"
                >{{ tr('assets.hostsView.jieRu') }}</el-button>
                <el-button v-if="consoleRuntime.routeAvailability?.allows('machine-memories') !== false" link type="primary" @click="router.push(`/assets/${row.host_id}/memories`)">{{ tr('assets.hostsView.memory') }}</el-button>
                <AppDropdown
                  v-if="admin"
                  @command="(action: string) => manageAsset(row, action)"
                >
                  <template #trigger="{ trigger }">
                    <el-button v-bind="trigger" text circle :aria-label="tr('assets.hostsView.gengDuoAction', { name: row.name })">
                      <AppIcon name="more" :size="18" />
                    </el-button>
                  </template>
                  <AppDropdownItem command="edit">{{ tr('assets.hostsView.editAsset') }}</AppDropdownItem>
                  <AppDropdownItem command="move">{{ tr('assets.hostsView.moveToGroup') }}</AppDropdownItem>
                  <AppDropdownItem command="grant">{{ tr('assets.hostsView.configGrant') }}</AppDropdownItem>
                  <AppDropdownItem command="alerts">{{ tr('assets.hostsView.alertYuWeiHu') }}</AppDropdownItem>
                  <AppDropdownItem command="remove" divided class="oc-action-danger" :disabled="!!removingHost">
                    {{ tr('assets.hostsView.removeAsset') }}
                  </AppDropdownItem>
                </AppDropdown>
              </template>
            </el-table-column>
          </el-table>
        </CollectionState>
        <div v-if="!failed && !loading && (search || displayedGroup !== 'all')" class="table-footer">
          <span>{{ tr('assets.hostsView.taiAsset', { count: filtered.length }) }}</span>
        </div>
      </div>
    </div>
    <AssetEditor v-model="editing" :host="target" :groups="groups" @changed="refresh" />
    <FormDialog
      v-model="moveOpen"
      :title="tr('assets.hostsView.moveToGroup')"
      width="440px"
      :busy="moveBusy"
    >
      <el-alert v-if="moveError" :title="moveError" type="error" :closable="false" class="oc-form-error" />
      <el-form label-position="top" :disabled="moveBusy" @submit.prevent="saveMove">
        <el-form-item :label="tr('assets.hostsView.assetName')">
          <span>{{ moveHost?.name }}</span>
        </el-form-item>
        <el-form-item :label="tr('assets.assetEditor.suoShuFenZu')">
          <el-tree-select
            v-model="moveGroupID"
            class="oc-resource-select"
            popper-class="oc-resource-options oc-tree-options"
            :data="moveChoices"
            node-key="id"
            :props="{ label: 'name', value: 'id' }"
            check-strictly
            filterable
          />
        </el-form-item>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="moveBusy" @click="close">{{ tr('assets.hostsView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :loading="moveBusy" :aria-busy="moveBusy" :disabled="!canMove" @click="saveMove">
          {{ tr('assets.hostsView.save') }}
        </el-button>
      </template>
    </FormDialog>
    <FormDialog
      v-model="groupDialog"
      :title="groupID ? tr('assets.hostsView.editFenZu') : tr('assets.hostsView.xinJianFenZu')"
      width="440px"
      :dirty="groupDraft.dirty.value"
      :busy="saving"
    >
      <el-alert v-if="groupError" :title="groupError" type="error" :closable="false" class="oc-form-error" />
      <el-form ref="groupRef" :model="groupForm" :rules="{ name: [requiredText(() => tr('assets.hostsView.fenZuName'))] }" label-position="top" :disabled="saving">
        <el-form-item :label="tr('assets.hostsView.fenZuName')" prop="name">
          <el-input v-model="groupForm.name" maxlength="128" />
        </el-form-item>
        <el-form-item :label="groups.some(group => groupPath(group.id).length >= 3) ? tr('assets.hostsView.shangJiFenZuZuiDuoSanJi') : tr('assets.hostsView.shangJiFenZu')">
          <el-tree-select
            v-model="groupForm.parent_id"
            class="oc-resource-select"
            popper-class="oc-resource-options oc-tree-options"
            :data="parentChoices"
            node-key="id"
            :props="{ label: 'name', value: 'id' }"
            check-strictly
            clearable
            :placeholder="tr('assets.hostsView.dingJiFenZu')"
          />
        </el-form-item>
        <p v-if="groupID && (selectedGroup?.parent_id ?? null) !== (groupForm.parent_id ?? null)" class="oc-help">{{ tr('assets.hostsView.yiDongFenZuBuHuiBianAssetGrant') }}</p>
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('assets.hostsView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" @click="saveGroup">{{ tr('assets.hostsView.save') }}</el-button>
      </template>
    </FormDialog>
    <el-dialog v-model="connecting" :title="tr('assets.hostsView.jieRuName', { name: connectHost?.name ?? '' })" width="460px">
      <div v-if="connectError" class="oc-collection-state" role="alert">
        <p class="oc-state-error">{{ connectError }}</p>
        <el-button @click="connectHost && access(connectHost)">{{ tr('assets.hostsView.retry') }}</el-button>
      </div>
      <div v-else v-loading="connectLoading" class="access-choices">
        <a
          v-if="connectHost?.agent_id && connectHost.online && connectHost.can_agent_terminal"
          class="access-choice"
          :href="workspaceURL(connectHost.host_id)"
          target="_blank"
          rel="noopener"
          @click="connecting = false"
        >
          <span class="oc-cell-icon"><AppIcon :name="sessionIcons.Agent" /></span>
          <div>
            <strong>{{ tr('assets.hostsView.agentTerminal') }}</strong>
          </div>
          <span class="access-arrow">↗</span>
        </a>
        <a
          v-for="connection in sshChoices"
          :key="connection.id"
          class="access-choice"
          :href="workspaceURL(connectHost?.host_id, connection.id)"
          target="_blank"
          rel="noopener"
          @click="connecting = false"
        >
          <span class="oc-cell-icon"><AppIcon :name="sessionIcons.SSH" /></span>
          <div>
            <strong>{{ connection.name }}</strong>
            <span class="oc-cell-secondary">
              SSH · {{ connection.username }}@{{ connection.address }}:{{ connection.port }}
            </span>
          </div>
          <span class="access-arrow">↗</span>
        </a>
        <a
          v-for="desktop in desktopChoices"
          :key="`${desktop.protocol}:${desktop.id}`"
          class="access-choice"
          :href="desktop.protocol === 'rdp' ? rdpWorkspaceURL(connectHost!.host_id, desktop.id) : vncWorkspaceURL(connectHost!.host_id, desktop.id)"
          target="_blank"
          rel="noopener"
          @click="connecting = false"
        >
          <span class="oc-cell-icon"><AppIcon :name="desktop.protocol === 'rdp' ? sessionIcons.RDP : sessionIcons.VNC" /></span>
          <strong>{{ desktop.name }}</strong>
          <span class="access-arrow">↗</span>
        </a>
        <el-empty
          v-if="
            !connectLoading &&
            !desktopChoices.length &&
            !sshChoices.length &&
            !(connectHost?.agent_id && connectHost.online && connectHost.can_agent_terminal)
          "
          :image-size="60"
          :description="tr('assets.hostsView.zanWuAvailableQieYiGrantDeConnection')"
        />
      </div>
    </el-dialog>
    <FormDialog
      v-model="granting"
      :title="`${selectedGrant?.username ?? tr('assets.hostsView.assetGrant')} · ${target?.name ?? ''}`"
      width="720px"
      :dirty="grantDraft.dirty.value"
      :busy="saving"
    >
      <el-alert v-if="grantsReady && grantsError" :title="grantsError" type="error" :closable="false" class="oc-form-error" />
      <CollectionState :loading="grantsLoading" :error="!grantsReady ? grantsError : ''" :count="grantRows.length" :empty-text="tr('assets.hostsView.zanWuPuTongUser')" @retry="target && openGrants(target)">
        <div v-loading="grantsLoading">
          <el-table v-responsive-table class="oc-list-surface" :data="grantRows" :empty-text="tr('assets.hostsView.zanWuPuTongUser')">
            <el-table-column class-name="oc-mobile-primary" prop="username" :label="tr('assets.hostsView.user')" show-overflow-tooltip />
            <el-table-column :label="tr('assets.hostsView.view')" width="80">
              <template #default="{ row }">{{ row.visible ? tr('assets.hostsView.yunXu') : '—' }}</template>
            </el-table-column>
            <el-table-column label="Agent" width="80">
              <template #default="{ row }">
                {{ row.visible && row.agent_terminal ? tr('assets.hostsView.yunXu') : '—' }}
              </template>
            </el-table-column>
            <el-table-column label="SSH" width="80">
              <template #default="{ row }">
                {{ row.visible && row.ssh_connection_ids.length ? row.ssh_connection_ids.length : '—' }}
              </template>
            </el-table-column>
            <el-table-column label="VNC" width="80">
              <template #default="{ row }">{{ row.visible && row.vnc_connection_ids.length ? row.vnc_connection_ids.length : '—' }}</template>
            </el-table-column>
            <el-table-column label="RDP" width="80">
              <template #default="{ row }">{{ row.visible && row.rdp_connection_ids.length ? row.rdp_connection_ids.length : '—' }}</template>
            </el-table-column>
            <el-table-column label="Docker" min-width="140">
              <template #default="{ row }">
                {{
                  !row.visible || !row.docker_view
                    ? '—'
                    : [row.docker_view && tr('assets.hostsView.view'), row.docker_logs && tr('assets.hostsView.riZhi'), row.docker_control && tr('assets.hostsView.kongZhi')]
                        .filter(Boolean)
                        .join(' / ')
                }}
              </template>
            </el-table-column>
          </el-table>
          <el-form label-position="top" class="grant-form" :disabled="!grantsReady || saving">
            <el-form-item :label="tr('assets.hostsView.chooseYaoDiaoZhengDeUser')">
              <ResourceSelect :model-value="grantUser" filterable :placeholder="tr('assets.hostsView.chooseUser')" @update:model-value="selectGrant">
                <el-option
                  v-for="item in grantRows"
                  :key="item.id"
                  :label="item.username"
                  :value="item.id"
                />
              </ResourceSelect>
            </el-form-item>
            <div v-if="grantUser" class="grant-options">
              <el-checkbox v-model="grantForm.visible">{{ tr('assets.hostsView.viewAsset') }}</el-checkbox>
              <el-checkbox v-model="grantForm.agent_terminal" :disabled="!grantForm.visible">
                {{ tr('assets.hostsView.agentTerminal') }}
              </el-checkbox>
              <el-checkbox v-model="grantForm.docker_view" :disabled="!grantForm.visible">{{ tr('assets.hostsView.dockerChaKan') }}</el-checkbox>
              <el-checkbox v-model="grantForm.docker_logs" :disabled="!grantForm.visible || !grantForm.docker_view">{{ tr('assets.hostsView.dockerRiZhi') }}</el-checkbox>
              <el-checkbox v-model="grantForm.docker_control" :disabled="!grantForm.visible || !grantForm.docker_view">{{ tr('assets.hostsView.dockerKongZhi') }}</el-checkbox>
            </div>
            <el-form-item v-if="grantUser && grantSSHChoices.length" :label="tr('workspace.sshConnectionList.sshConnection')">
              <ResourceSelect v-model="grantForm.ssh_connection_ids" multiple filterable :disabled="!grantForm.visible || saving">
                <el-option v-for="connection in grantSSHChoices" :key="connection.id" :label="`${connection.name} · ${connection.username}`" :value="connection.id" />
              </ResourceSelect>
            </el-form-item>
            <template v-if="grantUser">
              <el-form-item v-for="protocol in (['rdp', 'vnc'] as const)" v-show="grantDesktops.some(item => item.protocol === protocol)" :key="protocol" :label="protocol.toUpperCase()">
                <ResourceSelect v-model="grantForm[`${protocol}_connection_ids`]" multiple filterable :disabled="!grantForm.visible || saving">
                  <el-option v-for="desktop in grantDesktops.filter(item => item.protocol === protocol)" :key="desktop.id" :label="desktop.username ? `${desktop.name} · ${desktop.username}` : desktop.name" :value="desktop.id" />
                </ResourceSelect>
              </el-form-item>
            </template>
            <p v-if="revokesAccess" class="oc-help" role="status">{{ tr('assets.hostsView.saveJiangDuanKaiShiYongPermissionDeSession') }}</p>
          </el-form>
        </div>
      </CollectionState>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('assets.hostsView.close') }}</el-button>
        <el-button
          class="oc-stable-loading"
          :type="revokesAccess ? 'danger' : 'primary'"
          :disabled="!grantUser || !grantsReady || !grantDraft.dirty.value"
          :loading="saving"
          :aria-busy="saving"
          @click="saveGrant"
        >
          {{ tr('assets.hostsView.saveGrant') }}
        </el-button>
      </template>
    </FormDialog>
  <HostAlertSettings v-if="alertOpen && alertHost" v-model="alertOpen" :host-id="alertHost.host_id" :host-name="alertHost.name" @updated="refresh" />
  </section>
</template>

<style scoped>
.asset-maintenance {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--oc-text);
  font-size: 11px;
  font-weight: 500;
}
:deep(.el-table td.el-table__cell) {
  height: 56px;
}

.asset-layout {
  display: flex;
  min-height: 520px;
}

.group-toggle {
  display: none;
}

.group-sidebar {
  display: flex;
  flex-direction: column;
  width: 238px;
  flex-shrink: 0;
  padding: 0 18px 16px 0;
  border-right: 1px solid var(--oc-border);
}

html.personal-page-wallpaper .group-sidebar,
html.personal-page-wallpaper .group-toggle {
  background-color: var(--wallpaper-navigation-surface);
  padding-inline: 12px;
  border-radius: var(--oc-radius-control);
}

html.personal-page-wallpaper .group-sidebar {
  padding-block: 12px;
  border: 0;
}

html.personal-page-wallpaper .group-sidebar :deep(.el-tree) {
  background: transparent;
}

.group-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 14px;
  padding-left: 4px;
  font-size: 13px;
}

.group-navigation {
  margin-top: 18px;
  flex: 1;
}

.group-link {
  display: flex;
  align-items: center;
  gap: 9px;
  width: 100%;
  padding: 10px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  cursor: pointer;
  text-align: left;
  font-size: 12px;
}

.group-link.selected {
  color: var(--oc-primary);
  background: var(--oc-selected);
}

.group-link:hover:not(.selected) {
  background: var(--oc-hover);
}

.group-count {
  flex-shrink: 0;
  margin-left: auto;
  font-size: 11px;
  color: var(--oc-muted);
}

.group-node {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-width: 0;
  padding-right: 10px;
  font-size: 12px;
}

.group-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.group-node > svg {
  flex-shrink: 0;
}

.group-actions {
  display: flex;
  margin-top: 16px;
}

.group-actions [aria-disabled="true"]:focus-visible {
  outline: 2px solid var(--oc-primary);
  outline-offset: 1px;
}

.asset-content {
  padding-left: 20px;
  min-width: 0;
  flex: 1;
}

.table-heading {
  font-size: 13px;
  white-space: nowrap;
}

.asset-content .oc-toolbar > .el-button {
  margin-inline-start: auto;
}

.asset-identity-text {
  min-width: 0;
}

.asset-name,
.asset-identity-text .oc-cell-secondary {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.asset-name {
  display: block;
  background: none;
  border: 0;
  padding: 0;
  font-size: 13px;
  color: var(--oc-text);
  font-weight: 600;
  cursor: pointer;
  text-align: left;
}

button.asset-name:hover {
  color: var(--oc-primary);
}

.connection-badges {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.asset-connection-action {
  height: auto;
  min-width: 0;
  min-height: 32px;
  white-space: normal;
  text-align: start;
  line-height: 1.35;
}

.connection-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 2px 7px;
  border-radius: var(--oc-radius-control);
  background: var(--oc-hover);
  color: var(--oc-secondary);
  font-size: 12px;
  line-height: 16px;
  white-space: nowrap;
}

.connection-badge-agent {
  padding-inline-end: 9px;
}

.status-dot {
  flex: 0 0 5px;
  height: 5px;
  border-radius: 50%;
  background: var(--oc-muted);
}

.connection-badge.is-online {
  background: color-mix(in srgb, var(--oc-success) 16%, var(--oc-hover));
  color: color-mix(in srgb, var(--oc-success) 70%, var(--oc-text));
}

.connection-badge.is-online .status-dot {
  background: var(--oc-success);
}

.table-footer {
  display: flex;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 12px;
  color: var(--oc-muted);
  font-size: 11px;
}

.access-choices {
  min-height: 90px;
}

.access-choice {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 14px;
  border: 1px solid var(--oc-border);
  border-radius: 6px;
  color: var(--oc-text);
  text-decoration: none;
  margin-bottom: 10px;
}

.access-choice:hover {
  border-color: var(--oc-primary);
  background: var(--oc-selected);
}

.access-choice > div {
  min-width: 0;
  overflow-wrap: anywhere;
}

.access-choice > .oc-cell-icon,
.access-arrow {
  flex-shrink: 0;
}

.access-arrow {
  margin-left: auto;
  color: var(--oc-muted);
}

.grant-form {
  margin-top: 24px;
}

.grant-options {
  display: flex;
  flex-wrap: wrap;
  gap: 14px;
  margin-bottom: 14px;
}

:deep(.el-tree) {
  margin-top: 8px;
  --el-tree-node-content-height: 36px;
}

.field-icon {
  display: none;
}

@media (max-width: 1000px) {
  .group-sidebar {
    width: 190px;
  }
}

@media (max-width: 1024px) {
  :deep(.el-table td.el-table__cell) {
    height: auto;
  }

  .asset-name,
  .asset-identity-text .oc-cell-secondary {
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .asset-name {
    font-size: 14px;
  }

  .asset-identity-text .oc-cell-secondary {
    font-size: 12px;
    line-height: 1.5;
  }
}

@media (max-width: 1100px) {
  .asset-layout {
    flex-direction: column;
    min-height: 0;
  }

  .group-toggle {
    display: flex;
    align-items: center;
    gap: 10px;
    width: 100%;
    min-height: 44px;
    padding: 10px 0;
    border: 0;
    border-bottom: 1px solid var(--oc-border);
    background: transparent;
    color: var(--oc-text);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .group-toggle > span {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .group-toggle > svg {
    flex-shrink: 0;
  }

  .group-toggle-open {
    transform: rotate(180deg);
  }

  .group-toggle:focus-visible {
    outline: 2px solid var(--oc-primary);
    outline-offset: 2px;
  }

  .asset-content {
    padding: 20px 0 0;
  }

  .group-sidebar {
    display: none;
    width: 100%;
    padding: 16px 0;
    border-right: 0;
    border-bottom: 1px solid var(--oc-border);
  }

  .group-sidebar.is-expanded {
    display: flex;
  }

  .group-navigation {
    max-height: 50dvh;
    overflow-y: auto;
    overscroll-behavior: contain;
    margin-top: 12px;
  }

  .group-link,
  .group-node {
    font-size: 14px;
  }

  .group-link {
    min-height: 44px;
  }

  .group-name {
    white-space: normal;
    overflow-wrap: anywhere;
    line-height: 1.5;
  }

  :deep(.el-tree-node__content) {
    height: auto;
    min-height: 44px;
    padding-top: 4px;
    padding-bottom: 4px;
  }

  .asset-content .oc-toolbar {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
  }

  .table-heading {
    grid-column: 1 / -1;
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .asset-content .oc-search {
    width: 100%;
    min-width: 0;
  }

  .grant-options {
    gap: 8px 16px;
  }

  .grant-options :deep(.el-checkbox) {
    margin-right: 0;
  }
}
@media (max-width: 900px) {
  .asset-content {
    padding-top: 10px;
  }

  .asset-content .oc-toolbar {
    margin-bottom: 8px;
  }

  .asset-content .oc-toolbar > .el-button {
    width: 44px;
    padding: 0;
  }

  .table-heading,
  .asset-content .oc-toolbar :deep(.el-button > span) {
    display: none;
  }

  .host-table :deep(.el-table__body tr) {
    /* Split metadata evenly and give the actions two thirds of the last row. */
    grid-template-columns: repeat(6, minmax(0, 1fr));
    gap: 8px;
    align-items: center;
    padding: 12px 12px 6px;
  }

  .host-table :deep(.el-table__body td::before) {
    display: none;
  }

  .host-table :deep(td:has(.field-icon)) {
    grid-column: span 3;
    align-self: start;
  }

  .host-table :deep(.cell:has(.field-icon)) {
    display: flex;
    align-items: flex-start;
    gap: 6px;
    color: var(--oc-secondary);
    font-size: 13px;
    line-height: 20px;
  }

  .host-table .mono {
    font-family: inherit;
    font-size: inherit;
  }

  .field-icon {
    display: block;
    flex: none;
    margin-top: 3px;
    color: var(--oc-muted);
  }

  .host-table :deep(.asset-order-handle) {
    width: 44px;
    height: 44px;
  }

  button.asset-name {
    min-height: 44px;
  }

  button.asset-name:has(+ .oc-cell-secondary) {
    padding-block: 6px 8px;
    margin-block: -6px -8px;
    line-height: 1.45;
  }

  .connection-badge {
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .connection-badge-agent,
  .host-table :deep(td.oc-actions .el-button.is-link) {
    font-size: 13px;
    line-height: 18px;
  }

  .connection-badge-agent {
    padding-block: 1px;
  }

  .host-table :deep(td.oc-actions .el-button) {
    min-width: 44px;
    min-height: 44px;
  }

  .host-table :deep(.el-table__body td.asset-connections) {
    grid-column: span 2;
  }

  .host-table :deep(.el-table__body td.oc-actions) {
    grid-column: span 4;
  }

  .host-table :deep(.el-table__body td.oc-actions[data-mobile-actions] > .cell) {
    justify-content: flex-end;
    gap: 4px;
  }
}

@media (max-width: 359px) {
  .connection-badge-agent {
    gap: 4px;
    padding-inline: 4px;
  }
}

.group-actions { align-items: center; flex-wrap: wrap; gap: 4px; }
span.asset-name { cursor: default; }
</style>
