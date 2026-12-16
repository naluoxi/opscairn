<script setup lang="ts">
import { tr } from '@/i18n'
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import RFB, { type VNCClient } from '@novnc/novnc'
import { useMediaQuery } from '@/utils/viewport'
import AppIcon from './AppIcon.vue'
import { modifiers, shortcutKeys, type VNCKey } from '@/vnc/keyboard'
import { bindTrackpad } from '@/vnc/trackpad'

const props = defineProps<{ hostId: string; connectionId: string; active: boolean }>()
const narrowTools = useMediaQuery('(max-width: 650px)')
const fieldID = `vnc-${props.connectionId}`
const viewer = ref<HTMLElement>()
const passwordInput = ref<HTMLInputElement>()
const remoteClipboard = ref<HTMLTextAreaElement>()
const status = ref<'connecting' | 'password' | 'connected' | 'disconnected'>('connecting')
const message = ref('')
const password = ref('')
const toolLabels = { get display() { return tr('workspace.vncSession.xianShiMoShi') }, get mouse() { return tr('workspace.vncSession.shuBiaoMoShi') }, get keys() { return tr('workspace.vncSession.zuHeJian') }, get clipboard() { return tr('workspace.vncSession.jianTieBan') } }
const tool = ref<keyof typeof toolLabels>()
const followPane = ref(false)
const relative = ref(false)
const pointer = ref<{ x: number; y: number }>()
const copiedText = ref('')
const sendText = ref('')
const clipboardStatus = ref('')
const shortcut = ref('Tab')
const selectedModifiers = ref<string[]>([])
const clipboardLimit = 256 * 1024
let client: VNCClient | undefined
let unbindTrackpad: (() => void) | undefined

watch([followPane, () => props.active], ([follow, active], _, onCleanup) => {
  const current = client
  if (!current || status.value !== 'connected') return
  if (!follow || !active) {
    current.resizeSession = false
    return
  }
  // Enabling resize sends a request immediately. Wait for v-show to reveal the pane.
  const frame = requestAnimationFrame(() => {
    if (client === current) current.resizeSession = true
  })
  onCleanup(() => cancelAnimationFrame(frame))
})

function connect() {
  if (!viewer.value || client) return
  status.value = 'connecting'
  message.value = ''
  const url = new URL(`/api/ws/vnc/${encodeURIComponent(props.hostId)}/${encodeURIComponent(props.connectionId)}`, location.href)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  const channel = new WebSocket(url)
  channel.addEventListener('close', (event) => {
    if (client !== current) return
    if (event.code === 4410) {
      message.value = tr('common.forms.agentUpdating')
    } else if (event.code === 4409) {
      message.value = tr('workspace.vncSession.gaiAssetYiYouVncSessionKaiHouReconnect')
    }
  })
  const current = new RFB(viewer.value, channel)
  client = current
  current.scaleViewport = true
  current.addEventListener('connect', () => {
    if (client !== current) return
    status.value = 'connected'
    current.resizeSession = followPane.value && props.active
    if (props.active) current.focus()
  })
  current.addEventListener('credentialsrequired', async (event) => {
    if (client !== current) return
    const { types } = (event as CustomEvent<{ types: string[] }>).detail
    if (types.length !== 1 || types[0] !== 'password') {
      message.value = tr('workspace.vncSession.gaiZhuoMianYaoQiuCurrentVncPingJu')
      current.disconnect()
      return
    }
    status.value = 'password'
    await nextTick()
    passwordInput.value?.focus()
  })
  current.addEventListener('securityfailure', () => {
    if (client === current) message.value = tr('workspace.vncSession.vncRenZhengFailed')
  })
  current.addEventListener('disconnect', () => {
    if (client !== current) return
    client = undefined
    clearSensitiveState()
    status.value = 'disconnected'
    if (!message.value) message.value = tr('workspace.vncSession.vncSessionYiDuanKaiQingStatusHouReconnect')
  })
  current.addEventListener('clipboard', (event) => {
    if (client !== current) return
    const { text } = (event as CustomEvent<{ text: string }>).detail
    if (new TextEncoder().encode(text).byteLength <= clipboardLimit) {
      copiedText.value = text
      clipboardStatus.value = ''
    } else {
      copiedText.value = ''
      clipboardStatus.value = tr('workspace.vncSession.yuanDuanJianTieBanChaoGuo256Kib')
    }
  })
}

