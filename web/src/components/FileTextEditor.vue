<script setup lang="ts">
import { tr } from '@/i18n'
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import * as monaco from 'monaco-editor/esm/vs/editor/editor.api'
import 'monaco-editor/esm/vs/editor/contrib/find/browser/findController'
import 'monaco-editor/esm/vs/basic-languages/monaco.contribution'
import 'monaco-editor/esm/vs/language/json/monaco.contribution'
import JsonWorker from 'monaco-editor/esm/vs/language/json/json.worker?worker'
import EditorWorker from 'monaco-editor/esm/vs/editor/editor.worker?worker'

const props = defineProps<{
  modelValue: string
  path: string
  readonly?: boolean
  saving?: boolean
}>()
const emit = defineEmits<{
  'update:modelValue': [content: string]
  save: []
}>()
const container = ref<HTMLElement>()
let editor: monaco.editor.IStandaloneCodeEditor | undefined
let model: monaco.editor.ITextModel | undefined
let subscription: monaco.IDisposable | undefined
let saveAction: monaco.IDisposable | undefined

self.MonacoEnvironment = {
  getWorker: (_, label) => label === 'json' ? new JsonWorker() : new EditorWorker(),
}

function language(filename: string) {
  const name = filename.replace(/\\/g, '/').split('/').pop()?.toLowerCase() ?? ''
  const languages = monaco.languages.getLanguages()
  const filenameLanguage = languages.find((item) => item.filenames?.some((file) => file.toLowerCase() === name))
  if (filenameLanguage) return filenameLanguage.id
  return languages.flatMap((item) => (item.extensions ?? []).map((extension) => ({
    id: item.id, extension: extension.toLowerCase(),
  }))).sort((a, b) => b.extension.length - a.extension.length).find((item) => name.endsWith(item.extension))?.id ?? 'plaintext'
}

function content() {
  // Monaco retains the original BOM separately from its editable text.
  return model?.getValue(monaco.editor.EndOfLinePreference.TextDefined, true) ?? props.modelValue
}

onMounted(() => {
  if (!container.value) return
  model = monaco.editor.createModel(props.modelValue, language(props.path))
  editor = monaco.editor.create(container.value, {
    model,
    theme: 'vs-dark',
    ariaLabel: tr('files.fileTextEditor.fileEditQi', { path: props.path }),
    readOnly: props.readonly || props.saving,
    automaticLayout: true,
    minimap: { enabled: false },
    wordBasedSuggestions: 'off',
    fontFamily: '"Hack Nerd Font Mono", "SFMono-Regular", Consolas, monospace',
    fontSize: 13,
    tabSize: 2,
    padding: { top: 12, bottom: 12 },
    scrollBeyondLastLine: false,
  })
  subscription = model.onDidChangeContent(() => emit('update:modelValue', content()))
  saveAction = editor.addAction({
    id: 'opscairn.manual-file.save',
    label: tr('files.fileTextEditor.saveFile'),
    keybindings: [monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS],
    precondition: 'editorTextFocus && !editorReadonly',
    run: () => {
      if (editor?.hasTextFocus() && !props.readonly && !props.saving) emit('save')
    },
  })
})

watch(() => props.path, (path) => {
  if (model) monaco.editor.setModelLanguage(model, language(path))
})

watch(() => props.modelValue, (value) => {
  // Parent echoes and successful saves must not reset the user's undo history.
  if (model && content() !== value) model.setValue(value)
})

watch(() => [props.readonly, props.saving], () => {
  editor?.updateOptions({ readOnly: props.readonly || props.saving })
})

onBeforeUnmount(() => {
  saveAction?.dispose()
  subscription?.dispose()
  editor?.dispose()
  model?.dispose()
})

defineExpose({ content, focus: () => editor?.focus() })
</script>

<template>
  <div ref="container" class="file-text-editor" />
</template>

<style scoped>
.file-text-editor {
  flex: 1;
  min-width: 0;
  min-height: 0;
  height: 100%;
}
</style>
