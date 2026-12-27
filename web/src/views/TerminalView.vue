<script setup lang="ts">
import { openConsoleContextInNewTab } from '@/consoleRuntime'
import { desktopApi, type DesktopConnection } from '@/apis/desktops'
import { tr } from '@/i18n'
import { computed, defineAsyncComponent, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, onBeforeRouteLeave } from 'vue-router'
import { useAlertDialog } from '@/utils/dialogs'
import { formError } from '@/utils/forms'
import { hostApi } from '@/apis/hosts'
import { assetApi, groupTree, type AssetGroup, type GroupNode } from '@/apis/assets'
import AppIcon from '@/components/AppIcon.vue'
import DatabaseEngineIcon from '@/components/DatabaseEngineIcon.vue'
import HostIcon from '@/components/HostIcon.vue'
import BrandLogo from '@/components/BrandLogo.vue'
import type { Host } from '@/apis/types'
import { sshApi, type SSHConnection } from '@/apis/ssh'
import TerminalSession from '@/components/TerminalSession.vue'
import { databaseApi, databaseEngineLabel, type DatabaseConnection } from '@/apis/databases'
import { orderedItems, useAssetOrderUpdates } from '@/composables/useAssetOrder'
import { useAuth } from '@/stores/auth'
import WorkspaceCopilot from '@/components/WorkspaceCopilot.vue'
import WorkspaceResourceGroup, { type WorkspaceGroup } from '@/components/WorkspaceResourceGroup.vue'
import WorkspaceSeparator from '@/components/WorkspaceSeparator.vue'
import { workspacePanels } from '@/utils/workspacePanels'
import type { WorkspaceExcerpt, WorkspaceSelection, WorkspaceTarget } from '@/ai/workspaceContext'
import { containTabFocus, useMediaQuery } from '@/utils/viewport'
import { sessionIcons } from '@/workspace'

const alertDialog = useAlertDialog()
const RDPSession = defineAsyncComponent(() => import('@/components/RDPSession.vue'))
const VNCSession = defineAsyncComponent(() => import('@/components/VNCSession.vue'))
const DatabaseQueries = defineAsyncComponent(() => import('@/components/DatabaseQueries.vue'))

interface SessionTab {
  databaseId?: string
  vnc?: boolean
  rdp?: boolean
  autoConnect?: boolean
  id: string
  hostId: string
  name: string
  connectionId?: string
  desktopId?: string
  connectionLabel?: string
  connectionName?: string
  agentId?: string
  status: string
  showStatus?: boolean
}

const route = useRoute()
const { user } = useAuth()
const hosts = ref<Host[]>([])
const databases = ref<DatabaseConnection[]>([])
const connectingDatabase = ref('')
const groups = ref<AssetGroup[]>([])
const closedGroups = ref<string[]>([])
const connections = ref<Record<string, SSHConnection[]>>({})
const search = ref('')
const searching = computed(() => search.value.trim().length > 0)
const databasesExpanded = ref(true)
const expanded = ref<string[]>([])
const sessions = ref<SessionTab[]>([])
const sessionTabs = computed(() => sessions.value.map((session) => {
  const protocol = session.databaseId ? 'SQL' : session.rdp ? 'RDP' : session.vnc ? 'VNC' : session.connectionId ? 'SSH' : 'Agent'
  const name = session.connectionName || session.name
  const label = `${name} · ${protocol}`
  const engine = session.databaseId ? databases.value.find((database) => database.id === session.databaseId)?.engine : undefined
  const title = session.connectionLabel ? `${label}\n${session.name} · ${session.connectionLabel}` : label
  return { session, name, label, title, engine, icon: protocol === 'SQL' ? undefined : sessionIcons[protocol] }
}))
const activeTab = ref('')
const copilotOpen = ref(false)
const copilotMounted = ref(false)
const preferredResources = ref(260)
const preferredCopilot = ref(460)
const preferredSchema = ref(260)
const preferredStatus = ref(370)
const copilot = ref<InstanceType<typeof WorkspaceCopilot>>()
const activeSession = computed(() => sessions.value.find((session) => session.id === activeTab.value))
const activeTarget = computed(() => {
  const session = activeSession.value
  return session && !session.vnc && !session.rdp ? workspaceTarget(session) : undefined
})
const activeExcerpt = ref<WorkspaceExcerpt>()

function toggleCopilot() {
  copilotMounted.value = true
  copilotOpen.value = !copilotOpen.value
}
function workspaceTarget(session: SessionTab): WorkspaceTarget {
  if (session.databaseId) return { kind: 'database', id: session.databaseId, name: session.name }
  return { kind: 'host', id: session.hostId, name: session.name }
}
async function openCopilotForSelection(sessionId: string) {
  if (sessionId !== activeTab.value) return
  const owner = user.value?.id
  const source = activeTarget.value
  const selection = terminalPanels.get(sessionId)?.getSelection() ?? databasePanels.get(sessionId)?.getSelection()
  copilotMounted.value = true
  copilotOpen.value = true
  await nextTick()
  if (owner && user.value?.id === owner && source && selection) copilot.value?.attachExcerpt(source, selection)
}
function updateSelection() {
  const source = activeTarget.value
  const selection = copilotMounted.value
    ? terminalPanels.get(activeTab.value)?.getSelection() ?? databasePanels.get(activeTab.value)?.getSelection()
    : undefined
  activeExcerpt.value = source && selection ? { source, selection } : undefined
}
function selectionChanged(sessionId: string) {
  if (sessionId === activeTab.value) updateSelection()
}
watch([activeTab, copilotMounted], updateSelection, { flush: 'post' })
watch(() => user.value?.id, (id, previous) => {
  if (previous && previous !== id) {
    preferredResources.value = 260
    preferredCopilot.value = 460
    preferredSchema.value = 260
    preferredStatus.value = 370
    sessions.value = sessions.value.filter(session => !session.databaseId)
    if (!sessions.value.some(session => session.id === activeTab.value)) activeTab.value = ''
  }
  copilotOpen.value = false
  copilotMounted.value = false
})
const tabsViewport = ref<HTMLElement>()
const tabStrip = ref<HTMLElement>()
const tabsOverflow = ref(false)
const canScrollLeft = ref(false)
const canScrollRight = ref(false)
let tabsObserver: ResizeObserver | undefined

function updateTabOverflow() {
  const el = tabsViewport.value
  if (!el) return
  tabsOverflow.value = el.scrollWidth > el.clientWidth + 1
  canScrollLeft.value = el.scrollLeft > 1
  canScrollRight.value = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
}

function scrollTabs(direction: number) {
  tabsViewport.value?.scrollBy({ left: direction * Math.max(120, tabsViewport.value.clientWidth * 0.7), behavior: 'smooth' })
}

