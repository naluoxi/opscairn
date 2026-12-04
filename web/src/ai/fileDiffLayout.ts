import type { editor } from 'monaco-editor/esm/vs/editor/editor.api'

export interface DiffConnector {
  kind: 'modified' | 'added' | 'removed'
  path: string
}

export interface DiffMapping {
  left: number
  width: number
  height: number
  split: number
  originalPadding: number
  modifiedPadding: number
  connectors: DiffConnector[]
}

const emptyRangeHeight = 3

function lineEdges(pane: editor.ICodeEditor, start: number, end: number) {
  const scroll = pane.getScrollTop()
  if (end === 0) {
    // Empty ranges anchor at a real line boundary, without adding model lines
    // or visual alignment zones to the opposite editor.
    const anchor = start === 0
      ? pane.getTopForLineNumber(1, true)
      : pane.getBottomForLineNumber(start)
    return {
      top: anchor - scroll - emptyRangeHeight / 2,
      bottom: anchor - scroll + emptyRangeHeight / 2,
    }
  }
  return {
    top: pane.getTopForLineNumber(start) - scroll,
    bottom: pane.getBottomForLineNumber(end) - scroll,
  }
}

// Read public editor geometry after layout; never infer model lines from DOM
// classes, virtualized text nodes or a second independently computed diff.
export function diffMapping(original: editor.ICodeEditor, modified: editor.ICodeEditor, changes: readonly editor.ILineChange[], container: HTMLElement): DiffMapping | undefined {
  const originalBox = original.getDomNode()?.getBoundingClientRect()
  const modifiedBox = modified.getDomNode()?.getBoundingClientRect()
  if (!originalBox || !modifiedBox || !container.offsetWidth) return
  const box = container.getBoundingClientRect()
  const originalLayout = original.getLayoutInfo()
  const modifiedLayout = modified.getLayoutInfo()
  const left = originalBox.right - box.left
  const right = modifiedBox.left - box.left
  const width = Math.max(0, right - left)
  const height = Math.min(originalLayout.height, modifiedLayout.height)
  const connectors: DiffConnector[] = []
  for (const change of changes) {
    const before = lineEdges(original, change.originalStartLineNumber, change.originalEndLineNumber)
    const after = lineEdges(modified, change.modifiedStartLineNumber, change.modifiedEndLineNumber)
    if (Math.max(before.bottom, after.bottom) < 0 || Math.min(before.top, after.top) > height) continue
    const middle = width / 2
    const kind = change.originalEndLineNumber === 0 ? 'added' : change.modifiedEndLineNumber === 0 ? 'removed' : 'modified'
    const emptyLeft = originalBox.left - originalBox.right
    const emptyRight = modifiedBox.right - box.left - modifiedLayout.verticalScrollbarWidth - left
    // Include the empty-side strip in the same filled path as the connector.
    // Separate SVG/HTML edges can leave a subpixel seam at fractional layouts.
    const start = kind === 'added' ? `M${emptyLeft} ${before.top} H0` : `M0 ${before.top}`
    const end = kind === 'removed'
      ? `H${emptyRight} V${after.bottom} H${width}`
      : `L${width} ${after.bottom}`
    const close = kind === 'added' ? `H${emptyLeft} Z` : 'Z'
    connectors.push({
      kind,
      path: `${start} C${middle} ${before.top} ${middle} ${after.top} ${width} ${after.top} ${end} C${middle} ${after.bottom} ${middle} ${before.bottom} 0 ${before.bottom} ${close}`,
    })
  }
  return {
    left, width, height,
    split: modifiedBox.left - box.left,
    originalPadding: originalLayout.contentLeft,
    modifiedPadding: modifiedLayout.contentLeft,
    connectors,
  }
}
