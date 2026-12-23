import type { Bot } from '../api/types'
import { serverUnread } from './sharedUnread'

type Mark = NonNullable<Bot['read_mark']>

function markOf(v: unknown): Mark | null {
  if (typeof v !== 'object' || v === null || Array.isArray(v)) return null
  const m = v as Record<string, unknown>
  if (typeof m.at !== 'string' || !m.at) return null
  const mark = { at: m.at, id: typeof m.id === 'string' ? m.id : '' }
  return typeof m.seq === 'number' && Number.isFinite(m.seq) ? { ...mark, seq: m.seq } : mark
}

export function applyBotRead(
  bots: readonly Bot[],
  botUnread: Record<string, number>,
  data: unknown,
  viewing: (id: string) => boolean,
  unsent: { has: (id: string) => boolean },
): { bots: Bot[]; botUnread: Record<string, number> | null } | null {
  if (typeof data !== 'object' || data === null || Array.isArray(data)) return null
  const d = data as Record<string, unknown>
  const botId = typeof d.bot_id === 'string' ? d.bot_id : ''
  const mark = markOf(d.read_mark)
  const unread = d.unread
  if (!botId || !mark || typeof unread !== 'number' || !Number.isFinite(unread) || unread < 0) return null
  if (!bots.some((b) => b.id === botId)) return null
  const next = bots.map((b) => (b.id === botId ? { ...b, read_mark: mark, unread: Math.floor(unread) } : b))
  return { bots: next, botUnread: serverUnread(next.filter((b) => b.id === botId), botUnread, viewing, unsent) }
}