function onTabWheel(event: WheelEvent) {
  if (!tabsOverflow.value || Math.abs(event.deltaX) >= Math.abs(event.deltaY)) return
  event.preventDefault()
  const viewport = tabsViewport.value
  if (!viewport) return
  const scale = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? viewport.clientWidth : 1
  viewport.scrollBy({ left: event.deltaY * scale })
}

watch(activeTab, async () => {
  await nextTick()
  updateTabOverflow()
  await nextTick()
  const viewport = tabsViewport.value
  const selected = tabStrip.value?.querySelector<HTMLElement>('.session-tab.active')
  if (viewport && selected) {
    const left = selected.offsetLeft
    const right = left + selected.offsetWidth
    if (left < viewport.scrollLeft) viewport.scrollLeft = left
    else if (right > viewport.scrollLeft + viewport.clientWidth) viewport.scrollLeft = right - viewport.clientWidth
  }
  updateTabOverflow()
})

onMounted(() => {
  tabsObserver = new ResizeObserver(updateTabOverflow)
  if (tabsViewport.value) tabsObserver.observe(tabsViewport.value)
  if (tabStrip.value) tabsObserver.observe(tabStrip.value)
})
onUnmounted(() => tabsObserver?.disconnect())
const desktops = ref<Record<string, DesktopConnection[]>>({})
const terminalSessions = computed(() => sessions.value.filter((session) => !session.databaseId && !session.vnc && !session.rdp))
const rdpSessions = computed(() => sessions.value.filter((session) => session.rdp))
const vncSessions = computed(() => sessions.value.filter((session) => session.vnc))
const databaseSessions = computed(() => sessions.value.filter((session) => session.databaseId))
const filteredDatabases = computed(() => databases.value.filter((item) =>
  `${item.name} ${item.address} ${item.database}`.toLowerCase().includes(search.value.trim().toLowerCase()),
))
const compact = useMediaQuery('(max-width: 900px)')
const collapsed = ref(compact.value)
const resourcePanel = ref<HTMLElement>()
const resourceToggle = ref<HTMLButtonElement>()
const resourceClose = ref<HTMLButtonElement>()

const workspace = ref<HTMLElement>()
const sessionContent = ref<HTMLElement>()
const schemaPanels = ref<HTMLElement>()
const viewportWidth = ref(window.innerWidth)
const terminalVisibleHeight = ref<string>()
const contentHeight = ref<number>()
const schemaDocked = ref(false)
const resizing = ref(false)
const detail = computed(() => {
  if (compact.value) return
  if (activeSession.value?.databaseId && schemaDocked.value) {
    return { kind: 'schema', preferred: preferredSchema.value } as const
  }
  if (activeSession.value?.showStatus) {
    return { kind: 'status', preferred: preferredStatus.value } as const
  }
})
const panels = computed(() => workspacePanels({
  viewportWidth: viewportWidth.value,
  detail: detail.value,
  resourcesDocked: !compact.value && !collapsed.value,
  copilotOpen: copilotOpen.value,
  remoteDesktop: Boolean(activeSession.value?.rdp || activeSession.value?.vnc),
  preferredResources: preferredResources.value,
  preferredCopilot: preferredCopilot.value,
}))
let layoutObserver: ResizeObserver | undefined
onMounted(() => {
  layoutObserver = new ResizeObserver(entries => {
    for (const entry of entries) {
      const width = Math.floor(entry.contentRect.width)
      if (entry.target === workspace.value) viewportWidth.value = width
      if (entry.target === schemaPanels.value) schemaDocked.value = width > 0
      if (entry.target === sessionContent.value) contentHeight.value = entry.contentRect.height
    }
  })
  if (workspace.value) layoutObserver.observe(workspace.value)
  if (sessionContent.value) layoutObserver.observe(sessionContent.value)
  if (schemaPanels.value) layoutObserver.observe(schemaPanels.value)
})
onUnmounted(() => layoutObserver?.disconnect())

watch(
  () => {
    const session = activeSession.value
    return compact.value && !!session && !session.databaseId && !session.vnc && !session.rdp
  },
  (enabled, _, cleanup) => {
    const viewport = window.visualViewport
    if (!enabled || !viewport) return
    const update = () => {
      const bottom = Math.floor(viewport.height + viewport.offsetTop)
      terminalVisibleHeight.value = viewport.scale === 1 ? `${bottom}px` : undefined
    }
    update()
    viewport.addEventListener('resize', update)
    viewport.addEventListener('scroll', update)
    cleanup(() => {
      viewport.removeEventListener('resize', update)
      viewport.removeEventListener('scroll', update)
      terminalVisibleHeight.value = undefined
    })
  },
  { immediate: true },
)

function closeResources() {
  collapsed.value = true
  void nextTick(() => resourceToggle.value?.focus({ preventScroll: true }))
}

function resourceKeydown(event: KeyboardEvent) {
  if (!compact.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    closeResources()
  } else containTabFocus(event, resourcePanel.value)
}

watch(compact, (mobile) => { collapsed.value = mobile })
watch(collapsed, async (closed) => {
  if (!compact.value || closed) return
  await nextTick()
  resourceClose.value?.focus({ preventScroll: true })
})
watch(() => route.fullPath, () => {
  if (compact.value) closeResources()
  if (!openConsoleContextInNewTab && route.meta.workspace && !loading.value) openLinkedTarget()
})
const loading = ref(false)
// A reorder in another tab can arrive while an older list request is in flight.
let pendingOrder: { hosts?: string[]; databases?: string[] } = {}
const hostKey = (host: Host) => host.host_id
const databaseKey = (database: DatabaseConnection) => database.id
useAssetOrderUpdates((kind, ids) => {
  if (loading.value) pendingOrder[kind] = ids
  if (kind === 'hosts') hosts.value = orderedItems(hosts.value, ids, hostKey)
  else databases.value = orderedItems(databases.value, ids, databaseKey)
})

const failedHosts = ref<string[]>([])
const assetsError = ref('')
const databasesError = ref('')
const linkedTargetError = ref('')
const filteredHosts = computed(() => {
  const query = search.value.trim().toLowerCase()
  return hosts.value.filter((host) =>
    hostCanConnect(host) &&
    `${host.name} ${host.address} ${(connections.value[host.host_id] ?? []).map(connection => `${connection.name} ${connection.address}`).join(' ')}`
      .toLowerCase().includes(query),
  )
})