function clearSensitiveState() {
  password.value = ''
  sendText.value = ''
  copiedText.value = ''
  clipboardStatus.value = ''
  pointer.value = undefined
  tool.value = undefined
}

function authenticate() {
  if (!client || status.value !== 'password' || !password.value) return
  client.sendCredentials({ password: password.value })
  password.value = ''
  status.value = 'connecting'
}

function sendClipboard() {
  if (!client || status.value !== 'connected') return
  if (new TextEncoder().encode(sendText.value).byteLength > clipboardLimit) {
    clipboardStatus.value = tr('workspace.vncSession.daiFaSongTextChaoGuo256Kib')
    return
  }
  client.clipboardPasteFrom(sendText.value)
  clipboardStatus.value = tr('workspace.vncSession.yiSubmitGeiYuanDuanJianTieBan')
}

async function copyClipboard() {
  const current = client
  try {
    await navigator.clipboard.writeText(copiedText.value)
    if (client === current) clipboardStatus.value = tr('workspace.vncSession.yiCopyDaoBenJi')
  } catch {
    remoteClipboard.value?.select()
    if (client === current) clipboardStatus.value = tr('workspace.vncSession.qingShiYongSystemCopyKuaiJieJian')
  }
}

function sendShortcut(names: string[], keyName: string) {
  const current = client
  const key = shortcutKeys.find((item) => item.name === keyName)
  if (!current || !key || status.value !== 'connected') return
  const held: VNCKey[] = []
  try {
    for (const modifier of modifiers.filter((item) => names.includes(item.name))) {
      current.sendKey(modifier.keysym, modifier.code, true)
      held.push(modifier)
    }
    const keysym = names.includes('Shift') && /^[A-Z]$/.test(key.name)
      ? key.name.charCodeAt(0) : key.keysym
    current.sendKey(keysym, key.code)
  } finally {
    for (const modifier of held.reverse()) current.sendKey(modifier.keysym, modifier.code, false)
    current.focus()
  }
}

function toggleTool(value: typeof tool.value) {
  tool.value = tool.value === value ? undefined : value
}

onMounted(() => {
  if (!viewer.value) return
  unbindTrackpad = bindTrackpad(viewer.value, () => relative.value && status.value === 'connected', (point) => {
    pointer.value = point
  })
  connect()
})
onBeforeUnmount(() => {
  unbindTrackpad?.()
  const current = client
  client = undefined
  clearSensitiveState()
  current?.disconnect()
})
</script>

