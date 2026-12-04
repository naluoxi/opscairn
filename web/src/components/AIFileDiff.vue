<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type * as Monaco from 'monaco-editor/esm/vs/editor/editor.api'
import type { AIFileDiff } from '@/apis/ai'
import { diffMapping, type DiffMapping } from '@/ai/fileDiffLayout'
import { mapDiffLine, unchangedFoldRanges } from '@/ai/fileDiffLines'

const props = withDefaults(defineProps<{ diff: AIFileDiff; showPath?: boolean }>(), {
  showPath: true,
})
const container = ref<HTMLElement>()
const stage = ref<HTMLElement>()
const originalContainer = ref<HTMLElement>()
const modifiedContainer = ref<HTMLElement>()
const sideBySide = ref(false)
const expanded = ref(false)
const stageHeight = computed(() => {
  const before = props.diff.before.split('\n').length
  const after = props.diff.after.split('\n').length
  const lines = sideBySide.value ? Math.max(before, after) : before + after
  return Math.min(320, Math.max(64, lines * 21 + 22))
})
const ready = ref(false)
const failed = ref(false)
const changeCount = ref(0)
const mapping = ref<DiffMapping>()
let editor: Monaco.editor.IStandaloneDiffEditor | undefined
let models: Monaco.editor.IDiffEditorModel | undefined
let monacoAPI: typeof Monaco | undefined
let pair: { original: Monaco.editor.IStandaloneCodeEditor; modified: Monaco.editor.IStandaloneCodeEditor } | undefined
let changes: Monaco.editor.ILineChange[] = []
let foldingRanges = { original: [] as Monaco.languages.FoldingRange[], modified: [] as Monaco.languages.FoldingRange[] }
let foldingProvider: Monaco.languages.FoldingRangeProvider | undefined
let foldingChanged: Monaco.Emitter<Monaco.languages.FoldingRangeProvider> | undefined
let foldingRegistration: Monaco.IDisposable | undefined
let pairDecorations: { original: Monaco.editor.IEditorDecorationsCollection; modified: Monaco.editor.IEditorDecorationsCollection } | undefined
let contentVersion = 0
let pairVersion = -1
let foldingUpdates = 0
let synchronizingScroll = false
let changeIndex = -1
const expectedScroll = new Map<Monaco.editor.ICodeEditor, number>()
let subscription: Monaco.IDisposable | undefined
const paneSubscriptions: Monaco.IDisposable[] = []
let observer: ResizeObserver | undefined
let disposed = false
let initialRevealPending = true
let mappingFrame: number | undefined

function scheduleMapping() {
  if (!sideBySide.value || mappingFrame !== undefined) return
  mappingFrame = requestAnimationFrame(() => {
    mappingFrame = undefined
    mapping.value = sideBySide.value && pair && stage.value
      ? diffMapping(pair.original, pair.modified, changes, stage.value)
      : undefined
  })
}

function revealInitialChange() {
  if (!initialRevealPending || !ready.value || foldingUpdates || !stage.value?.offsetWidth) return
  initialRevealPending = false
  if (sideBySide.value && pair) revealPairChange(0)
  else {
    editor?.revealFirstDiff()
    changeIndex = 0
  }
}

function preservePosition() {
  initialRevealPending = false
  changeIndex = -1
}

function lineAnchor(pane: Monaco.editor.ICodeEditor) {
  const line = pane.getVisibleRanges()[0]?.startLineNumber ?? 1
  return { line, offset: pane.getTopForLineNumber(line) - pane.getScrollTop() }
}

function positionAt(pane: Monaco.editor.ICodeEditor, line: number, offset: number) {
  const count = pane.getModel()?.getLineCount() ?? 1
  const bounded = Math.max(1, Math.min(count + 1, line))
  const whole = Math.floor(bounded)
  const top = whole > count
    ? pane.getBottomForLineNumber(count)
    : pane.getTopForLineNumber(whole) + (bounded - whole) * pane.getOption(monacoAPI!.editor.EditorOption.lineHeight)
  const scroll = Math.max(0, Math.min(pane.getScrollHeight() - pane.getLayoutInfo().height, top - offset))
  expectedScroll.set(pane, scroll)
  pane.setScrollTop(scroll)
}

