<script setup lang="ts">
import { tr } from '@/i18n'
import * as consoleRuntime from '@/consoleRuntime'
import { computed, onMounted, onUnmounted, ref, useId, watch } from 'vue'
import { formError } from '@/utils/forms'
import { useCopyFeedback } from '@/utils/useCopyFeedback'
import { useAlertDialog, confirmDialog, confirmServerIdentity } from '@/utils/dialogs'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import WorkspaceFiles from './WorkspaceFiles.vue'
import WorkspaceStatus from './WorkspaceStatus.vue'
import WorkspaceSeparator from './WorkspaceSeparator.vue'
import type { PanelWidth } from '@/utils/workspacePanels'
import AppIcon from './AppIcon.vue'
import { sshApi, type SSHHostKeyChange } from '@/apis/ssh'
import { useAppearance } from '@/stores/appearance'
import { terminalFonts, type TerminalFontFamily } from '@/terminalFonts'
import { useMediaQuery } from '@/utils/viewport'

import type { WorkspaceSelection } from '@/ai/workspaceContext'

const alertDialog = useAlertDialog()
const props = defineProps<{
  active: boolean
  canManageSSH: boolean
  hostId: string
  connectionId?: string
  agentId?: string
  windowsAgentFiles?: boolean
  statusPanel?: PanelWidth
  name: string
}>()
const emit = defineEmits<{
  status: [value: string]
  selectionChange: []
  copilotSelection: []
  resizeStatus: [width: number]
  dragging: [active: boolean]
}>()
const hasSelection = ref(false)
const compact = useMediaQuery('(max-width: 900px)')
const controlArmed = ref(false)
const terminalKeys = [
  { label: 'Esc', input: '\x1b' },
  { label: 'Tab', input: '\t' },
  { label: '↑', get name() { return tr('workspace.terminalSession.shangFangXiangJian') }, cursor: 'A' },
  { label: '↓', get name() { return tr('workspace.terminalSession.xiaFangXiangJian') }, cursor: 'B' },
  { label: '←', get name() { return tr('workspace.terminalSession.zuoFangXiangJian') }, cursor: 'D' },
  { label: '→', get name() { return tr('workspace.terminalSession.youFangXiangJian') }, cursor: 'C' },
] as const
const { preferences, effectivePersonalAppearance } = useAppearance()
const isWindows = /^Win/.test(navigator.platform)
const termEl = ref<HTMLElement>()
const backgroundURL = ref<string>()
const backgroundState = ref<'default' | 'loading' | 'ready' | 'failed'>('default')
const sharesWorkspaceWallpaper = computed(() => {
  const { terminal, workspace } = effectivePersonalAppearance.value.media
  return !terminal && !!workspace
})
const terminalAppearanceStyle = computed(() => {
  const appearance = effectivePersonalAppearance.value
  const mask = `rgba(24, 24, 24, ${appearance.terminal_mask_opacity / 100})`
  return {
    '--terminal-text-alpha': `${appearance.terminal_text_opacity}%`,
    backgroundColor: sharesWorkspaceWallpaper.value ? mask : undefined,
    backgroundImage: backgroundURL.value
      ? `linear-gradient(${mask}, ${mask}), url(${JSON.stringify(backgroundURL.value)})`
      : 'none',
  }
})
const state = ref('connecting')
const filesAvailable = computed(() => props.windowsAgentFiles ?? (state.value === 'connected'))
const showFiles = ref(false)
const filePanel = ref<InstanceType<typeof WorkspaceFiles>>()
function deactivateLeavingPanel(element: Element) {
  if (element instanceof HTMLElement) element.inert = true
}

