<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Guacamole, { type Client, type Keyboard } from '@/vendor/guacamole/common.js'
import { rdpApi } from '@/apis/rdp'
import { formError } from '@/utils/forms'
import { useAuth } from '@/stores/auth'
import { confirmServerIdentity } from '@/utils/dialogs'
import { modifiers, shortcutKeys } from '@/vnc/keyboard'
import { bindTrackpad } from '@/vnc/trackpad'
import { useMediaQuery } from '@/utils/viewport'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ hostId: string; connectionId: string; active: boolean; autoConnect?: boolean }>()
const narrowTools = useMediaQuery('(max-width: 650px)')
const { user } = useAuth()
let connectionAttempt = 0
let reviewingIdentity = false
const fieldID = `rdp-${props.hostId}`
const viewer = ref<HTMLElement>()
const viewport = ref<HTMLElement>()
const remoteClipboard = ref<HTMLTextAreaElement>()
const status = ref<'loading' | 'idle' | 'connecting' | 'connected' | 'disconnected'>('loading')
const message = ref('')
const available = ref(false)
const spaceAvailable = ref(false)
const spaceStatus = ref<'unknown' | 'ready' | 'unavailable'>('unknown')
const toolLabels = { get display() { return tr('workspace.rdpSession.xianShiMoShi') }, get mouse() { return tr('workspace.rdpSession.shuBiaoMoShi') }, get keys() { return tr('workspace.rdpSession.zuHeJian') }, get clipboard() { return tr('workspace.rdpSession.jianTieBan') } }
const tool = ref<keyof typeof toolLabels>()
const followPane = ref(false)
const relative = ref(false)
const pointer = ref<{ x: number; y: number }>()
const copiedText = ref('')
const sendText = ref('')
const clipboardStatus = ref('')
const shortcut = ref('Tab')
const selectedModifiers = ref<string[]>([])
let client: Client | undefined
let keyboard: Keyboard | undefined
let observer: ResizeObserver | undefined
let unbindTrackpad: (() => void) | undefined
let mounted = true
let lastSentSize = ''

async function load() {
  status.value = 'loading'
  message.value = ''
  try {
    const access = await rdpApi.access(props.hostId, props.connectionId)
    if (!mounted) return
    available.value = access.available
    spaceAvailable.value = access.personal_space_available
    status.value = 'idle'
    if (!access.available) message.value = tr('workspace.rdpSession.rdpFuWuWeiJiuXuXiManageYuan')
  } catch (cause) {
    if (!mounted) return
    available.value = false
    message.value = formError(cause)
    status.value = 'disconnected'
  }
}

function fit() {
  if (!client || !viewport.value || status.value !== 'connected') return
  const display = client.getDisplay()
  const width = Math.max(320, Math.min(7680, Math.floor(viewport.value.clientWidth)))
  const height = Math.max(200, Math.min(4320, Math.floor(viewport.value.clientHeight)))
  const size = `${width}x${height}`
  if (followPane.value && props.active && lastSentSize !== size) {
    lastSentSize = size
    client.sendSize(width, height)
  }
  display.scale(Math.min(width / Math.max(1, display.getWidth()), height / Math.max(1, display.getHeight())))
}

function clearSensitiveState() {
  spaceStatus.value = 'unknown'
  copiedText.value = ''
  sendText.value = ''
  clipboardStatus.value = ''
  pointer.value = undefined
  tool.value = undefined
}

function dispose() {
  lastSentSize = ''
  keyboard?.reset()
  if (keyboard) keyboard.onkeydown = keyboard.onkeyup = null
  keyboard = undefined
  const previous = client
  client = undefined
  previous?.disconnect()
  viewer.value?.replaceChildren()
  clearSensitiveState()
}

