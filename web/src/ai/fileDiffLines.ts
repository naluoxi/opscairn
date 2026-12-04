import type * as Monaco from 'monaco-editor/esm/vs/editor/editor.api'

type DiffSide = 'original' | 'modified'

function changeRange(change: Monaco.editor.ILineChange, side: DiffSide) {
  const start = side === 'original' ? change.originalStartLineNumber : change.modifiedStartLineNumber
  const end = side === 'original' ? change.originalEndLineNumber : change.modifiedEndLineNumber
  // A zero end denotes an empty range after start, including before line 1.
  return end === 0 ? { start: start + 1, end: start + 1 } : { start, end: end + 1 }
}

// Coordinates describe real line tops and may contain a fractional line offset.
// EOF+1 is a valid boundary; the caller clamps before accessing an editor model.
export function mapDiffLine(
  line: number,
  changes: readonly Monaco.editor.ILineChange[],
  from: DiffSide,
): number {
  const to = from === 'original' ? 'modified' : 'original'
  let offset = 0
  for (const change of changes) {
    const source = changeRange(change, from)
    const target = changeRange(change, to)
    if (line < source.start) return line + offset
    if (source.end > source.start && line < source.end) {
      const progress = (line - source.start) / (source.end - source.start)
      return target.start + progress * (target.end - target.start)
    }
    // An empty source range maps its boundary after the inserted target lines.
    // The inverse maps those inserted lines to the same source boundary.
    offset = target.end - source.end
  }
  return line + offset
}

export function unchangedFoldRanges(
  changes: readonly Monaco.editor.ILineChange[],
  originalLineCount: number,
  modifiedLineCount: number,
  context = 3,
  minimum = 8,
): { original: Monaco.languages.FoldingRange[]; modified: Monaco.languages.FoldingRange[] } {
  const original: Monaco.languages.FoldingRange[] = []
  const modified: Monaco.languages.FoldingRange[] = []
  const keep = Math.max(0, Math.floor(context))
  const minimumHidden = Math.max(1, Math.floor(minimum))
  let originalStart = 1
  let modifiedStart = 1

  const foldGap = (originalEnd: number, modifiedEnd: number) => {
    const leftEnd = Math.min(originalEnd, originalLineCount + 1)
    const rightEnd = Math.min(modifiedEnd, modifiedLineCount + 1)
    const length = leftEnd - originalStart
    if (length !== rightEnd - modifiedStart || length <= 0) return
    // FoldingRange.start stays visible. Even context=0 needs a real first-line
    // anchor when the shared region begins at the start of either file.
    const leading = Math.max(keep, originalStart === 1 || modifiedStart === 1 ? 1 : 0)
    if (length - leading - keep < minimumHidden) return
    original.push({ start: originalStart + leading - 1, end: leftEnd - keep - 1 })
    modified.push({ start: modifiedStart + leading - 1, end: rightEnd - keep - 1 })
  }

  for (const change of changes) {
    const before = changeRange(change, 'original')
    const after = changeRange(change, 'modified')
    foldGap(before.start, after.start)
    originalStart = before.end
    modifiedStart = after.end
  }
  foldGap(originalLineCount + 1, modifiedLineCount + 1)
  return { original, modified }
}