async function closeFiles() {
  if (filePanel.value && !await filePanel.value.requestClose()) return
  showFiles.value = false
}
async function requestClose() {
  return await filePanel.value?.requestClose() ?? true
}
function close() {
  if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: 'close' }))
}
function getSelection(): WorkspaceSelection | undefined {
  const text = term?.getSelection() ?? ''
  return text.trim() ? { text } : undefined
}
function attachSelection() {
  const selection = getSelection()
  if (selection) emit('copilotSelection')
}
defineExpose({ requestClose, close, getSelection })
const showStatus = defineModel<boolean>('showStatus', { default: false })
const showTerminalKeys = computed(() => compact.value && props.active && !showFiles.value && !showStatus.value)
const statusPanelId = useId()
const { state: copyState, copy, reset: resetCopy } = useCopyFeedback()
const personalSpace = ref<{ state: string; path?: string; code?: string }>()
const confirmingMount = ref(false)
const mountRequested = ref(false)
const personalSpaceLabel = computed(() => {
  const value = personalSpace.value?.state
  if (!value) return ''
  if (state.value === 'disconnected') {
    const checkMount = ['mounting', 'mounted', 'unmounting', 'busy'].includes(value) ||
      ['cleanup_pending', 'mount_result_unknown', 'mount_not_confirmed', 'unmount_result_unknown'].includes(personalSpace.value?.code ?? '')
    return checkMount ? tr('workspace.terminalSession.geRenSpaceStatusWeiConfirm') : ''
  }
  if (value === 'busy' && personalSpace.value?.code === 'cleanup_pending') {
    return tr('workspace.terminalSession.daiXieZaiQingTuiChuZaiXieZai')
  }
  if (value === 'failed') {
    return {
      cleanup_pending: tr('workspace.terminalSession.geRenSpaceXieZaiResultWeiConfirm'),
      mount_namespace_unavailable: tr('workspace.terminalSession.geRenSpaceGuaZaiMingMingSpaceUnavailable'),
      root_required: tr('workspace.terminalSession.geRenSpaceGuaZaiXuYaoRootPermission'),
      cifs_utils_missing: tr('workspace.terminalSession.muBiaoQueShaoCifsGuaZaiGongJu'),
      umount_missing: tr('workspace.terminalSession.muBiaoQueShaoXieZaiGongJu'),
      mount_path_in_use: tr('workspace.terminalSession.geRenSpaceGuaZaiLuYiZhanYong'),
      storage_unavailable: tr('workspace.terminalSession.geRenSpaceCunChuUnavailable'),
      agent_updating: tr('common.forms.agentUpdating'),
      agent_unavailable: tr('workspace.terminalSession.agentUnavailableGeRenSpaceGuaZaiFailed'),
      mount_result_unknown: tr('workspace.terminalSession.geRenSpaceGuaZaiResultWeiConfirm'),
      mount_not_confirmed: tr('workspace.terminalSession.geRenSpaceGuaZaiResultWeiConfirm'),
      unmount_result_unknown: tr('workspace.terminalSession.geRenSpaceXieZaiResultWeiConfirm'),
    }[personalSpace.value?.code ?? ''] ?? tr('workspace.terminalSession.geRenSpaceGuaZaiFailed')
  }
  return {
    off: '',
    disabled: tr('workspace.terminalSession.manageYuanYiGuanBiGeSpaceGuaZai'),
    mounting: tr('workspace.terminalSession.geRenSpaceGuaZaiZhong'),
    mounted: tr('workspace.terminalSession.geRenSpaceYiGuaZai'),
    unsupported: tr('workspace.terminalSession.ciConnectionZanUnsupportedGeRenSpace'),
    unmounting: tr('workspace.terminalSession.geRenSpaceXieZaiZhong'),
    unmounted: tr('workspace.terminalSession.geRenSpaceWeiGuaZai'),
    busy: tr('workspace.terminalSession.geRenSpaceZhanYongZhong'),
  }[value] ?? tr('common.status.unknown')
})
const canMountSpace = computed(() =>
  !mountRequested.value && personalSpace.value?.code !== 'cleanup_pending' &&
  ['off', 'unmounted', 'failed'].includes(personalSpace.value?.state ?? ''),
)
const canUnmountSpace = computed(() =>
  mountRequested.value && ['mounted', 'failed', 'busy'].includes(personalSpace.value?.state ?? '') &&
  personalSpace.value?.code !== 'cleanup_pending',
)

async function mountPersonalSpace() {
  const current = socket
  if (confirmingMount.value || !canMountSpace.value || !current || current.readyState !== WebSocket.OPEN) return
  confirmingMount.value = true
  try {
    await confirmDialog(
      tr('workspace.terminalSession.guaZaiHouAssetManageYuanRenSpaceFile'),
      tr('workspace.terminalSession.guaZaiGeRenSpaceDao', { name: props.name }),
      { type: 'warning', confirmButtonText: tr('workspace.terminalSession.guaZai'), cancelButtonText: tr('workspace.terminalSession.cancel') },
    )
    if (socket !== current || current.readyState !== WebSocket.OPEN || state.value !== 'connected') return
    current.send(JSON.stringify({ type: 'personal_space_enable', confirmed: true }))
    mountRequested.value = true
    personalSpace.value = { state: 'mounting' }
  } catch {
    // Cancel leaves the terminal and its mount state untouched.
  } finally {
    confirmingMount.value = false
  }
}

function unmountPersonalSpace() {
  if (!canUnmountSpace.value || socket?.readyState !== WebSocket.OPEN) return
  socket.send(JSON.stringify({ type: 'personal_space_disable' }))
}

watch(() => personalSpace.value?.path, resetCopy)