function connect(shareSpace = true) {
  if (!viewer.value || !available.value || status.value === 'connecting') return
  const attempt = ++connectionAttempt
  dispose()
  status.value = 'connecting'
  message.value = ''
  const url = new URL(`/api/ws/rdp/${encodeURIComponent(props.hostId)}/${encodeURIComponent(props.connectionId)}`, location.href)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  const tunnel = new Guacamole.WebSocketTunnel(url.toString())
  const current = new Guacamole.Client(tunnel)
  client = current
  const receive = tunnel.oninstruction
  tunnel.oninstruction = (opcode, parameters) => {
    if (client !== current) return
    if (opcode === 'opscairn-certificate-changed') {
      void confirmCertificate(attempt, shareSpace)
      return
    }
    if (opcode === 'opscairn-space-status') {
      if (parameters.length !== 1 || (parameters[0] !== 'ready' && parameters[0] !== 'unavailable')) {
        current.disconnect()
        return
      }
      spaceStatus.value = parameters[0]
      return
    }
    receive?.(opcode, parameters)
  }
  const display = current.getDisplay()
  const element = display.getElement()
  viewer.value.append(element)
  display.onresize = fit
  const mouse = new Guacamole.Mouse(element)
  const touch = new Guacamole.Mouse.Touchscreen(element)
  const onMouse = (state: unknown) => {
    if (client === current && props.active && status.value === 'connected') current.sendMouseState(state, true)
  }
  for (const input of [mouse, touch]) input.onmousedown = input.onmouseup = input.onmousemove = onMouse
  keyboard = new Guacamole.Keyboard(viewer.value)
  keyboard.onkeydown = (keysym) => {
    if (client !== current || !props.active || status.value !== 'connected') return true
    current.sendKeyEvent(1, keysym)
    return false
  }
  keyboard.onkeyup = (keysym) => {
    if (client === current && status.value === 'connected') current.sendKeyEvent(0, keysym)
  }
  const onError = (error: { message: string }) => {
    if (client !== current) return
    message.value = error.message === 'agent_updating'
      ? tr('common.forms.agentUpdating')
      : error.message || tr('workspace.rdpSession.rdpConnectionFailedQingJianChaJieFuWu')
  }
  current.onerror = onError
  tunnel.onerror = () => {
    if (!message.value) onError({ message: tr('workspace.rdpSession.rdpConnectionYiDuanKaiQingMuBiaoStatus') })
  }
  tunnel.onstatechange = (state) => {
    if (state === Guacamole.Tunnel.State.CLOSED && client === current) current.disconnect()
  }
  current.onstatechange = (state) => {
    if (client !== current) return
    if (state === 3) {
      status.value = 'connected'
      void nextTick(() => {
        fit()
        if (props.active) viewer.value?.focus({ preventScroll: true })
      })
    } else if (state === 5) {
      keyboard?.reset()
      status.value = 'disconnected'
      clearSensitiveState()
      if (!message.value) message.value = tr('workspace.rdpSession.rdpSessionYiDuanKai')
    }
  }
  current.onclipboard = (stream, mimetype) => {
    if (mimetype !== 'text/plain') {
      stream.sendAck('Unsupported clipboard', 256)
      return
    }
    let text = ''
    let bytes = 0
    let overflow = false
    const reader = new Guacamole.StringReader(stream)
    reader.ontext = (chunk) => {
      bytes += new TextEncoder().encode(chunk).byteLength
      if (bytes > 256 * 1024) {
        overflow = true
        text = ''
        copiedText.value = ''
        clipboardStatus.value = tr('workspace.rdpSession.yuanDuanJianTieBanChaoGuo256Kib')
        stream.sendAck('Clipboard too large', 781)
      } else if (!overflow) {
        text += chunk
        stream.sendAck('OK', 0)
      }
    }
    reader.onend = () => {
      if (client === current && !overflow) copiedText.value = text
    }
    stream.sendAck('OK', 0)
  }
  current.connect(shareSpace ? '' : 'space=0')
}

async function confirmCertificate(attempt: number, shareSpace: boolean) {
  if (user.value?.role !== 'admin' || reviewingIdentity) return
  reviewingIdentity = true
  try {
    const review = await rdpApi.reviewCertificate(props.hostId, props.connectionId)
    if (!mounted || attempt !== connectionAttempt) return
    const confirmed = await confirmServerIdentity('RDP', review).then(() => true, () => false)
    if (!confirmed || !mounted || attempt !== connectionAttempt) return
    await rdpApi.confirmCertificate(props.hostId, props.connectionId, review.token)
    if (mounted && attempt === connectionAttempt) connect(shareSpace)
  } catch (cause) {
    if (mounted && attempt === connectionAttempt) message.value = formError(cause)
  } finally {
    reviewingIdentity = false
  }
}

function disconnect() {
  connectionAttempt++
  dispose()
  status.value = 'disconnected'
  message.value = tr('workspace.rdpSession.rdpSessionYiDuanKai')
}

function sendClipboard() {
  if (!client || status.value !== 'connected') return
  if (new TextEncoder().encode(sendText.value).byteLength > 256 * 1024) {
    clipboardStatus.value = tr('workspace.rdpSession.daiFaSongTextChaoGuo256Kib')
    return
  }
  const writer = new Guacamole.StringWriter(client.createClipboardStream('text/plain'))
  writer.sendText(sendText.value)
  writer.sendEnd()
  clipboardStatus.value = tr('workspace.rdpSession.yiSubmitGeiYuanDuanJianTieBan')
}