const linkedDatabase = computed(() => databases.value.find(db => db.id === route.params.databaseId))
const groupedHosts = computed(() => {
  const groupIDs = new Set(groups.value.map(group => group.id))
  const buckets = new Map<string, Host[]>()
  for (const host of filteredHosts.value) {
    const id = host.group_id && groupIDs.has(host.group_id) ? host.group_id : 'ungrouped'
    const bucket = buckets.get(id)
    if (bucket) bucket.push(host)
    else buckets.set(id, [host])
  }
  function visibleGroups(nodes: GroupNode[]): WorkspaceGroup[] {
    return nodes.flatMap(({ id, name, children }) => {
      const childGroups = visibleGroups(children)
      const directHosts = buckets.get(id) ?? []
      const count = childGroups.reduce((total, child) => total + child.count, directHosts.length)
      return count ? [{ id, name, children: childGroups, hosts: directHosts, count }] : []
    })
  }
  const roots = visibleGroups(groupTree(groups.value))
  const ungrouped = buckets.get('ungrouped')
  if (ungrouped) {
    roots.push({ id: 'ungrouped', name: tr('workspace.terminalView.ungrouped'), children: [], hosts: ungrouped, count: ungrouped.length })
  }
  return roots.sort((a, b) => a.name.localeCompare(b.name))
})

function toggleGroup(id: string) {
  if (searching.value) return
  closedGroups.value = closedGroups.value.includes(id)
    ? closedGroups.value.filter((value) => value !== id)
    : [...closedGroups.value, id]
}

onMounted(() => refreshResources(true))

function openLinkedTarget() {
  linkedTargetError.value = ''
  const databaseId = route.params.databaseId
  if (typeof databaseId === 'string') {
    const database = databases.value.find((item) => item.id === databaseId)
    if (!database) linkedTargetError.value = assetsError.value || databasesError.value || tr('workspace.terminalView.databaseConnectionBuCunZaiHuoWeiGrant')
  }
  const hostId = route.params.hostId
  const host = hosts.value.find((item) => item.host_id === hostId)
  if (hostId && !host) {
    const target = route.name === 'workspace-rdp' ? tr('workspace.terminalView.rdpZhuoMian') : route.name === 'workspace-vnc' ? tr('workspace.terminalView.vncZhuoMian') : tr('workspace.terminalView.asset')
    linkedTargetError.value = assetsError.value || tr('workspace.terminalView.buCunZaiHuoWeiGrant', { target })
  }
  if (host) {
    expanded.value = hostConnectionCount(host) > 1 ? [host.host_id] : []
    const connectionId = route.params.connectionId
    if (route.name === 'workspace-rdp' || route.name === 'workspace-vnc') {
      const protocol = route.name === 'workspace-rdp' ? 'rdp' : 'vnc'
      const desktop = desktops.value[host.host_id]?.find(item => item.protocol === protocol && item.id === (connectionId || host.host_id))
      if (desktop) openDesktop(host, desktop)
      else linkedTargetError.value = tr('workspace.terminalView.currentZhangHaoMeiYouGaiFangWenPermission')
    } else if (typeof connectionId === 'string') {
      const connection = (connections.value[host.host_id] ?? []).find((item) => item.id === connectionId)
      if (connection) openSession(host, connection)
      else linkedTargetError.value = failedHosts.value.includes(host.host_id)
        ? tr('workspace.terminalView.sshConnectionLoadFailedQingRefreshAsset')
        : tr('workspace.terminalView.sshConnectionBuCunZaiHuoKeFangWen')
    } else {
      openSession(host)
    }
  }
}

async function refreshResources(initial = false) {
  await refresh()
  if (initial || (linkedTargetError.value && !sessions.value.length)) openLinkedTarget()
  const failure = linkedTargetError.value || assetsError.value || databasesError.value
  if (failure) void alertDialog(failure, linkedTargetError.value ? tr('workspace.terminalView.workspaceConnectionUnavailable') : tr('workspace.terminalView.ziYuanLoadFailed'))
}

async function refresh() {
  loading.value = true
  assetsError.value = ''
  databasesError.value = ''
  try {
    const [assets, categories] = await Promise.all([hostApi.list(), assetApi.groups()])
    hosts.value = pendingOrder.hosts ? orderedItems(assets, pendingOrder.hosts, hostKey) : assets
    groups.value = categories
    try {
      const items = await databaseApi.list()
      databases.value = pendingOrder.databases ? orderedItems(items, pendingOrder.databases, databaseKey) : items
      for (const session of [...sessions.value]) {
        if (session.databaseId && !databases.value.some((item) => item.id === session.databaseId)) void closeSession(session.id, true)
      }
    } catch (cause) {
      databasesError.value = formError(cause, tr('workspace.terminalView.databaseListLoadFailedQingRefreshAsset'))
      // Keep open editors during a transient refresh failure. The backend
      // still checks current authorization for every database operation.
    }
    const desktopResults = await Promise.allSettled(assets.filter(host => host.can_rdp || host.can_vnc).map(async host => {
      return [host.host_id, await desktopApi.list(host.host_id)] as const
    }))
    desktops.value = Object.fromEntries(desktopResults.flatMap(result => result.status === 'fulfilled' ? [result.value] : []))
    failedHosts.value = []
    const results = await Promise.allSettled(assets.map(async (host) => {
      const result = await sshApi.list(host.host_id)
      connections.value[host.host_id] = result.enabled ? result.connections : []
    }))
    results.forEach((result, index) => {
      if (result.status === 'rejected') {
        const id = assets[index]!.host_id
        delete connections.value[id]
        failedHosts.value.push(id)
      }
    })
    expanded.value = expanded.value.filter(id => assets.some(host => host.host_id === id && hostConnectionCount(host) > 1))
  } catch (cause) {
    assetsError.value = formError(cause, tr('workspace.terminalView.assetListLoadFailedQingRefreshAsset'))
  } finally {
    pendingOrder = {}
    loading.value = false
  }
}

function agentCanConnect(host: Host) {
  return !!host.agent_id && host.online && host.can_agent_terminal
}

function hostConnectionCount(host: Host) {
  const sshCount = host.can_ssh_terminal ? connections.value[host.host_id]?.length ?? 0 : 0
  return Number(agentCanConnect(host)) + sshCount + (desktops.value[host.host_id]?.length ?? 0)
}

function hostConnectionLoadFailed(host: Host) {
  return (host.can_ssh_terminal && host.ssh_count > 0 && !connections.value[host.host_id]) ||
    ((host.can_rdp || host.can_vnc) && !desktops.value[host.host_id])
}

function hostCanConnect(host: Host) {
  return hostConnectionCount(host) > 0 || hostConnectionLoadFailed(host)
}

function activateHost(host: Host) {
  if (loading.value) return
  const id = host.host_id
  if (hostConnectionCount(host) > 1) {
    expanded.value = expanded.value.includes(id) ? expanded.value.filter(value => value !== id) : [...expanded.value, id]
    return
  }
  if (hostConnectionLoadFailed(host)) {
    void alertDialog(tr('workspace.terminalView.connectionLoadFailedQingRefreshZhongShi'), tr('workspace.terminalView.ziYuanLoadFailed'))
    return
  }
  if (agentCanConnect(host)) return openSession(host)
  const ssh = host.can_ssh_terminal ? connections.value[id]?.[0] : undefined
  if (ssh) return openSession(host, ssh)
  const desktop = desktops.value[id]?.[0]
  if (desktop) openDesktop(host, desktop, true)
}

