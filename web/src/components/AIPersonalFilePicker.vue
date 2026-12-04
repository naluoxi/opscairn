<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { personalSpaceApi } from '@/apis/personalSpace'
import type { PersonalSelection } from '@/apis/ai'
import AppIcon from './AppIcon.vue'
import ConfirmDialog from './ConfirmDialog.vue'

defineProps<{ busy: boolean }>()
const emit = defineEmits<{ decide: [allow: boolean, items: PersonalSelection[]] }>()
interface Node extends PersonalSelection {
  name: string
  depth: number
  children?: Node[]
}
const roots = ref<Node[]>([])
const expanded = ref(new Set<string>())
const checked = ref(new Set<string>())
const loading = ref(false)
const error = ref('')
const controller = new AbortController()
onBeforeUnmount(() => controller.abort())

async function directory(path: string, depth: number): Promise<Node[]> {
  if (depth > 64) throw new Error(tr('ai.aiPersonalFilePicker.directoryChaoGuo64Ceng'))
  const { entries } = await personalSpaceApi.list(path, controller.signal)
  return entries.map(entry => ({
    path: path === '/' ? '/' + entry.name : path + '/' + entry.name,
    name: entry.name,
    directory: entry.directory,
    version: entry.version || '',
    depth,
  })).sort((a, b) => Number(b.directory) - Number(a.directory) || a.name.localeCompare(b.name))
}

async function run(action: () => Promise<void>) {
  if (loading.value) return
  loading.value = true
  error.value = ''
  try {
    await action()
  } catch (cause) {
    if (!controller.signal.aborted) error.value = cause instanceof Error ? cause.message : tr('ai.aiPersonalFilePicker.cannotReadDirectory')
  } finally {
    loading.value = false
  }
}
function loadRoot() {
  return run(async () => { roots.value = await directory('/', 0) })
}
onMounted(loadRoot)
async function children(node: Node) {
  if (!node.children) node.children = await directory(node.path, node.depth + 1)
  return node.children
}
function toggleOpen(node: Node) {
  if (expanded.value.delete(node.path)) return
  return run(async () => {
    await children(node)
    expanded.value.add(node.path)
  })
}
function state(node: Node): 'all' | 'some' | 'none' {
  if (!node.children?.length) return checked.value.has(node.path) ? 'all' : 'none'
  const states = node.children.map(state)
  if (states.every(s => s === 'all')) return 'all'
  return states.some(s => s !== 'none') ? 'some' : 'none'
}
const visible = computed(() => {
  const rows: Node[] = []
  function visit(node: Node) {
    rows.push(node)
    if (expanded.value.has(node.path)) node.children?.forEach(visit)
  }
  roots.value.forEach(visit)
  return rows
})
function toggle(node: Node) {
  return run(async () => {
    const remove = state(node) === 'all'
    const next = new Set(checked.value)
    async function visit(item: Node) {
      if (!item.version) throw new Error(tr('ai.aiPersonalFilePicker.fileYiBianHuaQingAgainOpenDirectory'))
      if (remove) next.delete(item.path)
      else next.add(item.path)
      if (next.size > 10000) throw new Error(tr('ai.aiPersonalFilePicker.yiCiZuiDuoChoose10000Xiang'))
      if (item.directory) {
        for (const child of await children(item)) await visit(child)
      }
    }
    await visit(node)
    checked.value = next
  })
}
const selection = computed(() => {
  const items: PersonalSelection[] = []
  function visit(node: Node) {
    if (state(node) === 'none') return
    items.push({ path: node.path, directory: node.directory, version: node.version })
    node.children?.forEach(visit)
  }
  roots.value.forEach(visit)
  return items
})
const fileCount = computed(() => selection.value.filter(item => !item.directory).length)
</script>

<template>
  <ConfirmDialog
    :model-value="true" :title="tr('ai.aiPersonalFilePicker.chooseGeRenSpaceFile')" width="min(660px, calc(100vw - 28px))"
    :confirm-text="tr('ai.aiPersonalFilePicker.yunXuFangWen')" :confirm-disabled="loading || !selection.length"
    @confirm="emit('decide', true, selection)"
    :busy="busy" :close-on-click-modal="false" @cancel="emit('decide', false, [])"
  >
    <p class="scope">{{ tr('ai.aiPersonalFilePicker.yunXuCurrentAiDuiHuaSuoXuanFile') }}</p>
    <div class="files" :aria-label="tr('ai.aiPersonalFilePicker.geRenSpaceFile')">
      <div v-for="node in visible" :key="node.path" class="row" :style="{ '--depth': Math.min(node.depth, 8) }">
        <button v-if="node.directory" class="disclose" :aria-label="expanded.has(node.path) ? tr('ai.aiPersonalFilePicker.collapseDirectory', { name: node.name }) : tr('ai.aiPersonalFilePicker.expandDirectory', { name: node.name })"
          :aria-expanded="expanded.has(node.path)" :disabled="loading || busy" @click="toggleOpen(node)">
          <AppIcon name="chevronDown" :size="14" :class="{ closed: !expanded.has(node.path) }" />
        </button>
        <span v-else class="spacer" />
        <label>
          <input type="checkbox" :aria-label="node.name" :checked="state(node) === 'all'"
            :indeterminate="state(node) === 'some'" :disabled="loading || busy || !node.version"
            @change="toggle(node)" />
          <AppIcon :name="node.directory ? 'folder' : 'file'" :size="17" />
          <bdi :title="node.path">{{ node.name }}</bdi>
        </label>
      </div>
      <p v-if="!visible.length && !error" class="empty">{{ loading ? tr('ai.aiPersonalFilePicker.ongoingRead') : tr('ai.aiPersonalFilePicker.geRenSpaceWeiKong') }}</p>
    </div>
    <p v-if="error" role="alert">{{ error }} <button v-if="!roots.length" @click="loadRoot">{{ tr('ai.aiPersonalFilePicker.retry') }}</button></p>
    <template #selection-count>
      <span aria-live="polite" class="count">{{ tr('ai.aiPersonalFilePicker.selectedGeFile', { fileCount }) }}</span>
    </template>
  </ConfirmDialog>
</template>

<style scoped>
.scope, .empty, .count { color: var(--confirm-muted); font-size: 13px; }
.scope { margin: 0 0 12px; }
.files { max-height: min(60dvh, calc(100dvh - 245px)); overflow: auto; border-block: 1px solid var(--confirm-divider); }
.row { display: flex; align-items: center; padding-inline-start: calc(var(--depth) * 17px); min-height: 36px; }
.row:hover { background: var(--confirm-surface); }
.disclose, .spacer { flex: 0 0 28px; }
.disclose { display: grid; place-items: center; height: 34px; border: 0; background: transparent; color: var(--confirm-muted); cursor: pointer; }
.closed { transform: rotate(-90deg); }
label { flex: 1; min-width: 0; display: flex; align-items: center; gap: 9px; min-height: 36px; cursor: pointer; }
label svg { flex-shrink: 0; color: var(--confirm-muted); }
label bdi { color: var(--confirm-text); overflow-wrap: anywhere; }
input { width: 16px; height: 16px; margin: 0; flex-shrink: 0; accent-color: var(--confirm-primary); }
.count { margin-inline-end: auto; align-self: center; }
@media (max-width: 600px) {
  .files { max-height: min(49dvh, calc(100dvh - 245px)); }
  .row { padding-inline-start: calc(var(--depth) * 12px); }
  .disclose, .spacer { flex-basis: 44px; }
  .disclose, label { min-height: 44px; }
}
</style>
