import type { Message } from '../api/types'
import { relayTurnIds } from '../store/unread'
import { isDaemonNotice } from './childNotice'
import { RELAY_PREVIEW_MAX, relayPreview, type RelayPreview } from './relayPreview'

export function reportTurnIds(messages: readonly Message[], inFlightTurnId: string | null): Set<string> {
  const turns = relayTurnIds(messages)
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
    .replace(/\*\*|__|`/g, '')
    .trim()
}

export function reportPreview(content: string): RelayPreview {
  const base = relayPreview(content)
  const first = content.split('\n').find((l) => l.trim() !== '')?.trim() ?? ''
  const chars = [...plainLine(first)]
  const text = chars.length > RELAY_PREVIEW_MAX ? `${chars.slice(0, RELAY_PREVIEW_MAX).join('')}…` : chars.join('')
  return { ...base, text }
}