function openDesktop(host: Host, connection: DesktopConnection, autoConnect = false) {
  linkedTargetError.value = ''
  const id = `${connection.protocol}:${connection.id}`
  if (!sessions.value.some(session => session.id === id)) {
    sessions.value.push({
      id, hostId: host.host_id, name: connection.name, desktopId: connection.id,
      rdp: connection.protocol === 'rdp', vnc: connection.protocol === 'vnc', status: 'connecting', autoConnect,
    })
  }
  activeTab.value = id
  if (compact.value) closeResources()
}

function openSession(host: Host, connection?: SSHConnection) {
  if (connection ? !host.can_ssh_terminal : !host.can_agent_terminal) {
    linkedTargetError.value = tr('workspace.terminalView.currentZhangHaoMeiYouGaiFangWenPermission')
    return
  }
  if (!connection && (!host.online || !host.agent_id)) {
    linkedTargetError.value = tr('workspace.terminalView.agentCurrentLiXian')
    return
  }
  linkedTargetError.value = ''
  const id = connection ? `ssh:${connection.id}` : `agent:${host.agent_id}`
  if (!sessions.value.some((session) => session.id === id)) {
    sessions.value.push({
      id,
      hostId: host.host_id,
      name: host.name,
      connectionLabel: connection
        ? `${connection.username}@${connection.address.includes(':') ? `[${connection.address}]` : connection.address}:${connection.port}`
        : undefined,
      connectionId: connection?.id,
      connectionName: connection?.name?.trim(),
      agentId: connection ? undefined : host.agent_id!,
      status: 'connecting',
    })
  }
  activeTab.value = id
  if (compact.value) closeResources()
}

function windowsAgentFiles(session: SessionTab): boolean | undefined {
  if (session.connectionId) return
  const host = hosts.value.find((item) => item.host_id === session.hostId)
  if (host?.latest_metric?.details?.system?.os !== 'windows') return
  return host.online && host.can_agent_terminal && host.agent_id === session.agentId
}

async function openDatabase(database: DatabaseConnection) {
  if (database.jdbc_driver_id && database.sql_capability !== 'manual' && database.sql_capability !== 'full') return
  linkedTargetError.value = ''
  const id = `database:${database.id}`
  if (sessions.value.some((session) => session.id === id)) {
    activeTab.value = id
    if (compact.value) closeResources()
    return
  }
  if (connectingDatabase.value) return
  const owner = user.value?.id
  connectingDatabase.value = database.id
  try {
    // An authenticated pinned transaction can resume without reserving an
    // additional database connection when all operation slots are occupied.
    let resumed = false
    const previous = sessionStorage.getItem(`opscairn:database-transaction:${user.value?.id}:${database.id}`)
    if (previous) {
      try {
        const transaction = await databaseApi.transactionStatus(previous)
        resumed = transaction.connection_id === database.id && ['active', 'failed'].includes(transaction.state)
      } catch {
        // SQL admission checks current access and never recreates this handle.
      }
    }
    if (!resumed && (database.sql_capability !== 'manual' || database.engine === 'postgres')) await databaseApi.metadata(database.id, 'schemas')
    if (!owner || user.value?.id !== owner) return
    sessions.value.push({ id, databaseId: database.id, hostId: '', name: database.name, status: 'connected' })
    activeTab.value = id
    if (compact.value) closeResources()
  } catch (cause) {
    if (user.value?.id === owner) {
      void alertDialog(formError(cause, tr('workspace.terminalView.qingJianChaDatabaseConnectionInformationHouReconnect')), tr('workspace.terminalView.databaseConnectionFailed'))
    }
  } finally {
    connectingDatabase.value = ''
  }
}

interface TerminalPanel {
  requestClose(): Promise<boolean>
  close(): void
  getSelection(): WorkspaceSelection | undefined
}
const terminalPanels = new Map<string, TerminalPanel>()
function bindTerminalPanel(id: string, panel: unknown) {
  if (panel) terminalPanels.set(id, panel as TerminalPanel)
  else terminalPanels.delete(id)
}
onBeforeRouteLeave(async () => {
  for (const panel of terminalPanels.values()) if (!await panel.requestClose()) return false
  for (const panel of terminalPanels.values()) panel.close()
  return true
})
interface DatabasePanel {
  requestClose(): Promise<boolean>
  getSelection(): WorkspaceSelection | undefined
}
const databasePanels = new Map<string, DatabasePanel>()
const closingSessions = new Set<string>()
function bindDatabasePanel(id: string, panel: unknown) {
  if (panel) databasePanels.set(id, panel as DatabasePanel)
  else databasePanels.delete(id)
}
async function closeSession(id: string, force = false) {
  if (closingSessions.has(id)) return
  closingSessions.add(id)
  try {
    if (!force && terminalPanels.has(id) && !await terminalPanels.get(id)!.requestClose()) return
    if (!force && databasePanels.has(id) && !await databasePanels.get(id)!.requestClose()) {
      activeTab.value = id
      return
    }
    terminalPanels.get(id)?.close()
    const index = sessions.value.findIndex((session) => session.id === id)
    sessions.value = sessions.value.filter((session) => session.id !== id)
    if (activeTab.value === id) activeTab.value = sessions.value[Math.max(0, index - 1)]?.id ?? ''
  } finally {
    closingSessions.delete(id)
  }
}
</script>