function synchronizePanes(from: 'original' | 'modified') {
  if (!pair || synchronizingScroll || !sideBySide.value || foldingUpdates) return
  const source = pair[from]
  const target = pair[from === 'original' ? 'modified' : 'original']
  const expected = expectedScroll.get(source)
  if (expected !== undefined) {
    expectedScroll.delete(source)
    if (Math.abs(source.getScrollTop() - expected) < 1) return
  }
  synchronizingScroll = true
  try {
    const anchor = lineAnchor(source)
    positionAt(target, mapDiffLine(anchor.line, changes, from), anchor.offset)
  } finally {
    synchronizingScroll = false
  }
}

async function toggleLayout() {
  const visible = sideBySide.value ? pair?.modified : editor?.getModifiedEditor()
  const anchor = visible ? lineAnchor(visible) : undefined
  sideBySide.value = !sideBySide.value
  await nextTick()
  if (sideBySide.value) {
    await ensurePair()
    if (disposed || !sideBySide.value || !pair) return
    pair.original.layout()
    pair.modified.layout()
    if (anchor) positionAt(pair.modified, anchor.line, anchor.offset)
    synchronizePanes('modified')
    const scroll = pair.modified.getScrollTop()
    const height = pair.modified.getLayoutInfo().height
    changeIndex = changes.findIndex(change => {
      const start = Math.max(1, change.modifiedEndLineNumber === 0 ? change.modifiedStartLineNumber + 1 : change.modifiedStartLineNumber)
      const end = Math.max(start, change.modifiedEndLineNumber)
      return pair!.modified.getBottomForLineNumber(end) >= scroll && pair!.modified.getTopForLineNumber(start) < scroll + height
    })
  } else {
    editor?.layout()
    if (anchor && editor) positionAt(editor.getModifiedEditor(), anchor.line, anchor.offset)
  }
  if (!sideBySide.value) mapping.value = undefined
  scheduleMapping()
}

function navigateChange(direction: 'previous' | 'next') {
  if (!sideBySide.value) {
    editor?.goToDiff(direction)
    return
  }
  if (!pair || !changes.length) return
  if (changeIndex < 0) {
    const line = lineAnchor(pair.modified).line
    const next = changes.findIndex(change => Math.max(1, change.modifiedStartLineNumber) >= line)
    changeIndex = direction === 'next'
      ? (next < 0 ? 0 : next)
      : (next <= 0 ? changes.length - 1 : next - 1)
  } else {
    changeIndex = (changeIndex + (direction === 'next' ? 1 : -1) + changes.length) % changes.length
  }
  revealPairChange(changeIndex)
}

function revealPairChange(index: number) {
  if (!pair || !changes[index]) return
  changeIndex = index
  changeIndex = index
  const change = changes[index]
  synchronizingScroll = true
  try {
    for (const side of ['original', 'modified'] as const) {
      const pane = pair[side]
      const start = side === 'original' ? change.originalStartLineNumber : change.modifiedStartLineNumber
      const end = side === 'original' ? change.originalEndLineNumber : change.modifiedEndLineNumber
      const line = Math.max(1, Math.min(pane.getModel()?.getLineCount() ?? 1, end === 0 ? start + 1 : start))
      pane.setPosition({ lineNumber: line, column: 1 })
      pane.revealLineInCenter(line)
      expectedScroll.set(pane, pane.getScrollTop())
    }
  } finally {
    synchronizingScroll = false
  }
  scheduleMapping()
}

