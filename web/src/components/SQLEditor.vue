<script setup lang="ts">
import { tr } from '@/i18n'
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import * as monaco from 'monaco-editor/esm/vs/editor/editor.api'
import 'monaco-editor/esm/vs/editor/contrib/suggest/browser/suggestController'
import 'monaco-editor/esm/vs/basic-languages/sql/sql.contribution'
import EditorWorker from 'monaco-editor/esm/vs/editor/editor.worker?worker'
import { databaseApi, type DatabaseConnection } from '@/apis/databases'
import { completeSQL, type SQLColumn, type SQLTable } from '@/sqlCompletion'
import { shortcutKeybinding, useSQLShortcut } from '@/sqlShortcut'
import { formatSQLText } from '@/sqlFormatting'
import type { WorkspaceSelection } from '@/ai/workspaceContext'

const props = defineProps<{
  modelValue: string
  readonly?: boolean
  connection: DatabaseConnection
  schemas: string[]
  tables: SQLTable[]
  catalogReady: boolean
}>()
const emit = defineEmits<{
  'update:modelValue': [value: string]
  execute: []
  selectionChange: []
  copilotSelection: []
}>()
const container = ref<HTMLElement>()
let editor: monaco.editor.IStandaloneCodeEditor | undefined
let subscription: monaco.IDisposable | undefined
let selectionSubscription: monaco.IDisposable | undefined
let completions: monaco.IDisposable | undefined
let executeAction: monaco.IDisposable | undefined
let formatAction: monaco.IDisposable | undefined
let copilotAction: monaco.IDisposable | undefined
const shortcut = useSQLShortcut()
let metadataRequests = new AbortController()
let metadataDenied = false
const columns = new Map<string, Promise<SQLColumn[]>>()

function clearMetadata() {
  metadataRequests.abort()
  metadataRequests = new AbortController()
  columns.clear()
  metadataDenied = false
}

function loadColumns(table: SQLTable) {
  const key = JSON.stringify([table.schema, table.name])
  let pending = columns.get(key)
  if (!pending) {
    // Bound the per-editor cache; refreshing the schema panel also clears it.
    if (columns.size >= 32) columns.delete(columns.keys().next().value!)
    const context = metadataRequests
    pending = databaseApi.metadata(props.connection.id, 'columns', table.schema, table.name, metadataRequests.signal)
      .then((result) => result.rows.map((row) => ({ name: row[0] ?? '', type: row[1] ?? '' })))
      .catch((error) => {
        if (columns.get(key) === pending) columns.delete(key)
        if (context === metadataRequests && [401, 403].includes(error?.response?.status)) {
          clearMetadata()
          metadataDenied = true
        }
        throw error
      })
    columns.set(key, pending)
  }
  return pending
}

function getExecutionSQL() {
  const model = editor?.getModel()
  if (!model) return props.modelValue
  const selection = editor?.getSelection()
  return selection && !selection.isEmpty()
    ? model.getValueInRange(selection)
    : model.getValue()
}

function formatSQL() {
  const model = editor?.getModel()
  if (!editor || !model || props.readonly || !['postgres', 'mysql', 'mariadb'].includes(props.connection.engine)) return
  const selection = editor.getSelection()
  const range = selection && !selection.isEmpty() ? selection : model.getFullModelRange()
  const source = model.getValueInRange(range)
  if (!source.trim()) return
  let text: string
  try {
    text = formatSQLText(source, model.getOptions(), props.connection.engine)
  } catch {
    return
  }
  if (text === source) return
  editor.pushUndoStop()
  editor.executeEdits('sql-format', [{ range, text }])
  editor.pushUndoStop()
  const position = editor.getPosition()
  if (position) editor.revealPosition(position)
}

function bindFormatShortcut() {
  formatAction?.dispose()
  if (!editor) return
  const mac = /Mac|iPhone|iPad/.test(navigator.platform)
  const binding = shortcut.value.format_shortcut[mac ? 'mac' : 'windows_linux']
  const code = shortcutKeybinding(binding, mac, { ...monaco.KeyMod, KeyA: monaco.KeyCode.KeyA })
  formatAction = editor.addAction({
    id: 'opscairn.sql.format',
    label: 'Format SQL',
    keybindings: code ? [code] : [],
    precondition: 'editorTextFocus && !editorReadonly',
    run: () => { if (editor?.hasTextFocus()) formatSQL() },
  })
}

function getSelection(): WorkspaceSelection | undefined {
  const model = editor?.getModel()
  const selection = editor?.getSelection()
  if (!model || !selection || selection.isEmpty()) return undefined
  const text = model.getValueInRange(selection)
  return text.trim() ? { text, startLine: selection.startLineNumber, endLine: selection.endLineNumber } : undefined
}
defineExpose({ getExecutionSQL, getSelection })