<template>
  <section ref="workspace" class="terminal-workspace" :class="{ collapsed, resizing }"
    :style="{
      '--workspace-grip-from-bottom': contentHeight ? `${contentHeight / 2}px` : undefined,
      '--terminal-visible-height': terminalVisibleHeight,
    }">
    <Transition name="workspace-backdrop">
      <button v-if="compact && !collapsed" class="resource-backdrop" :aria-label="tr('workspace.terminalView.guanBiAssetLanZheZhao')" tabindex="-1" @click="closeResources" @touchmove.prevent />
    </Transition>
    <Transition :name="compact ? 'workspace-slide-left' : 'workspace-dock'">
      <aside
        v-show="!collapsed"
        :inert="collapsed"
        id="workspace-resources"
        ref="resourcePanel"
        class="resource-panel"
        :style="compact ? undefined : { '--workspace-panel-width': `${panels.resources.width}px` }"
        :role="compact ? 'dialog' : undefined"
        :aria-modal="compact && !collapsed ? true : undefined"
        :aria-label="tr('workspace.terminalView.workspaceZiYuan')"
        @keydown="resourceKeydown"
      >
        <div class="workspace-panel-viewport">
          <header class="resource-header">
            <BrandLogo class="workspace-brand workspace-wordmark" :aria-label="tr('workspace.terminalView.opscairnWorkspace')" :title="tr('workspace.terminalView.opscairnWorkspace')" />
            <BrandLogo class="workspace-symbol" variant="icon" :aria-label="tr('workspace.terminalView.opscairnWorkspace')" :title="tr('workspace.terminalView.opscairnWorkspace')" />
            <div class="resource-actions">
              <button class="icon-button" :aria-label="tr('workspace.terminalView.refreshAsset')" :disabled="loading" @click="refreshResources()">
                <AppIcon name="refresh" :size="16" />
              </button>
              <button ref="resourceClose" class="icon-button" :aria-label="tr('workspace.terminalView.shouQiAssetLan')" @click="closeResources">
                <AppIcon name="chevronLeft" :size="16" />
              </button>
            </div>
          </header>
          <div class="resource-search">
            <el-input v-model="search" :placeholder="tr('workspace.terminalView.searchAssetConnectionHuoAddress')" clearable :aria-label="tr('workspace.terminalView.searchAsset')" />
          </div>
          <div v-loading="loading" class="resource-tree">
            <WorkspaceResourceGroup
              v-for="group in groupedHosts"
              :key="group.id"
              class="resource-group"
              :group="group"
              :closed-groups="closedGroups"
              :searching="searching"
            >
              <template #heading="{ group: branch, open, contentId }">
                <button
                  class="resource-group-title"
                  :aria-expanded="open"
                  :aria-controls="contentId"
                  :aria-disabled="searching || undefined"
                  @click="toggleGroup(branch.id)"
                >
                  <AppIcon class="tree-chevron" name="chevronDown" :size="12" />
                  <span class="protocol-icon"><AppIcon name="folder" :size="16" /></span>
                  <span class="resource-group-label" :title="branch.name">{{ branch.name }}</span>
                  <span class="resource-group-count">{{ branch.count }}</span>
                </button>
              </template>
              <template #hosts="{ hosts: branchHosts }">
                <div v-for="host in branchHosts" :key="host.host_id" class="resource-host">
                  <div class="host-row" :class="{ 'contains-active-session': activeSession?.hostId === host.host_id }">
                    <button
                      type="button"
                      class="host-toggle"
                      :aria-expanded="hostConnectionCount(host) > 1 ? expanded.includes(host.host_id) : undefined"
                      :disabled="loading"
                      @click="activateHost(host)"
                    >
                      <AppIcon v-if="hostConnectionCount(host) > 1" class="tree-chevron" name="chevronDown" :size="12" />
                      <span class="protocol-icon host-tree-icon">
                        <HostIcon :icon-key="host.icon_key" dark>
                          <AppIcon name="treeHost" :size="16" />
                        </HostIcon>
                      </span>
                      <span class="host-label">{{ host.name }}</span>
                    </button>
                  </div>
                  <div v-if="hostConnectionCount(host) > 1 && expanded.includes(host.host_id)" class="connection-children">
                    <button v-if="host.agent_id" class="connection-row" :class="{ selected: activeTab === `agent:${host.agent_id}` }" :disabled="!host.online || !host.can_agent_terminal" @click="openSession(host)">
                      <span class="protocol-icon">
                        <AppIcon :name="sessionIcons.Agent" :size="16" />
                      </span>
                      <span class="connection-name">{{ tr('workspace.terminalView.agentTerminal') }}</span>
                      <span class="connection-hint">{{ !host.can_agent_terminal ? tr('workspace.terminalView.weiGrant') : host.online ? tr('workspace.terminalView.online') : tr('workspace.terminalView.offline') }}</span>
                    </button>
                    <button v-for="connection in connections[host.host_id] ?? []" :key="connection.id" class="connection-row" :class="{ selected: activeTab === `ssh:${connection.id}` }" :disabled="!host.can_ssh_terminal" :title="`${connection.username}@${connection.address}:${connection.port}`" @click="openSession(host, connection)">
                      <span class="protocol-icon">
                        <AppIcon :name="sessionIcons.SSH" :size="16" />
                      </span>
                      <span class="connection-name">{{ connection.name }}</span>
                      <span class="connection-hint">{{ host.can_ssh_terminal ? 'SSH' : tr('workspace.terminalView.weiGrant') }}</span>
                    </button>
                    <button
                      v-for="desktop in desktops[host.host_id] ?? []"
                      :key="`${desktop.protocol}:${desktop.id}`"
                      class="connection-row"
                      :class="{ selected: activeTab === `${desktop.protocol}:${desktop.id}` }"
                      @click="openDesktop(host, desktop)"
                    >
                      <span class="protocol-icon"><AppIcon :name="desktop.protocol === 'rdp' ? sessionIcons.RDP : sessionIcons.VNC" :size="16" /></span>
                      <span class="connection-name">{{ desktop.name }}</span>
                      <span class="connection-hint">{{ desktop.protocol.toUpperCase() }}</span>
                    </button>
                    <p v-if="hostConnectionLoadFailed(host)" class="tree-note">{{ tr('workspace.terminalView.connectionLoadFailedQingRefreshZhongShi') }}</p>
                  </div>
                </div>
              </template>
            </WorkspaceResourceGroup>
            <section v-if="filteredDatabases.length" class="resource-group">
              <button
                class="resource-group-title"
                :aria-expanded="searching || databasesExpanded"
                @click="databasesExpanded = !databasesExpanded"
              >
                <AppIcon class="tree-chevron" name="chevronDown" :size="12" />
                <span class="protocol-icon"><AppIcon name="folder" :size="16" /></span>
                <span class="resource-group-label">{{ tr('workspace.terminalView.database') }}</span>
                <span class="resource-group-count">{{ filteredDatabases.length }}</span>
              </button>
              <div v-show="searching || databasesExpanded" class="database-rows">
                <button
                  v-for="database in filteredDatabases"
                  :key="database.id"
                  class="connection-row"
                  :class="{ selected: activeTab === `database:${database.id}` }"
                  :disabled="!!connectingDatabase || (!!database.jdbc_driver_id && database.sql_capability !== 'manual' && database.sql_capability !== 'full')"
                  :title="`${database.address}:${database.port}/${database.database}`"
                  :aria-label="tr('workspace.terminalView.databaseNameDescription', { name: database.name, description: connectingDatabase === database.id ? tr('workspace.terminalView.connectionZhong') : databaseEngineLabel(database.engine) })"
                  @click="openDatabase(database)"
                >
                  <span class="protocol-icon">
                    <DatabaseEngineIcon :engine="database.engine" compact />
                  </span>
                  <span class="connection-name">{{ database.name }}</span>
                  <span
                    v-if="connectingDatabase === database.id || database.name.trim().toLowerCase() !== databaseEngineLabel(database.engine).toLowerCase()"
                    class="connection-hint"
                  >{{ connectingDatabase === database.id ? tr('workspace.terminalView.connectionZhong') : databaseEngineLabel(database.engine) }}</span>
                </button>
              </div>
            </section>
            <p v-if="!loading && !filteredHosts.length && !filteredDatabases.length" class="tree-note">
              {{ assetsError || databasesError ? tr('workspace.terminalView.ziYuanLoadFailed') : search ? tr('workspace.terminalView.meiYouPiPeiDeZiYuan') : tr('workspace.terminalView.zanWuKeJianZiYuan') }}
            </p>
          </div>
        </div>
        <WorkspaceSeparator
          v-if="!compact && !collapsed"
          side="left"
          :label="tr('workspace.terminalView.diaoZhengAssetLanKuanDu')"
          controls="workspace-resources"
          :panel="panels.resources"
          @resize="preferredResources = $event"
          @dragging="resizing = $event"
        />
      </aside>
    </Transition>

    <div class="workspace-main" :inert="compact && !collapsed">
      <div class="session-header" :class="{ 'has-terminal-actions': activeSession && !activeSession.databaseId && !activeSession.vnc && !activeSession.rdp }">
        <button v-if="collapsed" ref="resourceToggle" class="icon-button expand-panel" :aria-label="tr('workspace.terminalView.zhanKaiAssetLan')" aria-controls="workspace-resources" :aria-expanded="!collapsed" @click="collapsed = false">☰</button>
        <button v-if="tabsOverflow" class="tab-scroll" :disabled="!canScrollLeft" :aria-label="tr('workspace.terminalView.xiangZuoGunDongBiaoQian')" @click="scrollTabs(-1)">‹</button>
        <div ref="tabsViewport" class="session-tabs" role="tablist" :aria-label="tr('workspace.terminalView.workspaceSession')" @scroll="updateTabOverflow" @wheel="onTabWheel">
          <div ref="tabStrip" class="tab-strip">
            <div v-for="{ session, name, label, title, engine, icon } in sessionTabs" :key="session.id" class="session-tab" :class="{ active: activeTab === session.id }">
              <button
                class="tab-select"
                role="tab"
                :title="title"
                :aria-label="label"
                :aria-selected="activeTab === session.id"
                :aria-controls="`panel-${session.id}`"
                @click="activeTab = session.id"
              >
                <span class="tab-icon" aria-hidden="true">
                  <AppIcon v-if="icon" class="tab-protocol-icon" :name="icon" :size="16" />
                  <DatabaseEngineIcon v-else :engine="engine" compact />
                </span>
                <span class="tab-name">{{ name }}</span>
              </button>
              <button type="button" class="tab-close" :aria-label="tr('workspace.terminalView.guanBiSession', { name: label })" @click="closeSession(session.id)">
                <AppIcon name="close" :size="12" />
              </button>
            </div>
            <span v-if="!sessions.length" class="workspace-label">{{ tr('workspace.terminalView.workspace') }}</span>
          </div>
        </div>
        <button v-if="tabsOverflow" class="tab-scroll" :disabled="!canScrollRight" :aria-label="tr('workspace.terminalView.xiangYouGunDongBiaoQian')" @click="scrollTabs(1)">›</button>
        <div id="workspace-session-actions" class="session-actions" :aria-label="tr('workspace.terminalView.currentTerminalAction')" />
        <button class="copilot-toggle" :class="{ selected: copilotOpen }" :aria-expanded="copilotOpen" aria-controls="workspace-copilot" @click="toggleCopilot">
          <AppIcon name="brain" :size="15" /> Copilot
        </button>
      </div>
      <div ref="sessionContent" class="workspace-session-content workspace-body">
        <div ref="schemaPanels" id="workspace-schema-panels" class="workspace-schema-panels"
          :style="{ '--workspace-schema-width': detail?.kind === 'schema' && panels.detail ? `${panels.detail.width}px` : undefined }">
          <WorkspaceSeparator
            v-if="detail?.kind === 'schema' && panels.detail"
            side="left"
            :label="tr('workspace.terminalView.diaoZhengDatabaseJieGouLanKuanDu')"
            controls="workspace-schema-panels"
            :panel="panels.detail"
            @resize="preferredSchema = $event"
            @dragging="resizing = $event"
          />
        </div>
        <div class="session-panels">
          <div v-if="!sessions.length" class="workspace-empty">
            <BrandLogo class="empty-workspace-logo" variant="icon" />
            <button v-if="linkedDatabase" type="button" class="choose-resource" :disabled="!!connectingDatabase"
              @click="openDatabase(linkedDatabase)">{{ tr('workspace.terminalView.connection', { name: linkedDatabase.name }) }}</button>
            <button v-else-if="collapsed" type="button" class="choose-resource" @click="collapsed = false">{{ tr('workspace.terminalView.chooseAssetHuoDatabase') }}</button>
            <h1 v-else>{{ linkedTargetError ? tr('workspace.terminalView.workspaceConnectionUnavailable') : tr('workspace.terminalView.kaiShiYiGeGongZuoSession') }}</h1>
          </div>
          <TerminalSession
            v-for="session in terminalSessions"
            :id="`panel-${session.id}`"
            :key="session.id"
            :ref="(panel) => bindTerminalPanel(session.id, panel)"
            v-show="activeTab === session.id"
            role="tabpanel"
            :active="activeTab === session.id"
            :host-id="session.hostId"
            :can-manage-s-s-h="hosts.some((host) => host.host_id === session.hostId && host.can_manage_ssh)"
            :connection-id="session.connectionId"
            :agent-id="session.agentId"
            :windows-agent-files="windowsAgentFiles(session)"
            v-model:show-status="session.showStatus"
            :status-panel="activeTab === session.id && detail?.kind === 'status' ? panels.detail : undefined"
            @resize-status="preferredStatus = $event"
            @dragging="resizing = $event"
            :name="session.name"
            @status="session.status = $event"
            @selection-change="selectionChanged(session.id)"
            @copilot-selection="openCopilotForSelection(session.id)"
          />
          <RDPSession
            v-for="session in rdpSessions"
            :id="`panel-${session.id}`"
            :key="session.id"
            v-show="activeTab === session.id"
            role="tabpanel"
            :host-id="session.hostId"
            :connection-id="session.desktopId!"
            :active="activeTab === session.id"
            :auto-connect="session.autoConnect"
          />
          <VNCSession
            v-for="session in vncSessions"
            :id="`panel-${session.id}`"
            :key="session.id"
            v-show="activeTab === session.id"
            role="tabpanel"
            :host-id="session.hostId"
            :connection-id="session.desktopId!"
            :active="activeTab === session.id"
          />
          <DatabaseQueries
            v-for="session in databaseSessions"
            :key="user?.id + session.id"
            :ref="(panel) => bindDatabasePanel(session.id, panel)"
            :connection="databases.find((item) => item.id === session.databaseId)!"
            :active="activeTab === session.id"
            @selection-change="selectionChanged(session.id)"
            @copilot-selection="openCopilotForSelection(session.id)"
          />
        </div>
        <Transition :name="panels.overlay ? 'workspace-slide-right' : 'workspace-dock'" appear>
          <WorkspaceCopilot
            v-if="copilotMounted"
            id="workspace-copilot"
            ref="copilot"
            v-show="copilotOpen"
            :inert="!copilotOpen || (compact && !collapsed)"
            :key="user?.id"
            :visible="copilotOpen && !(compact && !collapsed)"
            :panel="panels.copilot"
            :overlay="panels.overlay"
            @resize="preferredCopilot = $event"
            @dragging="resizing = $event"
            :target="activeTarget"
            :excerpt="activeExcerpt"
            @close="copilotOpen = false"
          />
        </Transition>
      </div>
    </div>
  </section>