async function copySpacePath() {
  const path = personalSpace.value?.path
  if (!path) return
  await copy(path)
  if (copyState.value === 'failed' && personalSpace.value?.path === path) {
    void alertDialog(path, tr('workspace.terminalSession.copyFailedQingShouDongCopyLuJing'))
  }
}
const latencyMs = ref<number>()
const latencyFailed = ref(false)
const remoteLatencyMs = ref<number>()
const latencyHint = computed(() => {
  const base = tr('workspace.terminalSession.liuLanQiJingPanelDaoYanChiRtt')
  return remoteLatencyMs.value === undefined ? base : tr('workspace.terminalSession.qiZhongPanelBeiKongHostJiPaiDui', { base, value: remoteLatencyMs.value })
})
const latencyTone = computed(() => {
  if (latencyFailed.value) return 'latency-slow'
  if (latencyMs.value === undefined) return 'latency-pending'
  return latencyMs.value < 100 ? 'latency-fast' : latencyMs.value < 250 ? 'latency-medium' : 'latency-slow'
})
let latencyTimer: ReturnType<typeof setTimeout> | undefined
let pendingProbe: { nonce: number; started: number } | undefined
let probeNonce = 0
let latencySupported = false
let term: Terminal | undefined
let fit: FitAddon | undefined
let socket: WebSocket | undefined
let observer: ResizeObserver | undefined
let terminalRow: HTMLElement | null | undefined
let fitFrame: number | undefined
let disposed = false
let attempt = 0
let fontRevision = 0
let removeIOSInputListeners: (() => void) | undefined

watch(() => effectivePersonalAppearance.value.media.terminal?.url, (url, _previous, cleanup) => {
  backgroundURL.value = undefined
  backgroundState.value = url ? 'loading' : 'default'
  if (!url) return
  const image = new Image()
  let cancelled = false
  image.onload = () => {
    if (cancelled || disposed) return
    backgroundURL.value = url
    backgroundState.value = 'ready'
  }
  image.onerror = () => {
    if (!cancelled && !disposed) backgroundState.value = 'failed'
  }
  cleanup(() => {
    cancelled = true
    image.onload = null
    image.onerror = null
    image.removeAttribute('src')
  })
  image.src = url
}, { immediate: true, flush: 'sync' })

function loadTerminalFont(size: number, family: TerminalFontFamily) {
  const name = terminalFonts[family].name
  return Promise.allSettled([
    document.fonts.load(`${size}px "${name}"`),
    document.fonts.load(`bold ${size}px "${name}"`),
  ])
}

function fitTerminal() {
  if (terminalRow) {
    const rowHeight = terminalRow.getBoundingClientRect().height
    if (rowHeight > 0) {
      termEl.value?.parentElement?.style.setProperty('--terminal-bottom-clearance', `${rowHeight / 2}px`)
    }
  }
  fit?.fit()
}

function scheduleFit() {
  if (!props.active || fitFrame !== undefined) return
  fitFrame = requestAnimationFrame(() => {
    fitFrame = undefined
    if (!disposed && props.active) fitTerminal()
  })
}

watch([() => preferences.value.terminal_font_size, () => preferences.value.terminal_font_family] as const, async ([size, family]) => {
  const revision = ++fontRevision
  await loadTerminalFont(size, family)
  if (disposed || revision !== fontRevision || !term) return
  term.options.fontFamily = terminalFonts[family].family
  term.options.fontSize = size
  scheduleFit()
})

function setState(value: string) {
  state.value = value
  if (value !== 'connected') controlArmed.value = false
  emit('status', value)
  if (value === 'connected' && latencySupported) startLatency()
  else stopLatency()
}

watch(() => props.active, scheduleFit)
watch(showTerminalKeys, (visible) => {
  if (!visible) controlArmed.value = false
})

