import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createRenderer, h, nextTick, ref, ssrContextKey } from 'vue'

const globals = {
  self: globalThis.self,
  document: globalThis.document,
  ResizeObserver: globalThis.ResizeObserver,
  requestAnimationFrame: globalThis.requestAnimationFrame,
  cancelAnimationFrame: globalThis.cancelAnimationFrame,
  testEditor: globalThis.__opscairnDiffTest,
}
const container = { offsetWidth: 0, getBoundingClientRect: () => ({ left: 100 }) }
const options = []
const values = []
const navigation = []
const pairedOptions = []
const pairedPanes = []
const foldingProviders = []
const foldActions = []
let updateDiff
let resize
let revealed = 0
let restoredPosition
let disposed = 0
let frameId = 0
const frames = new Map()
let changes = [{ originalStartLineNumber: 20, originalEndLineNumber: 20, modifiedStartLineNumber: 20, modifiedEndLineNumber: 20 }]
const paneEvent = () => ({ dispose() { disposed++ } })
function pane(left, glyphMarginWidth = 0, model) {
  let scroll = 142
  let onScroll
  let onHidden
  let position = { lineNumber: 1, column: 1 }
  const result = {
    decorations: [],
    reveals: [],
    getModel: () => model,
    getScrollTop: () => scroll,
    setScrollTop(value) {
      const changed = value !== scroll
      scroll = value
      restoredPosition = value
      if (changed) onScroll?.({ scrollTopChanged: true })
    },
    getScrollHeight: () => 2200,
    getVisibleRanges: () => [{ startLineNumber: Math.max(1, Math.floor((scroll - 8) / 20) + 1) }],
    getOption: () => 20,
    getPosition: () => position,
    setPosition(value) { position = value },
    revealLineInCenter(line) {
      result.reveals.push(line)
      result.setScrollTop(Math.max(0, result.getTopForLineNumber(line) - 150))
    },
    layout() {},
    updateOptions() {},
    getDomNode: () => ({ getBoundingClientRect: () => ({ left, right: left + 400 }) }),
    getLayoutInfo: () => ({ height: 300, verticalScrollbarWidth: 14, glyphMarginLeft: 0, glyphMarginWidth, contentLeft: 40 + glyphMarginWidth }),
    getTopForLineNumber: line => 8 + (line - 1) * 20,
    getBottomForLineNumber: line => 8 + line * 20,
    onDidScrollChange(callback) {
      onScroll = callback
      return paneEvent()
    },
    onDidLayoutChange: paneEvent,
    onDidContentSizeChange: paneEvent,
    onDidChangeHiddenAreas(callback) {
      onHidden = callback
      return paneEvent()
    },
    hiddenChanged() { onHidden?.() },
    createDecorationsCollection: () => ({ set(value) { result.decorations = value } }),
    getAction: id => ({ run: async args => { foldActions.push({ id, args }) } }),
    changeViewZones() { throw new Error('Independent panes must never add alignment zones') },
    dispose() { disposed++ },
  }
  return result
}
const original = pane(100)
const modified = pane(500, 20)
const editor = {
  onDidUpdateDiff(callback) {
    updateDiff = callback
    return { dispose() { disposed++ } }
  },
  setModel() {},
  getLineChanges: () => changes,
  revealFirstDiff() { revealed++ },
  getOriginalEditor: () => original,
  getModifiedEditor: () => modified,
  updateOptions(value) { options.push(value) },
  layout() {},
  goToDiff(direction) { navigation.push(direction) },
  dispose() { disposed++ },
}
globalThis.self = {}
globalThis.document = { documentElement: { classList: { contains: () => false } } }
globalThis.ResizeObserver = class {
  constructor(callback) { resize = callback }
  observe() {}
  disconnect() { disposed++ }
}
globalThis.requestAnimationFrame = callback => {
  frames.set(++frameId, callback)
  return frameId
}
globalThis.cancelAnimationFrame = id => frames.delete(id)
globalThis.__opscairnDiffTest = {
  editor: {
    EditorOption: { lineHeight: 67 },
    defineTheme() {},
    createDiffEditor(node, value) {
      assert.equal(node.offsetWidth, container.offsetWidth)
      options.push(value)
      return editor
    },
    create(node, value) {
      pairedOptions.push(value)
      const result = pane(node.side === 'original' ? 100 : 534, 0, value.model)
      pairedPanes.push(result)
      return result
    },
    createModel(value, language, uri) {
      values.push(value)
      return {
        uri,
        getLineCount: () => 100,
        getLineMaxColumn: () => 80,
        setValue(text) { values.push(text) },
        dispose() { disposed++ },
      }
    },
  },
  languages: {
    registerFoldingRangeProvider(selector, provider) {
      foldingProviders.push({ selector, provider })
      return { dispose() { disposed++ } }
    },
  },
  Emitter: class {
    event = () => ({ dispose() {} })
    fire() {}
    dispose() { disposed++ }
  },
  Uri: { from: value => value },
  Range: class {
    constructor(startLineNumber, startColumn, endLineNumber, endColumn) {
      Object.assign(this, { startLineNumber, startColumn, endLineNumber, endColumn })
    }
  },
}
const server = await createSSRTestServer({
  ssr: { noExternal: ['monaco-editor'] },
  plugins: [{
    name: 'file-diff-editor-test',
    enforce: 'pre',
    resolveId(id) {
      if (id.startsWith('monaco-editor/')) return `\0diff-test:${id}`
    },
    load(id) {
      if (!id.startsWith('\0diff-test:')) return
      if (id.endsWith('editor.api')) return 'export const { editor, languages, Emitter, Uri, Range } = globalThis.__opscairnDiffTest'
      if (id.endsWith('?worker')) return 'export default class EditorWorker {}'
      return ''
    },
  }],
})
let app
try {
  const { diffMapping } = await server.ssrLoadModule('/src/ai/fileDiffLayout.ts')
  const { default: Diff } = await server.ssrLoadModule('/src/components/AIFileDiff.vue')
  let state
  const diff = ref({ path: '/tmp/config', before: 'old\n', after: 'new\n' })
  const harness = {
    props: ['diff'],
    setup(props, context) {
      state = Diff.setup(props, context)
      state.container.value = container
      state.stage.value = container
      state.originalContainer.value = { side: 'original' }
      state.modifiedContainer.value = { side: 'modified' }
      return () => null
    },
  }
  const renderer = createRenderer({
    insert() {}, remove() {}, createElement: () => ({}), createText: () => ({}),
    createComment: () => ({}), setText() {}, setElementText() {},
    parentNode: () => null, nextSibling: () => null, patchProp() {},
  })
  app = renderer.createApp({ render: () => h(harness, { diff: diff.value }) })
  app.provide(ssrContextKey, {})
  app.mount({})
  for (let count = 0; !updateDiff && !state.failed.value && count < 50; count++) {
    await new Promise(resolve => setTimeout(resolve, 10))
  }
  assert.equal(state.failed.value, false, 'Editor initialization must complete without a load error')
  assert.ok(updateDiff, 'The lazy editor must initialize on mount')
  assert.equal(options[0].renderSideBySide, false)
  assert.equal(options[0].useInlineViewWhenSpaceIsLimited, false, 'Window width must not choose the user layout')
  assert.equal(options[0].ignoreTrimWhitespace, false)
  assert.equal(options[0].hideUnchangedRegions.enabled, true)
  assert.equal(options[0].readOnly, true)
  assert.equal(options[0].renderIndicators, true)
  assert.equal(options[0].renderMarginRevertIcon, false)
  assert.deepEqual(values, [diff.value.before, diff.value.after], 'Models receive the sealed source texts')
  updateDiff()
  assert.equal(state.changeCount.value, 1)
  assert.ok(state.stageHeight.value < 320, 'Short changes should leave space for the approval controls')
  assert.equal(revealed, 0, 'A diff inside a collapsed tool must wait for the first expansion')
  container.offsetWidth = 600
  resize()
  assert.equal(revealed, 1)
  updateDiff()
  resize()
  assert.equal(revealed, 1, 'Diff/size refreshes must not repeatedly steal the scroll position')
  diff.value = { ...diff.value, replacements: 2 }
  await nextTick()
  updateDiff()
  assert.equal(values.length, 2, 'Status/metadata object replacement must not rewrite identical editor models')
  assert.equal(revealed, 1)
  assert.equal(pairedOptions.length, 0, 'The inline default does not create unused comparison panes')
  await state.toggleLayout()
  assert.equal(pairedOptions.length, 2)
  assert.ok(pairedOptions.every(value => value.readOnly && value.domReadOnly && value.wordWrap === 'off'))
  assert.equal(foldActions.filter(action => action.id === 'editor.foldAll').length, 2)
  assert.ok(foldingProviders[0].selector.pattern.includes('/*'))
  assert.equal(foldingProviders[0].selector.scheme, 'opscairn-file-diff')
  assert.equal(foldingProviders[0].provider.provideFoldingRanges({}), undefined, 'Folding is scoped to this component model pair')
  assert.ok(pairedPanes[0].decorations.some(item => item.options.linesDecorationsClassName === 'oc-diff-remove-sign'))
  assert.ok(pairedPanes[1].decorations.some(item => item.options.linesDecorationsClassName === 'oc-diff-add-sign'))
  assert.ok(pairedPanes[0].decorations.some(item => item.options.marginClassName === 'oc-diff-margin-removed'), 'Removed backgrounds include the actual line-number margin')
  assert.ok(pairedPanes[1].decorations.some(item => item.options.marginClassName === 'oc-diff-margin-added'), 'Added backgrounds include the actual line-number margin')
  assert.ok(options.every(value => value.renderSideBySide === false), 'The sole DiffEditor stays inline; visible paired editors cannot receive alignment padding')
  assert.equal(restoredPosition, 142)
  const initialFolds = foldActions.length
  updateDiff()
  assert.equal(foldActions.length, initialFolds, 'Metadata/diff refreshes do not re-collapse the user panes')
  for (const callback of frames.values()) callback()
  frames.clear()
  assert.equal(state.mapping.value.split, 434)
  assert.equal(state.mapping.value.width, 34, 'Connectors occupy only the independent gap, preserving both editor gutters')
  const actualChanges = changes
  changes = [
    { originalStartLineNumber: 10, originalEndLineNumber: 11, modifiedStartLineNumber: 10, modifiedEndLineNumber: 12 },
    { originalStartLineNumber: 0, originalEndLineNumber: 0, modifiedStartLineNumber: 1, modifiedEndLineNumber: 2 },
    { originalStartLineNumber: 13, originalEndLineNumber: 14, modifiedStartLineNumber: 12, modifiedEndLineNumber: 0 },
    { originalStartLineNumber: 100, originalEndLineNumber: 100, modifiedStartLineNumber: 100, modifiedEndLineNumber: 100 },
  ]
  const geometry = diffMapping(pairedPanes[0], pairedPanes[1], changes, container)
  assert.equal(geometry.left, 400)
  assert.equal(geometry.originalPadding, 40)
  assert.equal(geometry.modifiedPadding, 40)
  assert.deepEqual(geometry.connectors.map(item => item.kind), ['modified', 'removed'], 'Blocks wholly outside the viewport are omitted')
  assert.equal(geometry.connectors[0].path, 'M0 46 C17 46 17 46 34 46 L34 106 C17 106 17 86 0 86 Z')
  assert.equal(geometry.connectors[1].path, 'M0 106 C17 106 17 104.5 34 104.5 H420 V107.5 H34 C17 107.5 17 146 0 146 Z', 'One filled deletion path continues through the full right margin to the scrollbar, without a separately rasterized seam')
  const originalScroll = pairedPanes[0].getScrollTop
  const modifiedScroll = pairedPanes[1].getScrollTop
  pairedPanes[0].getScrollTop = () => 0
  pairedPanes[1].getScrollTop = () => 0
  const insertion = diffMapping(pairedPanes[0], pairedPanes[1], changes, container).connectors.find(item => item.kind === 'added')
  assert.equal(insertion.path, 'M-400 6.5 H0 C17 6.5 17 8 34 8 L34 48 C17 48 17 9.5 0 9.5 H-400 Z', 'One filled insertion path spans the full left margin and connector without manufacturing a line')
  pairedPanes[0].getScrollTop = originalScroll
  pairedPanes[1].getScrollTop = modifiedScroll

  // Logical correspondence, rather than equal scrollTop, keeps untouched lines
  // synchronized after a three-line deletion without manufacturing blank rows.
  changes = [{ originalStartLineNumber: 10, originalEndLineNumber: 12, modifiedStartLineNumber: 9, modifiedEndLineNumber: 0 }]
  updateDiff()
  pairedPanes[0].setScrollTop(388)
  assert.equal(pairedPanes[1].getScrollTop(), 328)
  assert.equal(pairedPanes[0].getScrollTop(), 388, 'A programmatic target scroll must not feed back into the source')

  // Navigation after revealing the first hunk advances the visible pair and
  // never calls the now-hidden inline DiffEditor.
  changes = [
    { originalStartLineNumber: 20, originalEndLineNumber: 20, modifiedStartLineNumber: 20, modifiedEndLineNumber: 20 },
    { originalStartLineNumber: 40, originalEndLineNumber: 40, modifiedStartLineNumber: 40, modifiedEndLineNumber: 40 },
  ]
  updateDiff()
  state.revealPairChange(0)
  state.navigateChange('next')
  assert.equal(pairedPanes[0].reveals.at(-1), 40)
  assert.equal(pairedPanes[1].reveals.at(-1), 40)
  assert.deepEqual(navigation, [], 'Visible paired navigation must not move the hidden calculator')
  state.navigateChange('previous')
  assert.equal(pairedPanes[0].reveals.at(-1), 20)
  changes = actualChanges
  await state.toggleLayout()
  assert.equal(options.at(-1).renderSideBySide, false)
  state.navigateChange('next')
  state.navigateChange('previous')
  assert.deepEqual(navigation, ['next', 'previous'])
  diff.value = { ...diff.value, after: 'another\n' }
  await nextTick()
  updateDiff()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(revealed, 2, 'A different sealed change gets one initial reveal')
  diff.value = { ...diff.value, after: 'later\n' }
  await nextTick()
  state.preservePosition()
  updateDiff()
  assert.equal(revealed, 2, 'Manual interaction before calculation completes takes priority')
  app.unmount()
  app = undefined
  assert.equal(disposed, 17, 'Unmount disposes pane/folding listeners, independent editors, calculator and shared models')
  console.log('AI file diff lifecycle passed: inline default, independent contiguous panes, scoped folding, mapped scrolling, true connector geometry and visible-pair navigation.')
} finally {
  app?.unmount()
  await server.close()
  globalThis.self = globals.self
  globalThis.document = globals.document
  globalThis.ResizeObserver = globals.ResizeObserver
  globalThis.requestAnimationFrame = globals.requestAnimationFrame
  globalThis.cancelAnimationFrame = globals.cancelAnimationFrame
  globalThis.__opscairnDiffTest = globals.testEditor
}