</template>

<style scoped>
.workspace-body {
  position: relative;
}
.copilot-toggle {
  position: relative;
  display: flex;
  align-items: center;
  gap: 6px;
  align-self: stretch;
  padding: 0 12px;
  border: 0;
  color: var(--oc-muted);
  background: transparent;
  cursor: pointer;
  font-size: 12px;
}

.copilot-toggle::before {
  content: '';
  position: absolute;
  inset: 8px auto 8px 0;
  width: 1px;
  background: var(--oc-border);
  pointer-events: none;
}

.copilot-toggle.selected,
.copilot-toggle:hover {
  color: var(--el-color-primary);
  /* Stop above the header's 1px divider and its 1px bottom inset. */
  background: linear-gradient(var(--oc-hover), var(--oc-hover)) top / 100% calc(100% - 2px) no-repeat;
}
.workspace-session-content {
  flex: 1;
  display: flex;
  min-width: 0;
  min-height: 0;
}

.workspace-schema-panels {
  display: flex;
  min-height: 0;
}
@media (width > 900px) {
  .workspace-schema-panels {
    position: relative;
  }
}

.terminal-workspace {
  display: flex;
  height: 100%;
  min-height: 0;
}

.terminal-workspace.resizing,
.terminal-workspace.resizing :deep(*) {
  user-select: none;
  cursor: col-resize !important;
}