<template>
  <section class="vnc-session">
    <div class="vnc-display">
      <div ref="viewer" class="vnc-viewer" />
      <span
        v-if="relative && pointer && status === 'connected'"
        class="vnc-pointer"
        :style="{ left: `${pointer.x}px`, top: `${pointer.y}px` }"
        aria-hidden="true"
      />
      <div v-if="status !== 'connected'" class="vnc-cover">
        <form v-if="status === 'password'" class="vnc-status" @submit.prevent="authenticate">
          <AppIcon name="desktop" :size="23" />
          <label :for="`${fieldID}-password`">{{ tr('workspace.vncSession.vncMiMa') }}</label>
          <input :id="`${fieldID}-password`" ref="passwordInput" v-model="password" type="password" autocomplete="off" />
          <el-button native-type="submit" type="primary" :disabled="!password">{{ tr('workspace.vncSession.connect') }}</el-button>
        </form>
        <div v-else class="vnc-status" role="status">
          <AppIcon name="desktop" :size="23" />
          <span>{{ status === 'connecting' ? tr('workspace.vncSession.ongoingConnectionYuanChengZhuoMian') : message }}</span>
          <el-button v-if="status === 'disconnected'" @click="connect">{{ tr('workspace.vncSession.reconnect') }}</el-button>
        </div>
      </div>
    </div>

    <aside
      v-if="tool && status === 'connected'"
      class="vnc-tools"
      :role="narrowTools || tool === 'display' ? 'dialog' : undefined"
      :class="{ 'vnc-tools-overlay': tool === 'display' }"
      :aria-label="toolLabels[tool]"
    >
      <button type="button" class="vnc-tool-close" :aria-label="tr('workspace.vncSession.guanBiGongJu')" @click="tool = undefined">×</button>
      <template v-if="tool === 'display'">
        <h2>{{ tr('workspace.vncSession.xianShiMoShi') }}</h2>
        <label><input v-model="followPane" type="radio" :name="`${fieldID}-display`" :value="false" /> {{ tr('workspace.vncSession.dengBiSuoFang') }}</label>
        <p v-if="!followPane">{{ tr('workspace.vncSession.jinSuoFangBenDeHuaMian') }}</p>
        <label><input v-model="followPane" type="radio" :name="`${fieldID}-display`" :value="true" /> {{ tr('workspace.vncSession.genSuiChuangGe') }}</label>
        <p>{{ tr('workspace.vncSession.huiGaiBianQiTaConnectionBiSuoFang') }}</p>
      </template>
      <template v-else-if="tool === 'mouse'">
        <h2>{{ tr('workspace.vncSession.shuBiaoMoShi') }}</h2>
        <label><input v-model="relative" type="radio" :value="false" /> {{ tr('workspace.vncSession.zhiChu') }}</label>
        <p v-if="!relative">{{ tr('workspace.vncSession.qingDianDanJiZhangAnYouJi') }}</p>
        <label><input v-model="relative" type="radio" :value="true" /> {{ tr('workspace.vncSession.xiangDuiChuKongBan') }}</label>
        <p v-if="relative">{{ tr('workspace.vncSession.huaDongYiDongZhiZhenDianZhongJi') }}</p>
      </template>
      <template v-else-if="tool === 'keys'">
        <h2>{{ tr('workspace.vncSession.zuHeJian') }}</h2>
        <el-button size="small" @click="sendShortcut(['Ctrl', 'Alt'], 'Delete')">Ctrl + Alt + Del</el-button>
        <el-button size="small" @click="sendShortcut(['Alt'], 'Tab')">Alt + Tab</el-button>
        <fieldset>
          <legend>{{ tr('workspace.vncSession.ziDingYiZuHeJian') }}</legend>
          <label v-for="modifier in modifiers" :key="modifier.name">
            <input v-model="selectedModifiers" type="checkbox" :value="modifier.name" /> {{ modifier.name }}
          </label>
        </fieldset>
        <select v-model="shortcut" :aria-label="tr('workspace.vncSession.zhuJian')">
          <option v-for="key in shortcutKeys" :key="key.name">{{ key.name }}</option>
        </select>
        <el-button size="small" type="primary" @click="sendShortcut(selectedModifiers, shortcut)">{{ tr('workspace.vncSession.faSongZuHeJian') }}</el-button>
      </template>
      <template v-else>
        <h2>{{ tr('workspace.vncSession.jianTieBan') }}</h2>
        <label :for="`${fieldID}-clipboard-in`">{{ tr('workspace.vncSession.laiZiYuanDuan') }}</label>
        <textarea :id="`${fieldID}-clipboard-in`" ref="remoteClipboard" :value="copiedText" readonly rows="4" />
        <el-button size="small" :disabled="!copiedText" @click="copyClipboard">{{ tr('workspace.vncSession.copyDaoBenJi') }}</el-button>
        <label :for="`${fieldID}-clipboard-out`">{{ tr('workspace.vncSession.faSongDaoYuanDuan') }}</label>
        <textarea :id="`${fieldID}-clipboard-out`" v-model="sendText" rows="4" />
        <el-button size="small" type="primary" @click="sendClipboard">{{ tr('workspace.vncSession.faSongText') }}</el-button>
        <p v-if="clipboardStatus" role="status">{{ clipboardStatus }}</p>
      </template>
    </aside>

    <div class="vnc-toolbar" role="group" :aria-label="tr('workspace.vncSession.yuanChengZhuoMianGongJu')">
      <button
        type="button"
        :title="tr('workspace.vncSession.xianShiMoShi')"
        :aria-label="tr('workspace.vncSession.xianShiMoShi')"
        :aria-expanded="tool === 'display'"
        :disabled="status !== 'connected'"
        @click="toggleTool('display')"
      >
        <AppIcon name="desktop" :size="19" />
      </button>
      <button type="button" :title="tr('workspace.vncSession.shuBiaoMoShi')" :aria-label="tr('workspace.vncSession.shuBiaoMoShi')" :aria-expanded="tool === 'mouse'" :disabled="status !== 'connected'" @click="toggleTool('mouse')">
        <AppIcon name="mouse" :size="19" />
      </button>
      <button type="button" :title="tr('workspace.vncSession.zuHeJian')" :aria-label="tr('workspace.vncSession.zuHeJian')" :aria-expanded="tool === 'keys'" :disabled="status !== 'connected'" @click="toggleTool('keys')">
        <AppIcon name="keyboard" :size="19" />
      </button>
      <button type="button" :title="tr('workspace.vncSession.jianTieBan')" :aria-label="tr('workspace.vncSession.jianTieBan')" :aria-expanded="tool === 'clipboard'" :disabled="status !== 'connected'" @click="toggleTool('clipboard')">
        <AppIcon name="clipboard" :size="19" />
      </button>
    </div>
  </section>