function decoratePair() {
  if (!pair || !pairDecorations || !monacoAPI) return
  for (const side of ['original', 'modified'] as const) {
    const removed = side === 'original'
    const model = models![side]
    const decorations: Monaco.editor.IModelDeltaDecoration[] = []
    for (const change of changes) {
      const start = removed ? change.originalStartLineNumber : change.modifiedStartLineNumber
      const end = removed ? change.originalEndLineNumber : change.modifiedEndLineNumber
      if (end > 0) decorations.push({
        range: new monacoAPI.Range(start, 1, end, model.getLineMaxColumn(end)),
        options: {
          isWholeLine: true,
          className: removed ? 'oc-diff-line-removed' : 'oc-diff-line-added',
          marginClassName: removed ? 'oc-diff-margin-removed' : 'oc-diff-margin-added',
          linesDecorationsClassName: removed ? 'oc-diff-remove-sign' : 'oc-diff-add-sign',
        },
      })
      for (const inner of change.charChanges ?? []) {
        const first = removed ? inner.originalStartLineNumber : inner.modifiedStartLineNumber
        const last = removed ? inner.originalEndLineNumber : inner.modifiedEndLineNumber
        if (last <= 0) continue
        decorations.push({
          range: new monacoAPI.Range(first, removed ? inner.originalStartColumn : inner.modifiedStartColumn,
            last, removed ? inner.originalEndColumn : inner.modifiedEndColumn),
          options: { inlineClassName: removed ? 'oc-diff-word-removed' : 'oc-diff-word-added' },
        })
      }
    }
    pairDecorations[side].set(decorations)
  }
}

async function updatePair() {
  if (!pair || !models) return
  decoratePair()
  if (pairVersion === contentVersion) return
  pairVersion = contentVersion
  foldingRanges = unchangedFoldRanges(changes, models.original.getLineCount(), models.modified.getLineCount())
  foldingUpdates++
  const positions = { original: pair.original.getScrollTop(), modified: pair.modified.getScrollTop() }
  try {
    foldingChanged?.fire(foldingProvider!)
    await Promise.all([pair.original, pair.modified].map(pane => pane.getAction('editor.foldAll')?.run()))
    if (disposed) return
    pair.original.setScrollTop(positions.original)
    pair.modified.setScrollTop(positions.modified)
  } finally {
    foldingUpdates--
  }
  revealInitialChange()
  scheduleMapping()
}

async function synchronizeFolds(from: 'original' | 'modified') {
  scheduleMapping()
  if (!pair || foldingUpdates || !sideBySide.value || !monacoAPI) return
  const to = from === 'original' ? 'modified' : 'original'
  const source = pair[from]
  const target = pair[to]
  const lineHeight = source.getOption(monacoAPI.editor.EditorOption.lineHeight)
  foldingUpdates++
  try {
    for (let index = 0; index < foldingRanges[from].length; index++) {
      const range = foldingRanges[from][index]!
      const other = foldingRanges[to][index]!
      const collapsed = source.getTopForLineNumber(range.end) - source.getTopForLineNumber(range.start) < (range.end - range.start) * lineHeight
      const targetCollapsed = target.getTopForLineNumber(other.end) - target.getTopForLineNumber(other.start) < (other.end - other.start) * lineHeight
      if (collapsed === targetCollapsed) continue
      const scroll = target.getScrollTop()
      await target.getAction(collapsed ? 'editor.fold' : 'editor.unfold')?.run({ selectionLines: [other.start - 1], levels: 1 })
      if (disposed) return
      target.setScrollTop(scroll)
    }
  } finally {
    foldingUpdates--
  }
  synchronizePanes(from)
  scheduleMapping()
}

async function ensurePair() {
  if (pair || !monacoAPI || !models || !originalContainer.value || !modifiedContainer.value) return
  const options: Monaco.editor.IStandaloneEditorConstructionOptions = {
    readOnly: true,
    domReadOnly: true,
    automaticLayout: true,
    theme: 'opscairn-file-diff',
    minimap: { enabled: false },
    renderLineHighlight: 'none',
    lineNumbers: 'on',
    lineNumbersMinChars: 3,
    lineDecorationsWidth: 14,
    fontFamily: '"Hack Nerd Font Mono", "SFMono-Regular", Consolas, monospace',
    fontSize: 12,
    lineHeight: 21,
    wordWrap: 'off',
    scrollBeyondLastLine: false,
    padding: { top: 8, bottom: 8 },
    folding: true,
    foldingStrategy: 'auto',
    showFoldingControls: 'always',
  }
  foldingChanged = new monacoAPI.Emitter<Monaco.languages.FoldingRangeProvider>()
  foldingProvider = {
    onDidChange: foldingChanged.event,
    provideFoldingRanges: model => model === models?.original
      ? foldingRanges.original
      : model === models?.modified ? foldingRanges.modified : undefined,
  }
  foldingRegistration = monacoAPI.languages.registerFoldingRangeProvider(
    { scheme: 'opscairn-file-diff', pattern: `${models.original.uri.path.substring(0, models.original.uri.path.lastIndexOf('/'))}/*` },
    foldingProvider,
  )
  pair = {
    original: monacoAPI.editor.create(originalContainer.value, { ...options, model: models.original, ariaLabel: tr('ai.aiFileDiff.editQianZhiDu') }),
    modified: monacoAPI.editor.create(modifiedContainer.value, { ...options, model: models.modified, ariaLabel: tr('ai.aiFileDiff.editHouZhiDu') }),
  }
  pairDecorations = {
    original: pair.original.createDecorationsCollection(),
    modified: pair.modified.createDecorationsCollection(),
  }
  for (const side of ['original', 'modified'] as const) {
    const pane = pair[side]
    paneSubscriptions.push(
      pane.onDidScrollChange(event => {
        if (event.scrollTopChanged) synchronizePanes(side)
        scheduleMapping()
      }),
      pane.onDidLayoutChange(scheduleMapping),
      pane.onDidContentSizeChange(scheduleMapping),
      pane.onDidChangeHiddenAreas(() => { void synchronizeFolds(side) }),
    )
  }
  await updatePair()
}