async function copyClipboard() {
  try {
    await navigator.clipboard.writeText(copiedText.value)
    clipboardStatus.value = tr('workspace.rdpSession.yiCopyDaoBenJi')
  } catch {
    remoteClipboard.value?.select()
    clipboardStatus.value = tr('workspace.rdpSession.qingShiYongSystemCopyKuaiJieJian')
  }
}

function sendShortcut(names: string[], keyName: string) {
  const current = client
  const key = shortcutKeys.find((item) => item.name === keyName)
  if (!current || !key || status.value !== 'connected') return
  const held = modifiers.filter((item) => names.includes(item.name))
  try {
    for (const item of held) current.sendKeyEvent(1, item.keysym)
    const keysym = names.includes('Shift') && /^[A-Z]$/.test(key.name) ? key.name.charCodeAt(0) : key.keysym
    current.sendKeyEvent(1, keysym)
    current.sendKeyEvent(0, keysym)
  } finally {
    for (const item of held.reverse()) current.sendKeyEvent(0, item.keysym)
    viewer.value?.focus({ preventScroll: true })
  }
}

watch([followPane, () => props.active], async () => {
  if (!props.active) keyboard?.reset()
  await nextTick()
  fit()
})

onMounted(() => {
  observer = new ResizeObserver(fit)
  if (viewport.value) observer.observe(viewport.value)
  if (viewer.value) unbindTrackpad = bindTrackpad(viewer.value, () => relative.value && status.value === 'connected', (point) => { pointer.value = point })
  void load().then(() => {
    if (props.autoConnect && available.value && !spaceAvailable.value && mounted) connect(false)
  })
})
onBeforeUnmount(() => {
  connectionAttempt++
  mounted = false
  observer?.disconnect()
  unbindTrackpad?.()
  dispose()
})
</script>

