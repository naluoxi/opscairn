import { tr } from '@/i18n'

import { Marked, Parser, type MarkedToken, type Token } from 'marked'
import DOMPurify from 'dompurify'
import type { AITurn } from '@/apis/ai'
import { cjkStrong } from './cjkStrong'

export interface MessageNavigationItem {
  key: string
  turnId: string
  messageId?: string
  title: string
  reply?: string
}

export function messageAnchorKey(turnId: string, messageId?: string): string {
  return messageId ? `turn-${turnId}-message-${messageId}` : `turn-${turnId}`
}

function excerpt(text: string): string {
  const line = text.trim().replace(/\s+/gu, ' ')
  const chars = Array.from(line.slice(0, 321))
  return chars.length > 160 ? chars.slice(0, 159).join('') + '…' : line
}

// Keep ownership with the segment so switching conversations releases its preview.
const replies = new WeakMap<object, { source: string; preview: string }>()
const markdown = new Marked(cjkStrong, { gfm: true, breaks: true })

function htmlText(html: string): string {
  // Server rendering has no DOM sanitizer; it never surfaces raw HTML.
  if (!DOMPurify.isSupported) return ''
  const fragment = DOMPurify.sanitize(html, {
    ALLOWED_TAGS: ['p', 'br', 'li', 'pre', 'h1', 'h2', 'h3', 'h4'],
    ALLOWED_ATTR: [],
    RETURN_DOM_FRAGMENT: true,
  })
  if (!fragment) return ''
  for (const br of fragment.querySelectorAll('br')) br.replaceWith(' ')
  const first = [...fragment.children].find(element => element.textContent?.trim())
  return (first ?? fragment).textContent ?? ''
}

function inlineText(tokens: Token[]): string {
  if (tokens.some(token => token.type === 'html')) {
    return htmlText(Parser.parseInline(tokens, { breaks: true }))
  }
  return (tokens as MarkedToken[]).map(token => {
    if (token.type === 'image' || token.type === 'html') return ''
    if (token.type === 'br') return ' '
    if ('tokens' in token && token.tokens) return inlineText(token.tokens)
    return 'text' in token ? token.text : ''
  }).join('')
}

function firstBlockText(tokens: Token[]): string {
  for (const block of tokens as MarkedToken[]) {
    let text = ''
    if (block.type === 'list') {
      for (const item of block.items) {
        text = firstBlockText(item.tokens)
        if (text) break
      }
    } else if (block.type === 'blockquote') {
      text = firstBlockText(block.tokens)
    } else if (block.type === 'table') {
      text = block.header.map(cell => inlineText(cell.tokens)).join(' ')
    } else if (block.type === 'html') {
      text = htmlText(block.text)
    } else if (block.type === 'code') {
      text = block.text
    } else if ('tokens' in block && block.tokens) {
      text = inlineText(block.tokens)
    } else if (block.type === 'text') {
      text = block.text
    }
    if (text.trim()) return excerpt(text)
  }
  return ''
}

function replyExcerpt(owner: object, content: string): string {
  const old = replies.get(owner)
  if (old?.source === content) return old.preview
  const preview = firstBlockText(markdown.lexer(content))
  replies.set(owner, { source: content, preview })
  return preview
}

export function messageNavigation(turns: readonly AITurn[]): MessageNavigationItem[] {
  const items: MessageNavigationItem[] = []
  for (const turn of turns) {
    let current: MessageNavigationItem | undefined
    if (turn.source !== 'execution') {
      const count = turn.images?.length ?? 0
      const files = turn.attachments?.map(file => file.deleted ? tr('ai.library.deleted') : file.name).join(', ')
      const title = excerpt(turn.input) || (files && excerpt(files)) ||
        (count === 1 ? tr('ai.messageNavigation.image') : count ? tr('ai.messageNavigation.zhangImage', { count }) : '')
      if (title) {
        current = { key: messageAnchorKey(turn.id), turnId: turn.id, title }
        items.push(current)
      }
    }

    if (!turn.segments?.length) {
      const reply = current && turn.output && replyExcerpt(turn, turn.output)
      if (current && reply) current.reply = reply
      continue
    }

    const guidance = new Map(turn.user_messages?.map(message => [message.id, message]))
    for (const segment of turn.segments) {
      if (segment.type === 'user_message' && segment.message_id) {
        const message = guidance.get(segment.message_id)
        if (!message || message.mode !== 'steer' || message.status !== 'included') continue
        current = {
          key: messageAnchorKey(turn.id, message.id),
          turnId: turn.id,
          messageId: message.id,
          title: excerpt(message.content),
        }
        items.push(current)
        guidance.delete(message.id)
      } else if (current && !current.reply && segment.type === 'text' && segment.text) {
        const reply = replyExcerpt(segment, segment.text)
        if (reply) current.reply = reply
      }
    }
  }
  return items
}