onMounted(async () => {
  try {
    const [monaco, { default: EditorWorker }] = await Promise.all([
      import('monaco-editor/esm/vs/editor/editor.api'),
      import('monaco-editor/esm/vs/editor/editor.worker?worker'),
      import('monaco-editor/esm/vs/editor/browser/widget/diffEditor/diffEditor.contribution'),
      import('monaco-editor/esm/vs/editor/contrib/folding/browser/folding'),
    ])
    if (disposed || !container.value) return
    monacoAPI = monaco
    self.MonacoEnvironment = { getWorker: () => new EditorWorker() }
    const dark = document.documentElement.classList.contains('workspace-theme')
    monaco.editor.defineTheme('opscairn-file-diff', {
      base: dark ? 'vs-dark' : 'vs',
      inherit: true,
      rules: [],
      colors: {
        'diffEditor.insertedTextBackground': dark ? '#2d704b88' : '#9be9a866',
        'diffEditor.removedTextBackground': dark ? '#8b454588' : '#f5a7a766',
        'diffEditor.insertedTextBorder': '#00000000',
        'diffEditor.removedTextBorder': '#00000000',
      },
    })
    editor = monaco.editor.createDiffEditor(container.value, {
      readOnly: true,
      originalEditable: false,
      renderSideBySide: false,
      useInlineViewWhenSpaceIsLimited: false,
      automaticLayout: true,
      theme: 'opscairn-file-diff',
      diffAlgorithm: 'advanced',
      ignoreTrimWhitespace: false,
      hideUnchangedRegions: {
        enabled: true,
        contextLineCount: 3,
        minimumLineCount: 8,
        revealLineCount: 10,
      },
      renderMarginRevertIcon: false,
      renderIndicators: true,
      renderGutterMenu: false,
      renderOverviewRuler: false,
      minimap: { enabled: false },
      renderLineHighlight: 'none',
      lineNumbers: 'on',
      lineNumbersMinChars: 3,
      fontFamily: '"Hack Nerd Font Mono", "SFMono-Regular", Consolas, monospace',
      fontSize: 12,
      lineHeight: 21,
      scrollBeyondLastLine: false,
      padding: { top: 8, bottom: 8 },
      ariaLabel: tr('ai.aiFileDiff.fengCunFileChaYi'),
      originalAriaLabel: tr('ai.aiFileDiff.editQian'),
      modifiedAriaLabel: tr('ai.aiFileDiff.editHou'),
    })
    subscription = editor.onDidUpdateDiff(() => {
      changes = editor?.getLineChanges() ?? []
      changeCount.value = changes.length
      ready.value = true
      void updatePair()
      if (!sideBySide.value || !pair) revealInitialChange()
      scheduleMapping()
    })
    const modelPrefix = `/${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
    models = {
      original: monaco.editor.createModel(props.diff.before, 'plaintext', monaco.Uri.from({ scheme: 'opscairn-file-diff', path: `${modelPrefix}/before` })),
      modified: monaco.editor.createModel(props.diff.after, 'plaintext', monaco.Uri.from({ scheme: 'opscairn-file-diff', path: `${modelPrefix}/after` })),
    }
    editor.setModel(models)
    observer = new ResizeObserver(() => {
      revealInitialChange()
      scheduleMapping()
    })
    observer.observe(stage.value ?? container.value)
  } catch {
    if (!disposed) failed.value = true
  }
})

watch([() => props.diff.path, () => props.diff.before, () => props.diff.after], () => {
  if (!models) return
  initialRevealPending = true
  contentVersion++
  changeIndex = -1
  ready.value = false
  mapping.value = undefined
  models.original.setValue(props.diff.before)
  models.modified.setValue(props.diff.after)
})

onBeforeUnmount(() => {
  disposed = true
  if (mappingFrame !== undefined) cancelAnimationFrame(mappingFrame)
  observer?.disconnect()
  subscription?.dispose()
  paneSubscriptions.forEach(item => item.dispose())
  foldingRegistration?.dispose()
  foldingChanged?.dispose()
  pair?.original.dispose()
  pair?.modified.dispose()
  editor?.dispose()
  models?.original.dispose()
  models?.modified.dispose()
})
</script>

<template>
  <section class="file-diff">
    <div v-if="showPath || diff.replace_all" class="diff-heading">
      <p v-if="showPath" class="file-path">{{ diff.path }}</p>
      <span v-if="diff.replace_all && diff.replacements !== undefined" class="replacement-count">
        {{ tr('ai.aiFileDiff.quanBuTiHuanChu', { replacements: diff.replacements }) }}
      </span>
    </div>
    <div class="diff-toolbar">
      <button type="button" :aria-pressed="sideBySide" :disabled="!ready" @click="toggleLayout">
        {{ sideBySide ? tr('ai.aiFileDiff.danLan') : tr('ai.aiFileDiff.shuangLan') }}
      </button>
      <button v-if="stageHeight === 320" type="button" :aria-expanded="expanded" @click="expanded = !expanded">
        {{ expanded ? tr('ai.aiFileDiff.shouQiChaYi') : tr('ai.aiFileDiff.zhanKaiChaYi') }}
      </button>
      <span v-if="!sideBySide" class="diff-version-label">{{ tr('ai.aiFileDiff.editQianEditHou') }}</span>
      <div v-if="changeCount > 1" class="diff-navigation">
        <button type="button" :disabled="!ready || !changeCount" @click="navigateChange('previous')">{{ tr('ai.aiFileDiff.shangYiChu') }}</button>
        <button type="button" :disabled="!ready || !changeCount" @click="navigateChange('next')">{{ tr('ai.aiFileDiff.xiaYiChu') }}</button>
      </div>
    </div>
    <div
      v-if="sideBySide && !failed"
      class="diff-pane-headings"
      :style="mapping ? { gridTemplateColumns: `${mapping.split}px minmax(0, 1fr)` } : undefined"
    >
      <span :style="mapping ? { paddingLeft: `${mapping.originalPadding}px` } : undefined">{{ tr('ai.aiFileDiff.editQian') }}</span>
      <span :style="mapping ? { paddingLeft: `${mapping.modifiedPadding}px` } : undefined">{{ tr('ai.aiFileDiff.editHou') }}</span>
    </div>
    <p v-if="failed" class="diff-state" role="alert">{{ tr('ai.aiFileDiff.chaYiLoadFailed') }}</p>
    <div
      v-else
      ref="stage"
      class="diff-stage"
      :style="{ height: expanded && stageHeight === 320 ? 'max(320px, 70dvh)' : `${stageHeight}px` }"
      @wheel.passive="preservePosition"
      @pointerdown="preservePosition"
      @keydown="preservePosition"
    >
      <div
        v-show="!sideBySide"
        ref="container"
        class="diff-editor"
        :aria-label="tr('ai.aiFileDiff.fileChaYi')"
      />
      <div v-show="sideBySide" class="diff-pair">
        <div ref="originalContainer" class="diff-pane" />
        <div class="diff-gap" aria-hidden="true" />
        <div ref="modifiedContainer" class="diff-pane" />
      </div>
      <svg
        v-if="sideBySide && mapping && mapping.width > 0 && mapping.height > 0"
        class="diff-mapping"
        :style="{ left: `${mapping.left}px`, width: `${mapping.width}px` }"
        :viewBox="`0 0 ${mapping.width} ${mapping.height}`"
        preserveAspectRatio="none"
        aria-hidden="true"
      >
        <path v-for="(connector, index) in mapping.connectors" :key="index" :d="connector.path" :class="connector.kind" />
      </svg>
    </div>
  </section>
</template>

<style scoped>
.file-diff {
  min-width: 0;
  margin-top: 10px;
}
.diff-heading {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 6px 12px;
  margin-bottom: 8px;
}
.file-path {
  min-width: 0;
  margin: 0;
  overflow-wrap: anywhere;
  font-family: var(--oc-mono);
  font-size: 12px;
}
.replacement-count,
.diff-version-label {
  color: var(--oc-muted);
  font-size: 12px;
}
.diff-toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 6px 8px;
  border: 1px solid var(--oc-border);
  border-bottom: 0;
  border-radius: 6px 6px 0 0;
}
.diff-navigation {
  display: flex;
  gap: 6px;
  margin-left: auto;
}
.diff-toolbar button {
  padding: 2px 7px;
  border: 0;
  border-radius: 4px;
  color: var(--oc-secondary);
  background: var(--oc-button-bg);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}
.diff-toolbar button:hover:not(:disabled) {
  color: var(--oc-text);
  background: var(--oc-button-hover-bg);
}
.diff-toolbar button:disabled {
  opacity: 0.45;
  cursor: default;
}
.diff-pane-headings {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  overflow: hidden;
  border: 1px solid var(--oc-border);
  border-bottom: 0;
  background: var(--oc-hover);
  color: var(--oc-secondary);
  font-size: 12px;
  line-height: 28px;
}
.diff-pane-headings span {
  overflow: hidden;
  padding-left: 12px;
  white-space: nowrap;
}
.diff-pane-headings span + span {
  border-left: 1px solid var(--oc-border);
}
.diff-stage {
  position: relative;
  height: 320px;
  min-width: 0;
  overflow: hidden;
  border: 1px solid var(--oc-border);
  border-radius: 0 0 6px 6px;
}
.diff-editor {
  height: 100%;
}
.diff-pair {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 34px minmax(0, 1fr);
  height: 100%;
}
.diff-pane {
  min-width: 0;
  height: 100%;
}
.diff-gap {
  background: var(--oc-hover);
}
.diff-pane :deep(.oc-diff-line-added),
.diff-pane :deep(.oc-diff-margin-added) {
  background: color-mix(in srgb, var(--oc-success) 13%, transparent);
}
.diff-pane :deep(.oc-diff-line-removed),
.diff-pane :deep(.oc-diff-margin-removed) {
  background: color-mix(in srgb, var(--oc-danger) 13%, transparent);
}
.diff-pane :deep(.oc-diff-word-added) {
  background: color-mix(in srgb, var(--oc-success) 30%, transparent);
}
.diff-pane :deep(.oc-diff-word-removed) {
  background: color-mix(in srgb, var(--oc-danger) 30%, transparent);
}
.diff-pane :deep(.oc-diff-add-sign::before),
.diff-pane :deep(.oc-diff-remove-sign::before) {
  display: block;
  text-align: center;
  font-weight: 600;
}
.diff-pane :deep(.oc-diff-add-sign::before) {
  content: '+';
  color: var(--oc-success);
}
.diff-pane :deep(.oc-diff-remove-sign::before) {
  content: '−';
  color: var(--oc-danger);
}
.diff-mapping {
  position: absolute;
  top: 0;
  z-index: 3;
  height: 100%;
  overflow: visible;
  pointer-events: none;
}
.diff-mapping path {
  stroke: none;
}
.diff-mapping .modified {
  fill: color-mix(in srgb, var(--oc-primary) 15%, transparent);
}
.diff-mapping .added {
  fill: color-mix(in srgb, var(--oc-success) 13%, transparent);
}
.diff-mapping .removed {
  fill: color-mix(in srgb, var(--oc-danger) 13%, transparent);
}
.diff-state {
  margin: 0;
  padding: 12px;
  color: var(--oc-muted);
  font-size: 12px;
}
</style>
