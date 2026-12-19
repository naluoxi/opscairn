import assert from 'node:assert/strict'
import { NodeTypes, parse } from '@vue/compiler-dom'

// Inspect rendered elements so escaped text and comments cannot be mistaken for markup.
export function assertNoElements(html, ...tags) {
  function check(node) {
    for (const child of node.children) {
      if (child.type !== NodeTypes.ELEMENT) continue
      assert.ok(!tags.includes(child.tag.toLowerCase()), `Unexpected <${child.tag}> in rendered HTML`)
      check(child)
    }
  }
  check(parse(html))
}
