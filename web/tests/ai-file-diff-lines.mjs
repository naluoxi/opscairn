import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()

try {
  const { mapDiffLine, unchangedFoldRanges } = await server.ssrLoadModule('/src/ai/fileDiffLines.ts')
  const change = (originalStartLineNumber, originalEndLineNumber, modifiedStartLineNumber, modifiedEndLineNumber) => Object.freeze({
    originalStartLineNumber, originalEndLineNumber, modifiedStartLineNumber, modifiedEndLineNumber,
    charChanges: undefined,
  })
  const changes = Object.freeze([
    change(5, 0, 6, 8),
    change(20, 21, 23, 26),
    change(40, 43, 44, 0),
  ])
  for (const [line, expected] of [
    [1, 1], [5.75, 5.75], [6, 9], [19.5, 22.5],
    [20, 23], [20.5, 24], [21, 25], [21.5, 26], [22, 27],
    [30.25, 35.25], [40, 45], [41.5, 45], [43.75, 45], [44, 45], [60, 61], [61, 62],
  ]) {
    assert.equal(mapDiffLine(line, changes, 'original'), expected, `Original line ${line}`)
  }
  for (const [line, expected] of [
    [1, 1], [5.75, 5.75], [6, 6], [7.5, 6], [8.99, 6], [9, 6],
    [23, 20], [24.5, 20.75], [26, 21.5], [27, 22], [35.25, 30.25],
    [44.75, 39.75], [45, 44], [61, 60], [62, 61],
  ]) {
    assert.equal(mapDiffLine(line, changes, 'modified'), expected, `Modified line ${line}`)
  }
  for (const line of [1, 3.25, 5.99, 6, 10.5, 19.5, 20, 20.125, 21.875, 22, 30.25, 39.99, 44, 48.5, 60, 61]) {
    const mapped = mapDiffLine(line, changes, 'original')
    assert.ok(Math.abs(mapDiffLine(mapped, changes, 'modified') - line) < 1e-9, `Invertible original interval at ${line}`)
  }
  assert.equal(mapDiffLine(41, changes, 'original'), mapDiffLine(43, changes, 'original'), 'Deletion interiors collapse to one real boundary')
  assert.equal(mapDiffLine(6, changes, 'modified'), mapDiffLine(8, changes, 'modified'), 'Insertion interiors collapse to one real boundary')

  const initialInsertion = [change(0, 0, 1, 3)]
  assert.equal(mapDiffLine(1, initialInsertion, 'original'), 4)
  assert.equal(mapDiffLine(2.5, initialInsertion, 'modified'), 1)
  assert.equal(mapDiffLine(4, initialInsertion, 'modified'), 1)
  const initialDeletion = [change(1, 3, 0, 0)]
  assert.equal(mapDiffLine(2.5, initialDeletion, 'original'), 1)
  assert.equal(mapDiffLine(1, initialDeletion, 'modified'), 4)
  const finalInsertion = [change(10, 0, 11, 12)]
  assert.equal(mapDiffLine(10.5, finalInsertion, 'original'), 10.5)
  assert.equal(mapDiffLine(11, finalInsertion, 'original'), 13)
  assert.equal(mapDiffLine(12.5, finalInsertion, 'modified'), 11)
  const finalDeletion = [change(9, 10, 8, 0)]
  assert.equal(mapDiffLine(10.5, finalDeletion, 'original'), 9)
  assert.equal(mapDiffLine(9, finalDeletion, 'modified'), 11)
  for (const line of [0, 0.5, 1, 1.25, 99]) assert.equal(mapDiffLine(line, [], 'original'), line)

  const folds = unchangedFoldRanges(changes, 60, 61)
  assert.deepEqual(folds, {
    original: [{ start: 8, end: 16 }, { start: 24, end: 36 }, { start: 46, end: 57 }],
    modified: [{ start: 11, end: 19 }, { start: 29, end: 41 }, { start: 47, end: 58 }],
  })
  for (const side of ['original', 'modified']) {
    for (let index = 0; index < folds[side].length; index++) {
      const range = folds[side][index]
      const other = folds[side === 'original' ? 'modified' : 'original'][index]
      assert.equal(range.end - range.start, other.end - other.start, 'Folded real-line counts match')
      assert.equal(mapDiffLine(range.start + 1, changes, side), other.start + 1)
      assert.equal(mapDiffLine(range.end, changes, side), other.end)
      for (const item of changes) {
        const start = item[`${side}StartLineNumber`]
        const end = item[`${side}EndLineNumber`]
        if (end !== 0) assert.ok(range.end < start || range.start >= end, 'A fold cannot hide a changed real line')
      }
    }
  }
  assert.deepEqual(unchangedFoldRanges([], 14, 14), {
    original: [{ start: 3, end: 11 }], modified: [{ start: 3, end: 11 }],
  }, 'The minimum applies to the actual hidden lines, excluding retained context')
  assert.deepEqual(unchangedFoldRanges([], 13, 13), { original: [], modified: [] })
  assert.deepEqual(unchangedFoldRanges([], 12, 12, 2, 4), {
    original: [{ start: 2, end: 10 }], modified: [{ start: 2, end: 10 }],
  })
  assert.deepEqual(unchangedFoldRanges([], 10, 10, 0, 1), {
    original: [{ start: 1, end: 10 }], modified: [{ start: 1, end: 10 }],
  }, 'Even zero context preserves a visible real-line anchor')
  for (const counts of [[0, 0], [1, 1], [0, 3]]) {
    assert.deepEqual(unchangedFoldRanges([], ...counts), { original: [], modified: [] })
  }
  assert.deepEqual(unchangedFoldRanges(initialInsertion, 0, 3), { original: [], modified: [] })
  assert.deepEqual(unchangedFoldRanges(initialDeletion, 3, 0), { original: [], modified: [] })
  assert.deepEqual(unchangedFoldRanges([change(1, 20, 1, 40)], 20, 40), { original: [], modified: [] }, 'Whole-file replacements contain no shared region to hide')
  assert.deepEqual(unchangedFoldRanges([], 20, 21), { original: [], modified: [] }, 'Inconsistent metadata cannot invent a shared unchanged region')
  console.log('AI file diff line mapping passed: continuous offsets, fractional replacements, insertion/deletion boundaries, invertible intervals and paired context folds.')
} finally {
  await server.close()
}
