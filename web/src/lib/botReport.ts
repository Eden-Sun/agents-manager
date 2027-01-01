import type { Message } from '../api/types'
import { relayTurnIds } from '../store/unread'
import { isDaemonNotice } from './childNotice'
import { RELAY_PREVIEW_MAX, relayPreview, type RelayPreview } from './relayPreview'

export interface ReportScope {
  expertMember: boolean
  parentId: string | null
}

export function reportTurnIds(messages: readonly Message[], inFlightTurnId: string | null, scope: ReportScope): Set<string> {
  const turns = relayTurnIds(messages)
  if (!scope.expertMember) {
    const reports = new Set<string>()
    for (const m of messages) {
      if (m.role !== 'user' || !m.turn_id || m.relay_from == null) continue
      if (m.relay_tracked === true || m.relay_from === scope.parentId) reports.add(m.turn_id)
    }
    for (const id of turns) if (!reports.has(id)) turns.delete(id)
  }
  if (inFlightTurnId) turns.delete(inFlightTurnId)
  for (const m of messages) {
    if (m.role === 'user' && m.turn_id && m.relay_from != null && isDaemonNotice(m.content)) turns.delete(m.turn_id)
  }
  return turns
}

export function isBotReport(msg: Pick<Message, 'role' | 'turn_id'>, turns: ReadonlySet<string>): boolean {
  return msg.role === 'assistant' && msg.turn_id != null && turns.has(msg.turn_id)
}

function plainLine(line: string): string {
  return line
    .replace(/^(?:#{1,6}|>+|[-*+]|\d+[.)])\s+/, '')
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\*\*|__|`/g, '')
    .replace(/\s+/g, ' ')
    .trim()
}

function isRuleOrFence(trimmed: string): boolean {
  return (
    trimmed === '' ||
    /^[-*_]{3,}$/.test(trimmed) ||
    /^={3,}$/.test(trimmed) ||
    /^(?:```|~~~)/.test(trimmed) ||
    /^\|?[\s:-]+\|[\s|:-]*$/.test(trimmed)
  )
}

function isSetextUnderline(trimmed: string | undefined): boolean {
  return trimmed !== undefined && /^(?:={3,}|-{3,})$/.test(trimmed)
}

function isHeadingOrLabel(trimmed: string, nextTrimmed: string | undefined): boolean {
  if (/^#{1,6}\s+/.test(trimmed)) return true
  if (isSetextUnderline(nextTrimmed)) return true
  const plain = plainLine(trimmed)
  if (!plain || [...plain].length > 32) return false
  return /^\*\*[^*]+\*\*$/.test(trimmed) || /^__[^_]+__$/.test(trimmed) || /[:：]$/.test(trimmed)
}

function summaryLine(content: string): string {
  const lines = content.split('\n').map((l) => l.trim())
  let heading: string | null = null
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (isRuleOrFence(line)) continue
    const next = lines[i + 1]
    if (isHeadingOrLabel(line, next)) {
      if (heading === null) {
        const clean = plainLine(line).replace(/[:：]+$/, '').trim()
        if (clean) heading = clean
      }
      if (isSetextUnderline(next)) i++
      continue
    }
    const body = plainLine(line)
    if (!body) continue
    return heading ? `${heading} — ${body}` : body
  }
  return heading ?? ''
}

export function reportPreview(content: string): RelayPreview {
  const base = relayPreview(content)
  const chars = [...summaryLine(content)]
  const text = chars.length > RELAY_PREVIEW_MAX ? `${chars.slice(0, RELAY_PREVIEW_MAX).join('')}…` : chars.join('')
  return { ...base, text }
}
