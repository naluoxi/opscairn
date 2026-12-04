import { Tokenizer, type MarkedExtension } from 'marked'

// Consider only a plain, single-line label. Leave nested or escaped markup to Marked.
const plainPair = /^\*\*([^*_~`\\<>\[\]\r\n]+)\*\*(?!\*)/u
const cjk = /[\p{Script_Extensions=Han}\p{Script_Extensions=Hiragana}\p{Script_Extensions=Katakana}\p{Script_Extensions=Hangul}]/u
const eastAsianForms = /[\uFE10-\uFE19\uFE30-\uFE6B\uFF01-\uFF65]/u

function cjkBoundary(punctuation: string | undefined, neighbor: string) {
  return !!punctuation && /^[\p{L}\p{N}]$/u.test(neighbor)
    && (cjk.test(neighbor) || cjk.test(punctuation) || eastAsianForms.test(punctuation))
}

export const cjkStrong: MarkedExtension = {
  tokenizer: {
    emStrong(src, maskedSrc, prevChar = '') {
      const match = plainPair.exec(src)
      if (!match || this.lexer.state.inRawBlock) return false
      const [raw, label] = match
      // Marked aligns its code/link/escape mask with the remaining input from the end.
      const offset = maskedSrc.length - src.length
      const before = maskedSrc.slice(Math.max(0, offset - 2), offset).match(/.$/u)?.[0] ?? ''
      // A preceding escaped star can look like the start of a fresh double run.
      // Marked masks escaped punctuation with plus signs and clears prevChar.
      if (before === '*' || (!prevChar && before === '+') || !maskedSrc.startsWith(raw, offset)) return false

      const after = src.slice(raw.length).match(/^./u)?.[0] ?? ''
      const open = cjkBoundary(label.match(/^\p{P}/u)?.[0], before)
      const close = cjkBoundary(label.match(/\p{P}$/u)?.[0], after)
      if (!open && !close) return false

      // Treat only the CJK boundary as a span edge. Marked still validates both
      // delimiters and tokenizes the original text with the current instance.
      const span = close ? raw : raw + after
      const token = Tokenizer.prototype.emStrong.call(this, span, span, open ? '' : prevChar)
      return token?.type === 'strong' && token.raw === raw ? token : false
    },
  },
}
