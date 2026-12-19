<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { isAxiosError } from 'axios'
import { tr } from '@/i18n'
import { hostApi } from '@/apis/hosts'
import type { Host } from '@/apis/types'
import { privateInputs, type PrivateInput, type InputSpec } from '@/apis/privateInputs'
import ConfirmDialog from './ConfirmDialog.vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  conversation: string
  ensureConversation: () => Promise<string | undefined>
  active: boolean
  attached?: string
}>()
const emit = defineEmits<{ attach: [item?: PrivateInput] }>()
const entries = ref<PrivateInput[]>([])
const hosts = ref<Host[]>([])
const visible = ref(false)
const pending = ref<PrivateInput>()
const host = ref('')
const kind = ref<InputSpec['kind']>('token')
const purpose = ref('')
const username = ref('')
const password = ref('')
const token = ref('')
const busy = ref(false)
const error = ref('')
let disposed = false
let revision = 0
let timer: ReturnType<typeof setTimeout> | undefined

function reset() {
  token.value = ''
  username.value = ''
  password.value = ''
  pending.value = undefined
  visible.value = false
  error.value = ''
}

async function refresh() {
  clearTimeout(timer)
  const version = ++revision
  if (!props.conversation) return
  try {
    const list = await privateInputs.list(props.conversation)
    if (disposed || version !== revision) return
    entries.value = list
    if (!visible.value) error.value = ''
    if (props.attached && !list.some(item => item.id === props.attached)) emit('attach')
    if (pending.value && !busy.value && !list.some(item => item.id === pending.value?.id && !item.ready)) reset()
  } catch {
    if (!disposed && version === revision && !visible.value && entries.value.length) error.value = tr('ai.private.loadFailed')
  } finally {
    if (!disposed && revision === version && (props.active || entries.value.length))
      timer = setTimeout(refresh, props.active ? 1800 : 15000)
  }
}

watch(() => props.conversation, (_, previous) => {
  if (previous) reset()
  entries.value = []
  void refresh()
})
watch(() => props.active, refresh, { immediate: true })
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(timer)
  reset()
})

async function open(item?: PrivateInput) {
  reset()
  pending.value = item
  kind.value = item?.kind ?? 'token'
  purpose.value = item?.purpose ?? ''
  host.value = item?.host_id ?? ''
  visible.value = true
  if (item) return
  hosts.value = []
  try {
    hosts.value = (await hostApi.list()).filter(h => h.online && h.can_agent_terminal && ['linux', 'darwin'].includes(h.agent_os ?? ''))
    if (hosts.value.length === 1) host.value = hosts.value[0].host_id
    if (!hosts.value.length) error.value = tr('ai.private.unavailable')
  } catch {
    error.value = tr('assets.hostsView.assetLoadFailed')
  }
}
defineExpose({ open })

const oversized = computed(() => {
  const fields = kind.value === 'account' ? [username.value, password.value] : [token.value]
  return fields.some(value => value.includes('\0') || new TextEncoder().encode(value).length > 16384)
})
const valid = computed(() => !!host.value && !!purpose.value.trim() && !oversized.value &&
  (kind.value === 'account' ? !!username.value && !!password.value : !!token.value))

async function submit() {
  if (!valid.value || busy.value) return
  busy.value = true
  const id = pending.value?.id
  try {
    const spec = { host_id: host.value, kind: kind.value, purpose: purpose.value }
    const fields = kind.value === 'token' ? { token: token.value } : { username: username.value, password: password.value }
    const conversation = await props.ensureConversation()
    if (disposed || !conversation) return
    const view = await privateInputs.submit(conversation, spec, fields, id)
    if (disposed || conversation !== props.conversation) return
    reset()
    if (!id) emit('attach', view)
  } catch (cause) {
    const code = isAxiosError(cause) ? cause.response?.data?.code : undefined
    error.value = code === 'agent_updating' ? tr('common.forms.agentUpdating')
      : code === 'private_input_unsupported' ? tr('ai.private.upgrade')
        : tr('ai.private.submitFailed')
  } finally {
    busy.value = false
    if (!disposed) void refresh()
  }
}

async function remove(item?: PrivateInput) {
  if (!item) return reset()
  busy.value = true
  try {
    const conversation = props.conversation
    await privateInputs.revoke(conversation, item.id)
    if (disposed || conversation !== props.conversation) return
    if (item.id === props.attached) emit('attach')
    reset()
  } catch {
    error.value = tr('ai.private.revokeFailed')
  } finally {
    busy.value = false
    if (!disposed) void refresh()
  }
}
</script>