self.MonacoEnvironment = { getWorker: () => new EditorWorker() }

onMounted(() => {
  if (!container.value) return
  editor = monaco.editor.create(container.value, {
    value: props.modelValue,
    language: 'sql',
    theme: 'vs-dark',
    readOnly: props.readonly,
    automaticLayout: true,
    minimap: { enabled: false },
    wordBasedSuggestions: 'off',
    tabSize: 2,
    fontFamily: '"Hack Nerd Font Mono", "SFMono-Regular", Consolas, monospace',
    fontSize: 14,
    padding: { top: 16, bottom: 16 },
    scrollBeyondLastLine: false,
  })
  subscription = editor.onDidChangeModelContent(() =>
    emit('update:modelValue', editor?.getValue() ?? ''),
  )
  selectionSubscription = editor.onDidChangeCursorSelection(() => emit('selectionChange'))
  executeAction = editor.addAction({
    id: 'opscairn.sql.execute',
    label: tr('database.databaseSession.executeSql'),
    keybindings: [monaco.KeyMod.CtrlCmd | monaco.KeyCode.Enter],
    precondition: 'editorTextFocus && !editorReadonly',
    run: () => emit('execute'),
  })
  bindFormatShortcut()
  copilotAction = editor.addAction({
    id: 'opscairn.sql.addToCopilot',
    label: tr('database.sqlEditor.tianJiaXuanQuDaoCopilot'),
    keybindings: [monaco.KeyMod.CtrlCmd | monaco.KeyMod.Shift | monaco.KeyCode.KeyL],
    precondition: 'editorHasSelection',
    contextMenuGroupId: 'navigation',
    contextMenuOrder: 1.5,
    run: () => {
      const selection = getSelection()
      if (selection) emit('copilotSelection')
    },
  })
  completions = monaco.languages.registerCompletionItemProvider('sql', {
    triggerCharacters: ['.'],
    async provideCompletionItems(model, position, _context, token) {
      if (model !== editor?.getModel() || props.readonly || !props.catalogReady || metadataDenied)
        return { suggestions: [] }
      const version = model.getVersionId()
      const connection = `${props.connection.id}:${props.connection.version}`
      const context = metadataRequests
      const cancelled = () => token.isCancellationRequested || model.isDisposed()
        || context !== metadataRequests || model.getVersionId() !== version
        || connection !== `${props.connection.id}:${props.connection.version}`
      try {
        const result = await completeSQL(model.getValue(), model.getOffsetAt(position), {
          schemas: props.schemas, tables: props.tables, engine: props.connection.engine,
        }, loadColumns, cancelled)
        if (cancelled()) return { suggestions: [] }
        const start = model.getPositionAt(result.start)
        const end = model.getPositionAt(result.end)
        const range = new monaco.Range(start.lineNumber, start.column, end.lineNumber, end.column)
        const kinds = {
          schema: monaco.languages.CompletionItemKind.Module,
          table: monaco.languages.CompletionItemKind.Struct,
          column: monaco.languages.CompletionItemKind.Field,
          keyword: monaco.languages.CompletionItemKind.Keyword,
        }
        return { suggestions: result.suggestions.map((item) => ({
          ...item, kind: kinds[item.kind], range,
          sortText: `${item.kind === 'column' ? '0' : item.kind === 'keyword' ? '2' : '1'}:${item.label}`,
        })) }
      } catch {
        // Metadata suggestions are optional. Keep typing uninterrupted when a lookup fails.
        return { suggestions: [] }
      }
    },
  })
})

watch(shortcut, bindFormatShortcut)

watch(() => [props.connection.id, props.connection.version, props.schemas, props.tables, props.catalogReady], clearMetadata)

watch(
  () => props.modelValue,
  (value) => {
    if (editor && editor.getValue() !== value) editor.setValue(value)
  },
)
watch(
  () => props.readonly,
  (readOnly) => editor?.updateOptions({ readOnly }),
)
onBeforeUnmount(() => {
  clearMetadata()
  completions?.dispose()
  executeAction?.dispose()
  formatAction?.dispose()
  copilotAction?.dispose()
  subscription?.dispose()
  selectionSubscription?.dispose()
  const model = editor?.getModel()
  editor?.dispose()
  model?.dispose()
})
</script>

<template>
  <div ref="container" class="sql-editor" :aria-label="tr('database.sqlEditor.sqlEditQi')" />
</template>

<style scoped>
.sql-editor {
  height: 100%;
  min-height: 180px;
}
</style>