</template>

<style scoped>
.vnc-session {
  position: relative;
  height: 100%;
  display: flex;
  background: var(--oc-terminal);
}

.vnc-display {
  flex: 1;
  min-width: 0;
  position: relative;
  overflow: hidden;
}

.vnc-viewer,
.vnc-cover {
  position: absolute;
  inset: 0;
}

.vnc-viewer {
  touch-action: none;
}

.vnc-cover {
  display: grid;
  place-items: center;
  color: var(--oc-text);
  background: var(--oc-bg);
  padding: 16px;
}

.vnc-status {
  display: grid;
  justify-items: center;
  gap: 12px;
  text-align: center;
}

.vnc-toolbar {
  display: flex;
  flex: none;
  flex-direction: column;
  padding: 6px;
  gap: 4px;
  background: var(--oc-surface);
  border-left: 1px solid var(--oc-border);
}

.vnc-toolbar button {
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

.vnc-toolbar button:not(:disabled):hover,
.vnc-toolbar button[aria-expanded="true"] {
  color: var(--oc-text);
  background: var(--oc-bg);
}

.vnc-toolbar button:disabled {
  opacity: .4;
  cursor: default;
}

.vnc-tools {
  flex: none;
  width: min(240px, calc(100% - 70px));
  padding: 12px;
  overflow: auto;
  color: var(--oc-text);
  background: var(--oc-surface);
  border-left: 1px solid var(--oc-border);
  font-size: 13px;
}

.vnc-tools h2 {
  font-size: 14px;
  margin: 0 0 12px;
}

.vnc-tools p {
  margin: 6px 0 12px;
  color: var(--oc-secondary);
}

.vnc-tools label {
  display: block;
  margin: 8px 0 4px;
}

.vnc-tools input {
  vertical-align: middle;
}

.vnc-tools textarea,
.vnc-tools select,
.vnc-status input {
  padding: 6px 8px;
  color: var(--oc-text);
  background: var(--oc-bg);
  border: 1px solid var(--oc-border);
  border-radius: 6px;
}

.vnc-tools textarea {
  box-sizing: border-box;
  display: block;
  width: 100%;
  margin-bottom: 6px;
  resize: vertical;
}

.vnc-tools fieldset {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 10px;
  margin: 12px 0 8px;
  padding: 4px 8px;
  border: 1px solid var(--oc-border);
}

.vnc-tools select {
  margin: 0 5px 6px 0;
}

.vnc-pointer {
  position: absolute;
  width: 10px;
  height: 10px;
  translate: -5px -5px;
  border: 2px solid #fff;
  border-radius: 50%;
  box-shadow: 0 0 0 1px #111;
  pointer-events: none;
}

.vnc-tools-overlay {
  position: absolute;
  z-index: 1;
  inset: 0 47px auto auto;
  max-height: 100%;
  border-bottom: 1px solid var(--oc-border);
}

@media (max-width: 650px) {
  .vnc-tools:not(.vnc-tools-overlay) {
    position: absolute;
    z-index: 1;
    inset: 0 47px 0 auto;
  }
}
.vnc-tool-close {
  float: right;
  min-width: 32px;
  min-height: 32px;
  color: inherit;
  background: transparent;
  border: 0;
  cursor: pointer;
}
@media (max-width: 650px) {
  .vnc-tools,
  .vnc-tools:not(.vnc-tools-overlay) {
    position: absolute;
    inset: auto 0 0;
    z-index: 2;
    width: 100%;
    max-height: 75%;
    box-sizing: border-box;
    border-top: 1px solid var(--oc-border);
  }
  .vnc-toolbar button,
  .vnc-tools button,
  .vnc-tools select,
  .vnc-tools label {
    min-height: 44px;
    min-width: 44px;
  }
}
</style>