<template>
  <div v-if="entries.length" class="private-list">
    <div v-for="entry in entries" :key="entry.id" class="private-row">
      <AppIcon :name="attached === entry.id ? 'check' : 'key'" :size="15" />
      <span :title="entry.purpose">{{ entry.host }} · {{ entry.purpose }}</span>
      <time v-if="entry.ready" :datetime="entry.expires_at">{{ tr('ai.private.until', { time: new Date(entry.expires_at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) }) }}</time>
      <button v-if="!entry.ready" :disabled="busy" @click="open(entry)">{{ tr('ai.private.fill') }}</button>
      <button v-else-if="attached === entry.id" :disabled="busy" @click="emit('attach')">{{ tr('ai.private.detach') }}</button>
      <button v-else-if="!active" :disabled="busy" @click="emit('attach', entry)">{{ tr('ai.private.attach') }}</button>
      <button :disabled="busy" @click="remove(entry)">{{ entry.ready ? tr('ai.private.revoke') : tr('common.confirmDialog.cancel') }}</button>
    </div>
  </div>
  <p v-if="error && !visible" role="alert">{{ error }}</p>
  <ConfirmDialog
    v-if="visible"
    :model-value="visible"
    :title="tr('ai.private.title')"
    icon="key"
    width="min(460px, calc(100vw - 28px))"
    :busy="busy"
    :confirm-disabled="!valid"
    :confirm-text="pending ? tr('ai.private.submit') : tr('ai.private.attach')"
    :close-on-click-modal="false"
    @cancel="remove(pending)"
    @confirm="submit"
  >
    <div class="private-fields" @keydown.stop @paste.stop>
      <strong v-if="pending">{{ pending.host }} · {{ pending.purpose }}</strong>
      <template v-else>
        <label>{{ tr('ai.private.target') }}
          <span class="private-select">
            <select v-model="host" autofocus>
              <option disabled value="">—</option>
              <option v-for="h in hosts" :key="h.host_id" :value="h.host_id">{{ h.name }} · {{ h.address || h.host_id }}</option>
            </select>
            <AppIcon name="chevronDown" :size="16" />
          </span>
        </label>
        <label>{{ tr('ai.private.purpose') }}
          <input v-model="purpose" maxlength="160" autocomplete="off" />
        </label>
        <span class="private-select">
          <select v-model="kind" :aria-label="tr('ai.private.title')">
            <option value="token">Token / API Key</option>
            <option value="account">{{ tr('ai.private.account') }}</option>
          </select>
          <AppIcon name="chevronDown" :size="16" />
        </span>
      </template>
      <label v-if="kind === 'token'">
        <span v-if="pending">Token / API Key</span>
        <input v-model="token" aria-label="Token / API Key" placeholder="Token / API Key" type="password" autocomplete="new-password" :autofocus="!!pending" />
      </label>
      <template v-else>
        <label>{{ tr('ai.private.username') }}
          <input v-model="username" autocomplete="off" :autofocus="!!pending" spellcheck="false" />
        </label>
        <label>{{ tr('ai.private.password') }}
          <input v-model="password" type="password" autocomplete="new-password" />
        </label>
      </template>
      <span v-if="oversized" role="alert">{{ tr('ai.private.limit') }}</span>
      <span v-else-if="error" role="alert">{{ error }}</span>
    </div>
  </ConfirmDialog>
</template>

<style scoped>
.private-fields, label {
  display: grid;
  gap: 12px;
  min-width: 0;
  overflow-wrap: anywhere;
}
label {
  gap: 5px;
}
input, select {
  box-sizing: border-box;
  min-width: 0;
  width: 100%;
  height: 34px;
  padding-inline: 10px;
  border: 1px solid var(--confirm-divider);
  border-radius: 6px;
  background: var(--confirm-surface);
  color: var(--confirm-text);
  font: inherit;
}
.private-select {
  position: relative;
  display: flex;
  align-items: center;
  min-width: 0;
  color: var(--confirm-muted);
}
.private-select svg {
  position: absolute;
  right: 8px;
  pointer-events: none;
}
select {
  appearance: none;
  padding-right: 32px;
}
input:focus-visible,
select:focus-visible {
  outline: 2px solid var(--confirm-primary);
  outline-offset: -2px;
}
.private-list {
  max-height: 120px;
  overflow: auto;
}
.private-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 4px 8px;
  color: var(--oc-secondary);
  font-size: 12px;
}
.private-row span {
  flex: 1 1 96px;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}
.private-row button {
  border: 0;
  padding: 4px;
  color: var(--oc-primary);
  background: transparent;
  cursor: pointer;
}
[role="alert"] {
  color: var(--el-color-danger);
}
</style>