<template>
  <section class="rdp-session" :aria-label="tr('workspace.rdpSession.rdpYuanChengZhuoMian')">
    <div ref="viewport" class="rdp-display">
      <div ref="viewer" class="rdp-viewer" tabindex="0" :aria-label="tr('workspace.rdpSession.rdpZhuoMianInputQu')" @pointerdown="viewer?.focus({ preventScroll: true })" @blur="keyboard?.reset()" />
      <div v-if="status === 'connected' && spaceStatus === 'unavailable'" class="rdp-space-notice" role="status">{{ tr('workspace.rdpSession.geRenSpaceWeiGuaZai') }}</div>
      <span v-if="relative && pointer" class="rdp-pointer" :style="{ left: `${pointer.x}px`, top: `${pointer.y}px` }" aria-hidden="true" />
      <div v-if="status !== 'connected'" class="rdp-cover">
        <div class="rdp-status">
          <AppIcon name="desktop" :size="24" />
          <p role="status">{{ status === 'loading' ? tr('workspace.rdpSession.ongoingReadConnectionConfig') : status === 'connecting' ? tr('workspace.rdpSession.ongoingConnectionRdp') : message || tr('workspace.rdpSession.rdpZhuoMian') }}</p>
          <p v-if="available && spaceAvailable && status !== 'connecting'" class="rdp-space-note">{{ tr('workspace.rdpSession.connectionHouTongYiWindowsZhangGeRenSpace') }}</p>
          <el-button v-if="available && status !== 'connecting'" type="primary" @click="connect()">{{ status === 'disconnected' ? tr('workspace.rdpSession.reconnect') : tr('workspace.rdpSession.connect') }}</el-button>
          <el-button v-else-if="status === 'connecting'" @click="disconnect">{{ tr('workspace.rdpSession.cancelConnection') }}</el-button>
          <el-button v-else-if="status !== 'loading'" @click="load">{{ tr('workspace.rdpSession.retry') }}</el-button>
        </div>
      </div>
    </div>
    <aside v-if="tool && status === 'connected'" class="rdp-tools"
      :role="narrowTools ? 'dialog' : undefined" :aria-label="toolLabels[tool]">
      <button type="button" class="rdp-tool-close" :aria-label="tr('workspace.rdpSession.guanBiGongJu')" @click="tool = undefined">×</button>
      <template v-if="tool === 'display'">
        <h2>{{ tr('workspace.rdpSession.xianShiMoShi') }}</h2>
        <label><input v-model="followPane" type="radio" :name="`${fieldID}-display`" :value="false" /> {{ tr('workspace.rdpSession.dengBiSuoFang') }}</label>
        <label><input v-model="followPane" type="radio" :name="`${fieldID}-display`" :value="true" /> {{ tr('workspace.rdpSession.genSuiChuangGe') }}</label>
      </template>
      <template v-else-if="tool === 'mouse'">
        <h2>{{ tr('workspace.rdpSession.shuBiaoMoShi') }}</h2>
        <label><input v-model="relative" type="radio" :value="false" /> {{ tr('workspace.rdpSession.zhiChu') }}</label>
        <label><input v-model="relative" type="radio" :value="true" /> {{ tr('workspace.rdpSession.xiangDuiChuKongBan') }}</label>
        <p v-if="relative">{{ tr('workspace.rdpSession.huaDongYiDongZhiZhenDianZhongJi') }}</p>
      </template>
      <template v-else-if="tool === 'keys'">
        <h2>{{ tr('workspace.rdpSession.zuHeJian') }}</h2>
        <div class="rdp-presets">
        <el-button size="small" @click="sendShortcut(['Ctrl', 'Alt'], 'Delete')">Ctrl + Alt + Del</el-button>
        <el-button size="small" @click="sendShortcut(['Alt'], 'Tab')">Alt + Tab</el-button>
        </div>
        <fieldset>
          <legend>{{ tr('workspace.rdpSession.ziDingYiZuHeJian') }}</legend>
          <label v-for="modifier in modifiers" :key="modifier.name"><input v-model="selectedModifiers" type="checkbox" :value="modifier.name" /> {{ modifier.name }}</label>
        </fieldset>
        <select v-model="shortcut" :aria-label="tr('workspace.rdpSession.zhuJian')"><option v-for="key in shortcutKeys" :key="key.name">{{ key.name }}</option></select>
        <el-button size="small" type="primary" @click="sendShortcut(selectedModifiers, shortcut)">{{ tr('workspace.rdpSession.faSongZuHeJian') }}</el-button>
      </template>
      <template v-else>
        <h2>{{ tr('workspace.rdpSession.jianTieBan') }}</h2>
        <label :for="`${fieldID}-clipboard-in`">{{ tr('workspace.rdpSession.laiZiYuanDuan') }}</label>
        <textarea :id="`${fieldID}-clipboard-in`" ref="remoteClipboard" :value="copiedText" readonly rows="4" />
        <el-button size="small" :disabled="!copiedText" @click="copyClipboard">{{ tr('workspace.rdpSession.copyDaoBenJi') }}</el-button>
        <label :for="`${fieldID}-clipboard-out`">{{ tr('workspace.rdpSession.faSongDaoYuanDuan') }}</label>
        <textarea :id="`${fieldID}-clipboard-out`" v-model="sendText" rows="4" />
        <el-button size="small" type="primary" @click="sendClipboard">{{ tr('workspace.rdpSession.faSongText') }}</el-button>
        <p v-if="clipboardStatus" role="status">{{ clipboardStatus }}</p>
      </template>
    </aside>
    <div class="rdp-toolbar" role="group" :aria-label="tr('workspace.rdpSession.rdpZhuoMianGongJu')">
      <button v-for="(label, name) in toolLabels" :key="name" type="button" :title="label" :aria-label="label" :aria-expanded="tool === name" :disabled="status !== 'connected'" @click="tool = tool === name ? undefined : name">
        <AppIcon :name="name === 'display' ? 'desktop' : name === 'keys' ? 'keyboard' : name" :size="19" />
      </button>
      <button type="button" :title="tr('workspace.rdpSession.duanKaiConnection')" :aria-label="tr('workspace.rdpSession.duanKaiConnection')" :disabled="status !== 'connected'" @click="disconnect"><AppIcon name="disconnect" :size="19" /></button>
    </div>
  </section>
</template>

<style scoped>
.rdp-session {
  position: relative;
  height: 100%;
  display: flex;
  background: var(--oc-terminal);
}

.rdp-display {
  flex: 1;
  min-width: 0;
  position: relative;
  overflow: hidden;
}

.rdp-viewer,
.rdp-cover {
  position: absolute;
  inset: 0;
}

.rdp-viewer {
  touch-action: none;
}

.rdp-cover {
  display: grid;
  place-items: center;
  color: var(--oc-text);
  background: var(--oc-bg);
  padding: 16px;
}

.rdp-status {
  display: grid;
  justify-items: center;
  gap: 12px;
  text-align: center;
}