function pressTerminalKey(key: typeof terminalKeys[number]) {
  if (!term) return
  if ('input' in key) {
    term.input(key.input)
  } else {
    const prefix = term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b['
    term.input(prefix + key.cursor)
  }
}

function applyTerminalControl(input: string) {
  if (!controlArmed.value) return input
  controlArmed.value = false

  const arrow = /^\x1b(?:\[|O)([ABCD])$/.exec(input)
  if (arrow) return '\x1b[1;5' + arrow[1]
  if (input === '\x7f') return '\b'
  if (input.length !== 1) return input

  const code = input.charCodeAt(0)
  if (code === 32 || (code >= 64 && code <= 95) || (code >= 97 && code <= 122)) {
    return String.fromCharCode(code & 31)
  }
  return input
}

function installIOSInputListeners(container: HTMLElement, textarea: HTMLTextAreaElement) {
  const { userAgent, platform, maxTouchPoints } = navigator
  if (!/iPhone|iPad|iPod/.test(userAgent) && !(platform === 'MacIntel' && maxTouchPoints > 1)) return

  const listeners = new AbortController()
  const options = { signal: listeners.signal }
  const capture = { ...options, capture: true }
  let compositionOwnsInput = false
  let compositionEndTimer: ReturnType<typeof setTimeout> | undefined

  textarea.addEventListener('compositionstart', () => {
    clearTimeout(compositionEndTimer)
    compositionOwnsInput = true
  }, options)
  textarea.addEventListener('compositionend', () => {
    // xterm reads the committed text on its own timer after compositionend.
    compositionEndTimer = setTimeout(() => {
      compositionOwnsInput = false
    }, 0)
  }, options)
  container.addEventListener('keydown', (event) => {
    if (event.target !== textarea || event.keyCode !== 229 || event.isComposing || compositionOwnsInput ||
      event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || Array.from(event.key).length !== 1) return

    // iOS can deliver insertText after xterm's 229 timer has already run.
    // Allow the native edit so xterm handles the input event directly.
    event.stopPropagation()
  }, capture)
  container.addEventListener('input', (event) => {
    // A skipped keydown can start an IME composition. Its commit can arrive
    // as insertText, which xterm's composition handler already sends.
    if (event.target === textarea && compositionOwnsInput &&
      event instanceof InputEvent && event.composed && event.inputType === 'insertText') {
      event.stopPropagation()
    }
  }, capture)
  removeIOSInputListeners = () => {
    listeners.abort()
    clearTimeout(compositionEndTimer)
  }
}

onMounted(async () => {
  await loadTerminalFont(preferences.value.terminal_font_size, preferences.value.terminal_font_family)
  if (disposed) return
  term = new Terminal({
    allowTransparency: true,
    cursorBlink: true,
    fontSize: preferences.value.terminal_font_size,
    fontFamily: terminalFonts[preferences.value.terminal_font_family].family,
    // The outer terminal surface owns the single background mask. Keeping the
    // xterm theme stable preserves application palette, cursor and selection.
    theme: { background: 'rgba(24, 24, 24, 0)', foreground: '#d7dce4', cursor: '#e6edf3', selectionBackground: '#34445d' },
    scrollback: 5000,
  })
  fit = new FitAddon()
  term.loadAddon(fit)
  term.open(termEl.value!)
  terminalRow = term.element?.querySelector<HTMLElement>('.xterm-rows > div')
  if (term.textarea) installIOSInputListeners(termEl.value!, term.textarea)
  term.onSelectionChange(() => {
    hasSelection.value = !!term?.hasSelection()
    emit('selectionChange')
  })
  term.attachCustomKeyEventHandler((event) => {
    if (isWindows && event.type !== 'keyup' && event.ctrlKey && !event.metaKey && !event.altKey && !event.isComposing) {
      const key = event.key.toLowerCase()
      // Leave the browser's default paste action enabled. xterm handles the resulting paste event.
      if (!event.shiftKey && key === 'v') return false
      if (event.shiftKey && key === 'c' && term?.hasSelection()) {
        event.preventDefault()
        // Dispatch the browser copy command so xterm supplies the selected text.
        if (event.type === 'keydown' && !event.repeat) document.execCommand('copy')
        return false
      }
    }
    if (event.type === 'keydown' && (event.ctrlKey || event.metaKey) && event.shiftKey && !event.altKey && event.code === 'KeyL' && term?.hasSelection()) {
      event.preventDefault()
      attachSelection()
      return false
    }
    return true
  })
  observer = new ResizeObserver(() => {
    if (terminalRow) scheduleFit()
    else if (props.active) fit?.fit()
  })
  observer.observe(termEl.value!)
  if (terminalRow) observer.observe(terminalRow)
  connect()
})

onUnmounted(() => {
  disposed = true
  attempt++
  if (fitFrame !== undefined) cancelAnimationFrame(fitFrame)
  observer?.disconnect()
  closeSocket()
  removeIOSInputListeners?.()
  term?.dispose()
})

function stopLatency() {
  clearTimeout(latencyTimer)
  pendingProbe = undefined
  latencyMs.value = undefined
  remoteLatencyMs.value = undefined
  latencyFailed.value = false
}

function startLatency() {
  stopLatency()
  const measure = () => {
    // Avoid repeatedly aligning with 3-second telemetry and UI refresh work.
    latencyTimer = setTimeout(measure, 2750 + Math.random() * 500)
    if (document.visibilityState === 'hidden') {
      pendingProbe = undefined
      latencyMs.value = undefined
      remoteLatencyMs.value = undefined
      latencyFailed.value = false
      return
    }
    if (pendingProbe) {
      if (performance.now() - pendingProbe.started < 6000) return
      pendingProbe = undefined
      latencyMs.value = undefined
      remoteLatencyMs.value = undefined
      latencyFailed.value = true
    }
    if (socket?.readyState !== WebSocket.OPEN) return
    probeNonce = (probeNonce % 0xffffffff) + 1
    pendingProbe = { nonce: probeNonce, started: performance.now() }
    socket.send(JSON.stringify({ type: 'latency_probe', nonce: probeNonce }))
  }
  measure()
}

function closeSocket() {
  latencySupported = false
  stopLatency()
  if (!socket) return
  socket.onopen = null
  socket.onmessage = null
  socket.onerror = null
  socket.onclose = null
  socket.close()
  socket = undefined
}

// 输入及尺寸监听仅安装一次，重连后发送到当前 socket。
let inputInstalled = false
function connect() {
  if (disposed) return
  closeSocket()
  const version = ++attempt
  const isSSH = !!props.connectionId
  fitTerminal()
  setState('connecting')
  personalSpace.value = undefined
  mountRequested.value = false
  const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
  const query = new URLSearchParams({ latency: '1', cols: String(term?.cols ?? 80), rows: String(term?.rows ?? 24) })
  if (isSSH) {
    query.set('host_id', props.hostId)
    query.set('connection_id', props.connectionId!)
  } else {
    query.set('agent', props.agentId!)
    query.set('personal_space', 'explicit')
  }
  const ws = new WebSocket(`${protocol}//${location.host}/api/ws/${isSSH ? 'ssh-terminal' : 'terminal'}?${query}`)
  socket = ws
  ws.binaryType = 'arraybuffer'
  let identityReviewStarted = false
  ws.onopen = () => {
    if (!isSSH) setState('connected')
  }
  ws.onmessage = (event) => {
    if (event.data instanceof ArrayBuffer) {
      term?.write(new Uint8Array(event.data))
      return
    }
    let control: SSHHostKeyChange & { type: string; message?: string; nonce?: number; ok?: boolean; remote_ms?: number; state?: string; path?: string; code?: string }
    try {
      control = JSON.parse(String(event.data))
    } catch {
      if (!isSSH) term?.write(String(event.data))
      return
    }
    if (control.type === 'latency_ready') {
      latencySupported = true
      sendResize()
      if (state.value === 'connected') startLatency()
      return
    }
    if (control.type === 'latency') {
      const pending = pendingProbe
      if (!pending || pending.nonce !== control.nonce) return
      latencyMs.value = control.ok ? Math.round(performance.now() - pending.started) : undefined
      remoteLatencyMs.value = control.ok && typeof control.remote_ms === 'number' ? Math.round(control.remote_ms) : undefined
      latencyFailed.value = !control.ok
      pendingProbe = undefined
      return
    }
    if (control.type === 'personal_space') {
      if (!isSSH && typeof control.state === 'string') {
        personalSpace.value = { state: control.state, path: control.path, code: control.code }
        if (['off', 'disabled', 'unmounted', 'unsupported'].includes(control.state) || control.code === 'mount_unavailable') mountRequested.value = false
      }
      return
    }
    if (control.type === 'error' && control.code === 'agent_updating') {
      setState('disconnected')
      term?.writeln(tr('common.forms.agentUpdating'))
      return
    }
    if (!isSSH) {
      term?.write(String(event.data))
      return
    }
    if (control.type === 'ready') {
      setState('connected')
    } else if (control.type === 'host_key_changed' && !identityReviewStarted) {
      identityReviewStarted = true
      setState('confirmation')
      void confirmHostKey(control, version)
    } else if (control.type === 'error') {
      setState('disconnected')
      term?.writeln(`\r\n${control.message ?? tr('workspace.terminalSession.sshConnectionFailed')}`)
    }
  }
  ws.onerror = () => {
    if (state.value === 'disconnected' || state.value === 'confirmation') return
    setState('disconnected')
    term?.writeln(tr('workspace.terminalSession.terminalConnectionChuCuo'))
  }
  ws.onclose = () => {
    if (state.value === 'disconnected' || state.value === 'confirmation') return
    setState('disconnected')
    term?.writeln(tr('workspace.terminalSession.connectionYiGuanBi'))
  }
  if (!inputInstalled) {
    inputInstalled = true
    term?.onData((input) => {
      if (socket?.readyState === WebSocket.OPEN && state.value === 'connected') {
        socket.send(new TextEncoder().encode(applyTerminalControl(input)))
      }
    })
    term?.onResize(() => sendResize())
  }
}

function sendResize() {
  if (socket?.readyState !== WebSocket.OPEN || state.value !== 'connected') return
  if (!props.connectionId && !latencySupported) return
  socket.send(JSON.stringify({ type: 'resize', cols: term?.cols ?? 80, rows: term?.rows ?? 24 }))
}

async function confirmHostKey(_observed: SSHHostKeyChange, version: number) {
  if (!props.canManageSSH) {
    setState('disconnected')
    void alertDialog(tr('workspace.terminalSession.fuWuQiShenFenFaDuiHouConfirm'), tr('workspace.terminalSession.sshConnectionYiDuanKai'))
    return
  }
  let review
  try {
    review = await sshApi.reviewHostKey(props.hostId, props.connectionId!)
  } catch (cause) {
    if (disposed || version !== attempt) return
    setState('disconnected')
    void alertDialog(formError(cause, tr('workspace.terminalSession.fuWuQiShenFenReadHouHeDui')), tr('workspace.terminalSession.sshConnectionYiDuanKai'))
    return
  }
  if (disposed || version !== attempt) return
  const confirmed = await confirmServerIdentity('SSH', review).then(() => true, () => false)
  if (disposed || version !== attempt) return
  if (!confirmed) {
    setState('disconnected')
    return
  }
  try {
    await sshApi.updateHostKey(props.hostId, props.connectionId!, {
      previous_host_key_sha256: review.previous, host_key_sha256: review.observed,
      host_key_algorithm: review.algorithm!, token: review.token,
    })
    if (!disposed && version === attempt) connect()
  } catch {
    if (!disposed && version === attempt) {
      setState('disconnected')
      void alertDialog(tr('workspace.terminalSession.weiUpdateFuWuQiShenReconnectHouConfirm'), tr('workspace.terminalSession.sshConnectionYiDuanKai'))
    }
  }
}
</script>

<template>
  <div class="session">
    <Teleport v-if="active" to="#workspace-session-actions">
      <button v-if="hasSelection" class="session-action" :title="tr('workspace.terminalSession.tianJiaXuanQuDaoCopilotCtrlShiftL')" :aria-label="tr('workspace.terminalSession.tianJiaTerminalXuanQuDaoCopilot')" @click="attachSelection">
        <AppIcon name="brain" :size="15" />
      </button>
      <button
        v-if="consoleRuntime.showTerminalFiles"
        class="session-action"
        :class="{ selected: showFiles }"
        :aria-pressed="showFiles"
        :disabled="!filesAvailable"
        :title="tr('workspace.terminalSession.file')"
        :aria-label="tr('workspace.terminalSession.file')"
        @click="showFiles ? closeFiles() : (showFiles = true)"
      >
        <AppIcon name="folder" :size="15" />
      </button>
      <button
        class="session-action"
        :class="{ selected: showStatus }"
        :aria-pressed="showStatus"
        :title="tr('workspace.terminalSession.status')"
        :aria-label="tr('workspace.terminalSession.status')"
        @click="showStatus = !showStatus"
      >
        <AppIcon name="chart" :size="15" />
      </button>
      <span
        class="session-state"
        :class="state === 'connected' ? latencyTone : state"
        :title="state === 'connected' ? latencyHint : undefined"
      >
        <template v-if="state === 'connected'">
          {{ latencyFailed ? tr('workspace.terminalSession.yanChiTimeout') : latencyMs === undefined ? tr('workspace.terminalSession.ceLiangZhong') : `${latencyMs} ms` }}
        </template>
        <template v-else>
          {{ { connecting: tr('workspace.terminalSession.connectionZhong'), disconnected: tr('workspace.terminalSession.yiDuanKai'), confirmation: tr('workspace.terminalSession.daiConfirm') }[state] }}
        </template>
      </span>
      <button v-if="state === 'disconnected'" class="session-action" :title="tr('workspace.terminalSession.reconnect')" :aria-label="tr('workspace.terminalSession.reconnect')" @click="connect">
        <AppIcon name="refresh" :size="14" />
      </button>
    </Teleport>
    <div v-if="!connectionId && personalSpace && (state === 'connected' || personalSpaceLabel)" class="personal-space-state">
      <span v-if="personalSpaceLabel" role="status">{{ personalSpaceLabel }}</span>
      <template v-if="state === 'connected'">
        <template v-if="personalSpace.state === 'mounted' && personalSpace.path">
          <code :title="personalSpace.path">{{ personalSpace.path }}</code>
          <button class="space-control copy-path" aria-live="polite" @click="copySpacePath">{{ copyState === 'copied' ? tr('workspace.terminalSession.copied') : tr('workspace.terminalSession.copyLuJing') }}</button>
        </template>
        <button v-if="canMountSpace" class="space-control" :disabled="confirmingMount" @click="mountPersonalSpace">{{ tr('workspace.terminalSession.guaZaiGeRenSpace') }}</button>
        <button v-if="canUnmountSpace" class="space-control" @click="unmountPersonalSpace">{{ tr('workspace.terminalSession.xieZaiGeRenSpace') }}</button>
      </template>
    </div>
    <div class="session-body">
      <div
        class="session-terminal"
        :class="{ 'session-terminal--workspace-wallpaper': active && sharesWorkspaceWallpaper }"
        data-testid="session-terminal"
        :data-background-state="sharesWorkspaceWallpaper ? 'ready' : backgroundState"
        :style="terminalAppearanceStyle"
      >
        <div
          ref="termEl"
          class="terminal-viewport"
          @focusout="controlArmed = false"
          @paste.capture="controlArmed = false"
          @compositionstart.capture="controlArmed = false"
        />
      </div>
      <Transition :name="compact ? 'workspace-slide-right' : 'workspace-dock'" @before-leave="deactivateLeavingPanel">
        <aside v-if="showStatus" :id="statusPanelId" class="status-panel" :class="{ overlay: compact }" :aria-label="tr('workspace.terminalSession.systemStatus')"
          :style="statusPanel ? { '--workspace-panel-width': `${statusPanel.width}px` } : undefined">
          <WorkspaceSeparator
            v-if="active && !compact && !showFiles && statusPanel"
            side="right"
            :label="tr('workspace.terminalSession.diaoZhengSystemStatusLanKuanDu')"
            :controls="statusPanelId"
            :panel="statusPanel"
            @resize="emit('resizeStatus', $event)"
            @dragging="emit('dragging', $event)"
          />
          <div class="workspace-panel-viewport">
            <header v-if="compact" class="drawer-heading">
              <button :aria-label="tr('workspace.terminalSession.guanBiSystemStatus')" class="panel-close" @click="showStatus = false">
                <AppIcon name="close" :size="20" />
              </button>
              <span>{{ tr('workspace.terminalSession.systemStatus') }}</span>
            </header>
            <WorkspaceStatus :key="`${hostId}:${connectionId ?? 'agent'}`" :host-id="hostId" :connection-id="connectionId" :active="active && state === 'connected'" :disconnected="state === 'disconnected'" />
          </div>
        </aside>
      </Transition>
      <Transition name="workspace-slide-right" @before-leave="deactivateLeavingPanel">
        <aside
          v-if="showFiles"
          class="files-drawer"
          :aria-label="tr('workspace.terminalSession.fileManage')"
          tabindex="-1"
          @pointerdown.capture="term?.blur()"
        >
          <header class="drawer-heading">
            <button :aria-label="tr('workspace.terminalSession.guanBiFileManage')" class="panel-close" @click="closeFiles">
              <AppIcon name="close" :size="16" />
            </button>
            <span>{{ tr('workspace.terminalSession.file') }}</span>
          </header>
          <WorkspaceFiles
            ref="filePanel"
            :connected="filesAvailable"
            :target="{ hostId, connectionId, agentId: connectionId ? undefined : agentId }"
            :label="name"
          />

        </aside>
      </Transition>
    </div>
    <div
      v-if="showTerminalKeys"
      class="terminal-keys"
      role="group"
      :aria-label="tr('workspace.terminalSession.terminalKuaiJieJian')"
      @mousedown.prevent
    >
      <button
        type="button"
        :aria-pressed="controlArmed"
        :disabled="state !== 'connected'"
        @click="controlArmed = !controlArmed"
      >Ctrl</button>
      <button
        v-for="key in terminalKeys"
        :key="key.label"
        type="button"
        :aria-label="'name' in key ? key.name : undefined"
        :disabled="state !== 'connected'"
        @click="pressTerminalKey(key)"
      >{{ key.label }}</button>
    </div>
  </div>
</template>

<style scoped>
.session {
  height: 100%;
  display: flex;
  flex-direction: column;
  min-height: 0;
}

.session-action {
  display: grid;
  place-items: center;
  width: 26px;
  height: 26px;
  flex-shrink: 0;
  padding: 0;
  border: 0;
  border-radius: 4px;
  color: var(--oc-secondary);
  background: transparent;
  cursor: pointer;
}
.session-action:hover,
.session-action.selected {
  color: #8ab7ee;
  background: color-mix(in srgb, #253044 var(--wallpaper-strong, 100%), transparent);
}
.session-action:disabled {
  opacity: 0.4;
  cursor: default;
}
.session-state {
  min-inline-size: 7ch;
  margin-inline-start: 4px;
  white-space: nowrap;
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  color: var(--oc-muted);
}
.latency-fast {
  color: #58b39a;
}
.latency-medium,
.connecting,
.confirmation {
  color: #d9ad68;
}
.latency-slow {
  color: #ed7c7c;
}

.session-body {
  position: relative;
  display: flex;
  flex: 1;
  min-height: 0;
  min-width: 0;
  overflow: hidden;
}

.terminal-keys {
  display: grid;
  grid-template-columns: repeat(7, minmax(0, 1fr));
  flex-shrink: 0;
  padding: 2px 4px;
  border-top: 1px solid var(--oc-border);
  background: var(--oc-surface);
  user-select: none;
}

.terminal-keys button {
  min-width: 0;
  min-height: 44px;
  padding: 0;
  border: 0;
  border-radius: 4px;
  color: var(--oc-text);
  background: transparent;
  font: inherit;
  font-size: 14px;
  touch-action: manipulation;
}

.terminal-keys button:is([aria-pressed='true'], :active:not(:disabled)) {
  color: var(--oc-primary);
  background: var(--oc-selected);
}

.terminal-keys button:disabled {
  color: var(--oc-muted);
}

.personal-space-state {
  display: flex;
  align-items: center;
  gap: 12px;
  min-height: 32px;
  padding: 5px 12px;
  border-bottom: 1px solid var(--oc-border);
  color: var(--oc-secondary);
  font-size: 12px;
}

.personal-space-state > span,
.space-control {
  flex-shrink: 0;
}

.personal-space-state code {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.space-control {
  border: 0;
  padding: 0;
  color: #8ab7ee;
  background: transparent;
  font: inherit;
  cursor: pointer;
}

.copy-path {
  min-inline-size: 4em;
}

.space-control:disabled {
  opacity: 0.5;
  cursor: default;
}

.status-panel {
  position: relative;
  width: var(--workspace-visible-width, var(--workspace-panel-width));
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--oc-bg);
  min-width: 0;
  min-height: 0;
}

.files-drawer {
  position: absolute;
  right: 0;
  top: 0;
  bottom: 0;
  width: 660px;
  max-width: 100%;
  display: flex;
  flex-direction: column;
  min-height: 0;
  z-index: 4;
  border-radius: 0;
  background: #202020;
  box-shadow: -6px 0 18px #0006;
  overflow: hidden;
}

.drawer-heading {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
  height: 40px;
  padding: 0 12px;
  border-bottom: 1px solid var(--oc-border);
  font-size: 12px;
  font-weight: 600;
}

.panel-close {
  display: grid;
  place-items: center;
  border: 0;
  padding: 4px;
  background: transparent;
  color: var(--oc-muted);
  cursor: pointer;
}

.panel-disconnected {
  padding: 20px;
  color: var(--oc-muted);
  font-size: 12px;
}

@media (max-width: 900px) {
  .session-action,
  .panel-close {
    min-width: 40px;
    min-height: 40px;
  }

  .drawer-heading {
    min-height: 48px;
  }

  .status-panel {
    position: absolute;
    inset: 0;
    z-index: 3;
    width: 100%;
    border-left: 1px solid var(--oc-border);
    max-width: 100%;
    overflow: hidden;
  }

  .personal-space-state {
    flex-wrap: wrap;
  }

  .personal-space-state code {
    white-space: normal;
    overflow-wrap: anywhere;
  }
}

.session-terminal {
  flex: 1;
  min-height: 0;
  min-width: 0;
  /* FitAddon measures its direct parent's border box. Reserve vertical space outside it. */
  padding-block: 8px var(--terminal-bottom-clearance, 0px);
  background-color: #181818;
  background-position: center;
  background-size: cover;
  background-repeat: no-repeat;
  -webkit-text-fill-color: currentColor;
  text-decoration-color: currentColor;
  overflow: hidden;
}

.terminal-viewport {
  height: 100%;
  padding-inline: 8px;
}

.session-terminal :deep(.xterm-viewport) {
  background-color: transparent;
}

/* Preserve xterm's rail, hit target and drag handling. Style only the visible thumb. */
.session-terminal :deep(.xterm .xterm-scrollable-element > .scrollbar.vertical > .slider) {
  background: transparent;
}

.session-terminal :deep(.xterm-scrollable-element > .scrollbar.vertical > .slider::before) {
  position: absolute;
  inset-block: 0;
  inset-inline-end: 2px;
  width: 4px;
  border-radius: 99px;
  background: var(--oc-scrollbar-thumb);
  pointer-events: none;
  forced-color-adjust: none;
  content: '';
}

.session-terminal :deep(.xterm-scrollable-element > .scrollbar.vertical > .slider:is(:hover, .active)::before) {
  width: 6px;
  background: var(--oc-scrollbar-hover);
}

/* xterm's DOM cells retain their own ANSI foreground and background colors.
   Apply opacity to each glyph instead of fading the terminal, cursor or selection. */
.session-terminal :deep(.xterm-rows span),
.session-terminal :deep(.composition-view) {
  -webkit-text-fill-color: color-mix(in srgb, currentColor var(--terminal-text-alpha), transparent);
  text-decoration-color: color-mix(in srgb, currentColor var(--terminal-text-alpha), transparent);
}
</style>
