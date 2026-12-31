import DOMPurify from 'dompurify'
import { Marked, Renderer, type Token, type Tokens } from 'marked'
import type { AITurn, AIWebSource } from '@/apis/ai'
import { cjkStrong } from './cjkStrong'

const sourceID = /^W[a-z0-9]{1,13}\.[1-9][0-9]?$/

export function webSiteIconURL(source: AIWebSource): string {
  const id = source.origin_id || source.id
  return sourceID.test(id) ? '/api/ai/web-source-icons/' + id : ''
}

function escapeLabel(label: string): string {
  return label.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')
}

function iconMarkup(source: AIWebSource) {
  const label = escapeLabel(sourceSite(source).slice(0, 1).toUpperCase())
  const icon = webSiteIconURL(source)
  return '<span class="ai-site-icon" aria-hidden="true"'
    + (icon ? ' data-web-icon="' + icon + '"' : '') + '><span>' + label + '</span></span>'
}

const tags = ['p', 'br', 'strong', 'em', 'del', 'blockquote', 'pre', 'code', 'ul', 'ol', 'li', 'a',
  'h1', 'h2', 'h3', 'h4', 'hr', 'table', 'thead', 'tbody', 'tr', 'th', 'td']
const attrs = ['href', 'title', 'class']
const marker = /^\[\[web:(W[a-z0-9]+\.\d+(?:,\s*W[a-z0-9]+\.\d+){0,7})\]\]/
const pending = /^\[\[(?:w(?:e(?:b(?::[W0-9a-z.,\s]*\]?)?)?)?)?$/
const citationPunctuation = /^[ \t]*[，。！？；：、,.!?;:]/

function withTrailingCitations(tokens: Token[]): Token[] {
  const citations: Token[] = []
  let previousText: Tokens.Text | undefined
  let afterCitation = false

  function removeCitations(inline: Token[]): Token[] {
    return inline.filter(token => {
      if (token.type === 'sourceCitation') {
        citations.push(token)
        afterCitation = true
        return false
      }
      if (token.type === 'text' && !token.tokens) {
        const text = token as Tokens.Text
        // A marker followed by punctuation may have been separated by spaces.
        if (afterCitation && citationPunctuation.test(text.text)) {
          if (previousText) previousText.text = previousText.text.replace(/[ \t]+$/, '')
          text.text = text.text.replace(/^[ \t]+/, '')
        }
        previousText = text
        afterCitation = false
      } else if ('tokens' in token && token.tokens && token.type !== 'image') {
        token.tokens = removeCitations(token.tokens)
      } else {
        previousText = undefined
        afterCitation = false
      }
      return true
    })
  }

  return [...removeCitations(tokens), ...citations]
}

export function sourceSite(source: AIWebSource): string {
  try {
    const url = new URL(source.url)
    return !url.username && !url.password && ['https:', 'http:'].includes(url.protocol)
      ? url.hostname.replace(/^www\./, '') : ''
  } catch {
    return ''
  }
}

export function isWebToolSource(value: unknown): value is AIWebSource {
  if (!value || typeof value !== 'object') return false
  const source = value as Partial<AIWebSource>
  return typeof source.id === 'string' && sourceID.test(source.id)
    && typeof source.title === 'string' && typeof source.url === 'string' && !!sourceSite(source as AIWebSource)
}

function citationMarkup(citations: readonly AIWebSource[], pageLabel?: string): string {
  const source = citations[0]
  if (!source) return ''
  const site = escapeLabel(sourceSite(source))
  const count = citations.length - 1
  const countLabel = count ? '<span class="ai-web-citation-count">+' + count + '</span>' : ''
  const label = pageLabel ? ' aria-label="' + escapeLabel(pageLabel) + '"' : ''
  return '<button type="button" class="ai-web-citation" aria-haspopup="dialog" aria-expanded="false" data-web-citation="'
    + citations.map(source => source.id).join(',') + '"' + label
    + '>' + iconMarkup(source) + '<span><span class="ai-web-citation-host" title="' + site + '">' + site
    + '</span>' + countLabel + '</span></button>'
}

export function renderWebToolCitations(sources: readonly AIWebSource[]): string {
  return sources.filter(isWebToolSource).map(source => citationMarkup([source], source.title)).join('')
}

export function turnWebSources(turn: AITurn): AIWebSource[] {
  const sources = (turn.segments ?? []).flatMap(segment => segment.type === 'web_sources' ? segment.web_sources ?? [] : [])
  return [...new Map(sources.map(source => [source.id, source])).values()]
}

// Build only from authorized segments in this conversation. Never register
// references from answer text, tool arguments, or a later turn.
export function conversationWebSources(turns: readonly AITurn[]) {
  const byTurn = new Map<string, AIWebSource[]>()
  const known = new Set<string>()
  let sources: AIWebSource[] = []
  for (const turn of turns) {
    const added = turnWebSources(turn).filter(source => isWebToolSource(source) && !known.has(source.id))
    if (added.length) {
      for (const source of added) known.add(source.id)
      sources = sources.concat(added)
    }
    byTurn.set(turn.id, sources)
  }
  return byTurn
}

export function renderAnswer(content: string, sources: readonly AIWebSource[], streaming = false) {
  const catalog = new Map(sources.filter(source => sourceSite(source)).map(source => [source.id, source]))
  const used = new Map<string, AIWebSource>()
  const blocks: { language: string; text: string }[] = []
  const markdown = new Marked(cjkStrong, {
    breaks: true,
    walkTokens(token) {
      // Marked represents tight list item paragraphs as block text tokens.
      if ((token.type === 'paragraph' || token.type === 'text') && token.tokens) {
        token.tokens = withTrailingCitations(token.tokens)
      }
    },
    renderer: {
      // Only extension-generated controls carry source IDs. Neutralize model HTML
      // before the final sanitizer permits the extension's button attribute.
      image() { return '' },
      code(token) {
        // Only the generated slot goes through v-html. Vue renders the original code as text.
        const index = blocks.length
        blocks.push({ language: token.lang?.split(/\s+/, 1)[0] ?? '', text: token.text })
        return '<div class="ai-code-block" data-code-block="' + index + '"></div>'
      },
      table(token) {
        return '<div class="ai-markdown-table">' + Renderer.prototype.table.call(this, token) + '</div>'
      },
      html(token) {
        return DOMPurify.sanitize(token.raw, { ALLOWED_TAGS: tags, ALLOWED_ATTR: attrs, ALLOW_DATA_ATTR: false })
      },
    },
    extensions: [{
      name: 'sourceCitation',
      level: 'inline',
      start(src) {
        const full = src.indexOf('[[web:')
        if (!streaming) return full
        const tail = src.lastIndexOf('[[')
        return full >= 0 ? full : tail >= 0 && pending.test(src.slice(tail)) ? tail : undefined
      },
      tokenizer(src) {
        const match = marker.exec(src)
        if (!match) return streaming && pending.test(src) ? { type: 'sourceCitation', raw: src, ids: [] } : undefined
        return { type: 'sourceCitation', raw: match[0], ids: match[1]!.split(',').map(id => id.trim()) }
      },
      renderer(token: Tokens.Generic) {
        const citations = new Map<string, AIWebSource>()
        for (const id of token.ids) {
          const source = catalog.get(id)
          if (!source) continue
          const origin = source.origin_id || source.id
          if (!citations.has(origin)) citations.set(origin, source)
          if (!used.has(origin)) used.set(origin, source)
        }
        return citationMarkup([...citations.values()])
      },
    }],
  })
  return {
    html: DOMPurify.sanitize(markdown.parse(content, { async: false }), {
      ALLOWED_TAGS: [...tags, 'button', 'span', 'div'],
      ALLOWED_ATTR: [...attrs, 'type', 'data-code-block', 'data-web-citation', 'data-web-icon', 'aria-haspopup', 'aria-expanded', 'aria-hidden'],
      ALLOW_DATA_ATTR: false,
    }),
    blocks,
    cited: [...used.values()],
  }
}