.resource-panel {
  position: relative;
  width: var(--workspace-visible-width, var(--workspace-panel-width));
  box-sizing: border-box;
  flex-shrink: 0;
  background: #0c0c0c;
  display: flex;
  flex-direction: column;
}

.resource-header {
  display: flex;
  height: 48px;
  padding: 0 12px 0 18px;
  align-items: center;
  justify-content: space-between;
  font-size: 13px;
  font-weight: 600;
}

.workspace-brand {
  width: 128px;
}

.workspace-symbol {
  display: none;
}

.resource-actions {
  display: flex;
  gap: 4px;
}

.resource-actions > .icon-button {
  display: grid;
  place-items: center;
  /* The compact wordmark's visible center sits 1px above its image box. */
  padding: 0 0 2px;
  line-height: 1;
}

.icon-button {
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--oc-muted);
  width: 28px;
  height: 28px;
  font-size: 20px;
  cursor: pointer;
}

.icon-button:hover {
  background: var(--oc-hover);
}

.resource-search {
  padding: 0 12px 8px;
}

.resource-tree {
  --tree-row-inset: 6px;
  --tree-chevron-size: 12px;
  --tree-column-gap: 6px;
  --tree-indent-step: 12px;
  --tree-entry-inset: calc(var(--tree-row-inset) + var(--tree-chevron-size) + var(--tree-column-gap));
  flex: 1;
  overflow: auto;
  padding: 0 8px;
}

.resource-group + .resource-group {
  margin-top: 8px;
}

.resource-group-title,
.host-toggle {
  display: flex;
  min-width: 0;
  align-items: center;
  gap: var(--tree-column-gap);
  padding: 0 var(--tree-row-inset);
  border: 0;
  background: transparent;
  font: inherit;
  line-height: 1.35;
  text-align: left;
  cursor: pointer;
}

.resource-group-title {
  width: 100%;
  min-height: 30px;
  color: var(--oc-muted);
  font-size: 11px;
}

.resource-group-count {
  margin-left: auto;
  padding-right: 2px;
  font-variant-numeric: tabular-nums;
}

.host-row {
  display: flex;
  min-height: 34px;
  align-items: stretch;
}

.host-toggle {
  flex: 1;
  color: var(--oc-secondary);
  font-size: 13px;
  font-weight: 500;
}

.host-toggle:not([aria-expanded]) {
  padding-inline-start: var(--tree-entry-inset);
}

.contains-active-session .host-label {
  color: var(--oc-text);
}

.tree-chevron {
  flex: 0 0 var(--tree-chevron-size);
  color: var(--oc-muted);
}

[aria-expanded="false"] > .tree-chevron {
  transform: rotate(-90deg);
}

.host-tree-icon {
  --host-icon-size: 14px;
}

.resource-group-label,
.host-label,
.connection-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.connection-children {
  margin-inline-start: calc(var(--tree-chevron-size) + var(--tree-column-gap) + 16px);
}

.connection-row {
  border: 0;
  background: transparent;
  border-radius: 5px;
  min-height: 32px;
  display: flex;
  align-items: center;
  gap: var(--tree-column-gap);
  padding: 2px 8px 2px var(--tree-row-inset);
  width: 100%;
  color: var(--oc-secondary);
  cursor: pointer;
  font: inherit;
  font-size: 12px;
  line-height: 1.35;
  text-align: left;
}

.database-rows .connection-row {
  padding-inline-start: calc(var(--tree-entry-inset) + var(--tree-indent-step));
  font-size: 13px;
}

.resource-group-title,
.host-row,
.connection-row {
  position: relative;
  isolation: isolate;
}

.resource-group-title::before,
.host-row::before,
.connection-row::before {
  /* Keep the full row clickable; paint only inside its vertical padding. */
  content: '';
  position: absolute;
  inset: 2px 0;
  border-radius: 5px;
  pointer-events: none;
  z-index: -1;
}

.resource-group-title:hover::before,
.connection-row:not(:disabled):hover::before,
.host-row:hover::before {
  background: var(--oc-hover);
}

.connection-row.selected::before {
  background: var(--oc-selected);
}

.connection-row.selected {
  color: var(--oc-primary);
}

