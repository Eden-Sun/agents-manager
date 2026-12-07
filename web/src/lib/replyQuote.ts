import type { ReplyQuote } from '../api/types'
import { userTimeZone, zonedParts } from './userTime'

export const QUOTE_MAX_CHARS = 1000
export const TRACK_TITLE_MAX_CHARS = 80

function clampChars(text: string, max: number): string {
  const chars = Array.from(text)
  return chars.length > max ? `${chars.slice(0, max).join('')}…` : text
}

export function clampQuote(text: string): string {
  return clampChars(text.trim(), QUOTE_MAX_CHARS)
}

export function trackingTitle(text: string): string {
  const first = (text.trim().split('\n')[0] ?? '').trim()
  return Array.from(first).slice(0, TRACK_TITLE_MAX_CHARS).join('')
}

export function singleLine(text: string, max: number): string {
  const first = text.split('\n').map((line) => line.trim()).find((line) => line.length > 0) ?? ''
  return clampChars(first, max)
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