.rdp-toolbar {
  display: flex;
  flex: none;
  flex-direction: column;
  padding: 6px;
  gap: 4px;
  background: var(--oc-surface);
  border-left: 1px solid var(--oc-border);
}

.rdp-toolbar button {
  display: grid;
  place-items: center;
  width: 34px;
  height: 34px;
  padding: 0;
  color: var(--oc-secondary);
  background: transparent;
  border: 0;
  border-radius: 6px;
  cursor: pointer;
}

.rdp-toolbar button:not(:disabled):hover,
.rdp-toolbar button[aria-expanded="true"] {
  color: var(--oc-text);
  background: var(--oc-bg);
}

.rdp-toolbar button:disabled {
  opacity: .4;
  cursor: default;
}

.rdp-tools {
  flex: none;
  width: min(240px, calc(100% - 70px));
  padding: 12px;
  overflow: auto;
  color: var(--oc-text);
  background: var(--oc-surface);
  border-left: 1px solid var(--oc-border);
  font-size: 13px;
}

.rdp-presets {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.rdp-presets .el-button + .el-button {
  margin-left: 0;
}

.rdp-tools h2 {
  font-size: 14px;
  margin: 0 0 12px;
}

.rdp-tools p {
  margin: 6px 0 12px;
  color: var(--oc-secondary);
}

.rdp-tools label {
  display: block;
  margin: 8px 0 4px;
}

.rdp-tools input {
  vertical-align: middle;
}

.rdp-tools textarea,
.rdp-tools select,
.rdp-status input {
  padding: 6px 8px;
  color: var(--oc-text);
  background: var(--oc-bg);
  border: 1px solid var(--oc-border);
  border-radius: 6px;
}

.rdp-tools textarea {
  box-sizing: border-box;
  display: block;
  width: 100%;
  margin-bottom: 6px;
  resize: vertical;
}

.rdp-tools fieldset {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 10px;
  margin: 12px 0 8px;
  padding: 4px 8px;
  border: 1px solid var(--oc-border);
}

.rdp-tools select {
  margin: 0 5px 6px 0;
}

.rdp-pointer {
  position: absolute;
  width: 10px;
  height: 10px;
  translate: -5px -5px;
  border: 2px solid #fff;
  border-radius: 50%;
  box-shadow: 0 0 0 1px #111;
  pointer-events: none;
}

.rdp-tool-close {
  float: right;
  color: var(--oc-secondary);
  background: transparent;
  border: 0;
  cursor: pointer;
  font-size: 20px;
}

.rdp-tools-overlay {
  position: absolute;
  z-index: 1;
  inset: 0 47px auto auto;
  max-height: 100%;
  border-bottom: 1px solid var(--oc-border);
}

@media (max-width: 650px) {
  .rdp-toolbar button,
  .rdp-status .el-button,
  .rdp-space-option,
  .rdp-tools .el-button,
  .rdp-tools select,
  .rdp-tools label,
  .rdp-tool-close {
    min-height: 40px;
    min-width: 40px;
  }
  .rdp-tools label {
    display: flex;
    align-items: center;
    margin: 0;
  }
  .rdp-tools fieldset label {
    flex: 1 0 40%;
  }
  .rdp-tools .el-button {
    margin-bottom: 6px;
  }
  .rdp-tools:not(.rdp-tools-overlay) {
    position: absolute;
    z-index: 1;
    inset: 0 53px 0 auto;
  }
}

.rdp-viewer {
  display: flex;
  align-items: center;
  justify-content: center;
  outline-offset: -2px;
}
.rdp-space-notice {
  position: absolute;
  z-index: 1;
  top: 12px;
  left: 12px;
  padding: 6px 10px;
  color: var(--oc-text);
  background: var(--oc-surface);
  border: 1px solid var(--oc-border);
  border-radius: 6px;
  font-size: 13px;
  pointer-events: none;
}
.rdp-space-note {
  max-width: 32em;
  margin: 0;
  color: var(--oc-secondary);
}
.rdp-toolbar button:last-child {
  margin-top: auto;
}
@media (max-width: 650px) {
  .rdp-tools:not(.rdp-tools-overlay) {
    inset: auto 0 0;
    z-index: 2;
    width: 100%;
    max-height: 75%;
    box-sizing: border-box;
    border-top: 1px solid var(--oc-border);
  }
  .rdp-toolbar button,
  .rdp-tools button,
  .rdp-tools select,
  .rdp-tools label {
    min-height: 44px;
    min-width: 44px;
  }
}
</style>