.resource-group-title:focus-visible,
.connection-row:focus-visible,
.host-row:focus-within {
  /* Keep the existing focus outline above adjacent rows' background layers. */
  z-index: 1;
}

.connection-row:disabled {
  opacity: 0.5;
  cursor: default;
}

.protocol-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 16px;
  flex-shrink: 0;
  color: var(--oc-muted);
}

.connection-row.selected .protocol-icon {
  color: inherit;
}

.connection-hint {
  margin-left: auto;
  color: var(--oc-muted);
  font-size: 11px;
  white-space: nowrap;
}

.tree-note {
  font-size: 12px;
  color: var(--oc-muted);
  padding: 8px;
}

.workspace-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.session-header {
  position: relative;
  display: flex;
  align-items: center;
  height: 34px;
  flex-shrink: 0;
  min-width: 0;
  background: var(--oc-bg);
}
.session-header::after {
  content: '';
  position: absolute;
  bottom: 1px;
  left: 0;
  right: 0;
  height: 1px;
  background: var(--oc-border);
  pointer-events: none;
}
.session-tabs {
  flex: 1;
  min-width: 0;
  height: 34px;
  overflow-x: auto;
  scrollbar-width: none;
}
.session-tabs::-webkit-scrollbar {
  display: none;
}
.tab-strip {
  position: relative;
  display: flex;
  width: max-content;
  min-width: 100%;
  height: 34px;
}
.session-tab {
  position: relative;
  display: flex;
  align-items: center;
  flex-shrink: 0;
  max-width: 212px;
  border-right: 1px solid var(--oc-border);
  padding-right: 4px;
}
.session-tab.active {
  background: linear-gradient(var(--oc-surface), var(--oc-surface)) top / 100% calc(100% - 2px) no-repeat;
}
.session-tab.active::after {
  content: '';
  position: absolute;
  left: 0;
  right: 0;
  bottom: 1px;
  height: 1px;
  background: var(--oc-primary);
  z-index: 1;
  pointer-events: none;
}
.tab-select {
  display: flex;
  align-items: center;
  min-width: 0;
  gap: 6px;
  height: 32px;
  padding: 0 7px 0 10px;
  color: var(--oc-secondary);
  background: transparent;
  border: 0;
  cursor: pointer;
  font-size: 12px;
}
.tab-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.tab-icon {
  display: grid;
  place-items: center;
  width: 16px;
  height: 16px;
  flex: none;
  color: var(--oc-muted);
}

.tab-protocol-icon,
.tab-close > svg {
  transform: translateY(1px);
}

.session-tab.active .tab-icon {
  color: var(--oc-primary);
}
.tab-close {
  display: grid;
  place-items: center;
  width: 18px;
  height: 20px;
  flex-shrink: 0;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--oc-muted);
  cursor: pointer;
  border-radius: 3px;
}
.tab-scroll {
  width: 24px;
  height: 30px;
  flex-shrink: 0;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--oc-secondary);
  font-size: 20px;
  cursor: pointer;
}
.tab-scroll:disabled {
  opacity: 0.3;
  cursor: default;
}
.session-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  min-height: 32px;
  flex-shrink: 0;
  padding: 0 10px 0 8px;
}

.session-actions:empty {
  display: none;
}

.tab-close:hover {
  background: var(--oc-hover);
}

.expand-panel {
  align-self: center;
  margin: 0 8px;
  font-size: 16px;
}

.workspace-label {
  align-self: center;
  padding: 0 18px;
  color: var(--oc-muted);
  font-size: 12px;
}

.session-panels {
  flex: 1;
  min-width: 0;
  min-height: 0;
  background: var(--oc-terminal);
}

.workspace-empty {
  height: 100%;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  color: #8a95a6;
}

.empty-workspace-logo {
  width: 48px;
  margin-bottom: 18px;
}

.workspace-empty h1 {
  color: #c1cad7;
  font-size: 16px;
  font-weight: 500;
  margin: 0 0 12px;
}

@media (max-width: 900px) {
  .terminal-workspace {
    max-height: var(--terminal-visible-height, 100%);
    padding-top: env(safe-area-inset-top);
    padding-right: env(safe-area-inset-right);
    padding-bottom: env(safe-area-inset-bottom);
    padding-left: env(safe-area-inset-left);
  }

  .resource-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1000;
    border: 0;
    background: rgb(0 0 0 / 48%);
    touch-action: none;
  }

  .resource-panel {
    position: fixed;
    inset: 0 auto 0 0;
    z-index: 1001;
    width: min(340px, calc(100vw - 32px));
    border-right: 1px solid var(--oc-border);
    padding-top: env(safe-area-inset-top);
    padding-bottom: env(safe-area-inset-bottom);
    padding-left: env(safe-area-inset-left);
    background: var(--oc-surface);
  }

  .resource-header {
    min-height: 56px;
    flex-shrink: 0;
  }

  .resource-tree {
    min-height: 0;
    overscroll-behavior: contain;
  }

  .host-row,
  .connection-row {
    height: auto;
    min-height: 44px;
  }

  .host-label,
  .connection-name,
  .resource-group-label {
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .resource-group-title {
    min-height: 44px;
    font-size: 12px;
  }

  .host-toggle {
    min-height: 44px;
  }

  .connection-row {
    font-size: 13px;
    padding-top: 8px;
    padding-bottom: 8px;
  }

  .icon-button {
    min-width: 44px;
    min-height: 44px;
  }

  .session-header {
    height: auto;
    min-height: 44px;
    flex-wrap: wrap;
  }

  .session-tabs,
  .tab-strip,
  .tab-select {
    height: 44px;
  }

  .session-tabs {
    flex-basis: calc(100% - 124px);
  }

  .session-header:not(.has-terminal-actions) .session-tabs {
    flex-basis: 0;
  }

  .tab-close,
  .tab-scroll {
    min-width: 32px;
    height: 44px;
  }

  .expand-panel {
    margin: 0;
  }

  .session-actions {
    flex: 1;
    justify-content: flex-end;
    min-height: 44px;
    border-top: 1px solid var(--oc-border);
  }

  .session-actions:not(:empty) + .copilot-toggle {
    border-top: 1px solid var(--oc-border);
  }

  .copilot-toggle {
    min-height: 44px;
  }

  .workspace-empty {
    padding: 16px;
    text-align: center;
  }
}
.choose-resource {
  min-height: 44px;
  padding: 0 16px;
  border: 0;
  border-radius: 4px;
  background: var(--oc-button-bg);
  color: var(--oc-text);
  cursor: pointer;
}
.choose-resource:hover:enabled {
  background: var(--oc-button-hover-bg);
}
.choose-resource:disabled {
  background: var(--oc-button-disabled-bg);
  color: var(--oc-button-disabled-ink);
  cursor: not-allowed;
}
</style>
