<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { workspaceVolumes, type WorkspaceEntry, type WorkspaceVolume } from '@/apis/aiWorkspace'
import { bytes } from '@/apis/monitoring'
import { tr, locale } from '@/i18n'
import { volumeError } from '@/utils/aiWorkspace'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ volume: WorkspaceVolume }>()
const emit = defineEmits<{ close: [] }>()
const visible = ref(true)
const busy = ref(false)
const error = ref('')
const directory = ref<string[]>([])
const entries = ref<WorkspaceEntry[]>([])
const cursors = ref([''])
const next = ref('')
const preview = ref<{ name: string, content: string, truncated: boolean }>()
const lifetime = new AbortController()
onBeforeUnmount(() => lifetime.abort())
async function run(action: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await action()
  } catch (cause) {
    error.value = volumeError(cause)
  } finally {
    busy.value = false
  }
}

function browse(parts: string[], pages = ['']) {
  return run(async () => {
    const result = await workspaceVolumes.browse(props.volume, parts.join('/') || '.', pages[pages.length - 1]!, lifetime.signal)
    directory.value = parts
    entries.value = result.entries
    cursors.value = pages
    next.value = result.after
    preview.value = undefined
  })
}
function open(e: WorkspaceEntry) {
  const parts = [...directory.value, e.name]
  if (e.directory) return browse(parts)
  return run(async () => {
    const result = await workspaceVolumes.preview(props.volume, parts.join('/'), lifetime.signal)
    preview.value = { name: e.name, ...result }
  })
}
function download(e: WorkspaceEntry) {
  return run(async () => {
    const blob = await workspaceVolumes.download(props.volume, [...directory.value, e.name].join('/'), lifetime.signal)
    if (lifetime.signal.aborted) return
    if (blob.size !== e.size) {
      error.value = tr('settings.ws.changed')
      return
    }
    const a = document.createElement('a')
    a.href = URL.createObjectURL(blob)
    a.download = e.name
    a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 60000)
  })
}
onMounted(() => browse([]))
</script>

<template>
  <el-dialog v-model="visible" append-to-body align-center class="oc-form-dialog" style="align-self:center"
    :title="tr('settings.ws.browse')" width="min(840px, calc(100vw - 24px))" @closed="emit('close')">
    <nav :aria-label="tr('settings.ws.browse')">
      <el-button link type="primary" :disabled="busy" @click="browse([])">/workspace</el-button>
      <template v-for="(part, i) in directory" :key="i">
        / <el-button link type="primary" :disabled="busy" @click="browse(directory.slice(0, i + 1))"><bdi>{{ part }}</bdi></el-button>
      </template>
      <span v-if="preview">/ <bdi>{{ preview.name }}</bdi></span>
      <el-button v-if="!preview" link :loading="busy" @click="browse(directory, cursors)">{{ tr('assets.agentEnrollment.refreshStatus') }}</el-button>
      <el-button v-else link @click="preview = undefined">{{ tr('settings.ws.back') }}</el-button>
    </nav>
    <p v-if="error" role="alert" class="oc-state-error">{{ error }}</p>
    <div v-loading="busy" class="files">
      <template v-if="preview">
        <pre>{{ preview.content }}</pre>
        <p v-if="preview.truncated">{{ tr('settings.ws.truncated') }}</p>
      </template>
      <template v-else>
        <p v-if="!busy && !error && !entries.length">{{ tr('settings.ws.empty') }}</p>
        <div v-for="e in entries" :key="e.name" class="entry">
          <button type="button" :disabled="busy || (!e.directory && (!e.file || e.size > 2097152))" @click="open(e)">
            <AppIcon :name="e.directory ? 'folder' : 'file'" :size="17" /><bdi>{{ e.name }}</bdi>
          </button>
          <span>{{ e.file ? bytes(e.size) : '' }}</span>
          <time>{{ new Date(e.modified * 1000).toLocaleString(locale) }}</time>
          <el-button v-if="e.file" link type="primary" :aria-label="tr('ai.aiTurnContent.xiaZai', { label: e.name })"
            :disabled="busy || e.size > 1073741824" @click="download(e)"><AppIcon name="download" :size="17" /></el-button>
        </div>
      </template>
    </div>
    <nav v-if="!preview && (next || cursors.length > 1)">
      <el-button :disabled="busy || cursors.length < 2" @click="browse(directory, cursors.slice(0,-1))">{{ tr('audit.auditLogView.shangYiYe') }}</el-button>
      {{ cursors.length }}
      <el-button :disabled="busy || !next" @click="browse(directory, [...cursors,next])">{{ tr('audit.auditLogView.xiaYiYe') }}</el-button>
    </nav>
  </el-dialog>
</template>

<style scoped>
nav { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
nav > span { min-width: 0; }
nav .el-button :deep(span) { min-width: 0; }
nav .el-button { max-width: 100%; margin: 0; }
bdi { overflow-wrap: anywhere; white-space: pre-wrap; min-width: 0; }
.files { margin-block: 12px; height: min(52dvh, 460px); overflow: auto; overscroll-behavior: contain; }
.entry { display: grid; grid-template-columns: minmax(0, 1fr) auto auto 30px; align-items: center; gap: 10px; font-size: 13px; color: var(--oc-secondary); padding: 8px 0; border-bottom: 1px solid var(--oc-border); }
.entry button:not(.el-button) { display: flex; gap: 8px; align-items: center; text-align: start; color: var(--oc-text); background: none; border: 0; cursor: pointer; font: inherit; }
.entry button:not(:disabled):hover { color: var(--oc-primary); }
.entry button:disabled { cursor: default; color: var(--oc-secondary); }
.entry svg { flex-shrink: 0; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; user-select: text; font: 13px/1.65 var(--oc-mono); }
@media (max-width: 600px) {
  .entry { grid-template-columns: minmax(0,1fr) auto 30px; gap: 4px; }
  time { grid-row: 2; grid-column: 1 / -1; padding-left: 30px; font-size: 12px; }
}
</style>
