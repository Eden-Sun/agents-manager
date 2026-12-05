import type { ReplyQuote } from '../api/types'
import { userTimeZone, zonedParts } from './userTime'

export const QUOTE_MAX_CHARS = 1000
export const WHOLE_QUOTE_MAX_CHARS = 200
export const TRACK_TITLE_MAX_CHARS = 80

export type QuoteSegmentKind = 'paragraph' | 'list' | 'row' | 'code'

export interface QuoteSegment {
  kind: QuoteSegmentKind
  text: string
}

const LIST_MARK = /^\s*(?:[-*+]|\d+[.)])\s+/
const TABLE_SEPARATOR = /^\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/

function clampChars(text: string, max: number): string {
  const chars = Array.from(text)
  return chars.length > max ? `${chars.slice(0, max).join('')}…` : text
}

export function clampQuote(text: string): string {
  return clampChars(text.trim(), QUOTE_MAX_CHARS)
}

export function isShortMessage(content: string): boolean {
  const body = content.trim()
  return !body.includes('\n\n') && !body.includes('\n') && Array.from(body).length <= WHOLE_QUOTE_MAX_CHARS
}

export function wholeMessageQuote(content: string): string {
  return clampChars(content.trim(), WHOLE_QUOTE_MAX_CHARS)
}

export function trackingTitle(text: string): string {
  const first = (text.trim().split('\n')[0] ?? '').trim()
  return Array.from(first).slice(0, TRACK_TITLE_MAX_CHARS).join('')
}

export function singleLine(text: string, max: number): string {
  const first = text.split('\n').map((line) => line.trim()).find((line) => line.length > 0) ?? ''
  return clampChars(first, max)
}

export function segmentMessage(content: string): QuoteSegment[] {
  const out: QuoteSegment[] = []
  const lines = content.replace(/\r\n?/g, '\n').split('\n')
  let paragraph: string[] = []
  let inCode = false
  let code: string[] = []
  let listItem: string[] | null = null
  const flushParagraph = () => {
    if (paragraph.length) out.push({ kind: 'paragraph', text: paragraph.join('\n').trim() })
    paragraph = []
  }
  const flushList = () => {
    if (listItem) out.push({ kind: 'list', text: listItem.join('\n').trim() })
    listItem = null
  }
  for (const line of lines) {
    if (inCode) {
      if (/^\s*```/.test(line)) {
        out.push({ kind: 'code', text: code.join('\n') })
        code = []
        inCode = false
      } else code.push(line)
      continue
    }
    if (/^\s*```/.test(line)) {
      flushParagraph()
      flushList()
      inCode = true
      continue
    }
    if (line.trim() === '') {
      flushParagraph()
      flushList()
      continue
    }
    if (line.trimStart().startsWith('|')) {
      flushParagraph()
      flushList()
      if (!TABLE_SEPARATOR.test(line.trim())) out.push({ kind: 'row', text: line.trim() })
      continue
    }
    if (LIST_MARK.test(line)) {
      flushParagraph()
      flushList()
      listItem = [line.replace(LIST_MARK, '')]
      continue
    }
    if (listItem && /^\s+\S/.test(line)) {
      listItem.push(line.trim())
      continue
    }
    flushList()
    paragraph.push(line)
  }
  if (inCode && code.length) out.push({ kind: 'code', text: code.join('\n') })
  flushParagraph()
  flushList()
  return out.filter((seg) => seg.text.length > 0)
}

export function localClock(iso: string, now: number = Date.now(), zone: string = userTimeZone()): string {
  const at = new Date(iso)
  if (Number.isNaN(at.getTime())) return ''
  const a = zonedParts(at, zone)
  const b = zonedParts(now, zone)
  const p = (n: number) => String(n).padStart(2, '0')
  const hm = `${p(a.hour)}:${p(a.minute)}`
  if (a.year === b.year && a.month === b.month && a.day === b.day) return hm
  return `${a.year}-${p(a.month)}-${p(a.day)} ${hm}`
}

export function replyQuoteFromMessage(msg: { id: string; role: string; created_at: string }, quote: string): ReplyQuote {
  return { message_id: msg.id, who: msg.role === 'assistant' ? 'assistant' : 'user', when: localClock(msg.created_at), quote: clampQuote(quote) }
}
