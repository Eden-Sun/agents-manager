import type { Message } from '../api/types'

export interface CallTalkLine {
  id: string
  at: string
  who: 'user' | 'claude' | 'agm'
  text: string
  unheard?: boolean
  speaker?: string
  delivery?: CallDelivery
  deliveryReason?: string
  live?: boolean
}

export type CallDelivery = 'played' | 'partly' | 'dropped'

export function callDelivery(v: unknown): CallDelivery | undefined {
  return v === 'played' || v === 'partly' || v === 'dropped' ? v : undefined
}

export interface CallTalk {
  callId: string
  startedAt: string
  endedAt: string | null
  interrupted: boolean
  open: boolean
  lines: CallTalkLine[]
}

export const CALL_TALK_PREFIX = 'call:'

const isRec = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)
const text = (v: unknown): string | null => (typeof v === 'string' && v !== '' ? v : null)

const parsed = new WeakMap<object, CallTalk | null>()

function read(content: string): CallTalk | null {
  let raw: unknown
  try {
    raw = JSON.parse(content)
  } catch {
    return null
  }
  if (!isRec(raw) || raw.type !== 'voice_call') return null
  const callId = text(raw.call_id)
  const startedAt = text(raw.started_at)
  if (!callId || !startedAt) return null
  const lines: CallTalkLine[] = []
  for (const l of Array.isArray(raw.lines) ? raw.lines : []) {
    if (!isRec(l)) continue
    const id = text(l.id)
    const said = text(l.text)
    if (!id || !said || (l.who !== 'user' && l.who !== 'claude' && l.who !== 'agm')) continue
    const speaker = l.who === 'user' ? text(l.speaker) : null
    const delivery = l.who === 'claude' ? callDelivery(l.delivery) : undefined
    const reason = delivery ? text(l.delivery_reason) : null
    lines.push({
      id,
      at: text(l.at) ?? '',
      who: l.who,
      text: said,
      ...(speaker ? { speaker } : {}),
      ...(delivery ? { delivery } : {}),
      ...(reason ? { deliveryReason: reason } : {}),
    })
  }
  return { callId, startedAt, endedAt: text(raw.ended_at), interrupted: raw.interrupted === true, open: raw.open === true, lines }
}

export function parseCallTalk(msg: Pick<Message, 'role' | 'id' | 'content'>): CallTalk | null {
  if (msg.role !== 'system' || !msg.id.startsWith(CALL_TALK_PREFIX)) return null
  const known = parsed.get(msg)
  if (known !== undefined) return known
  const talk = read(msg.content)
  parsed.set(msg, talk)
  return talk
}

export function callTalkMs(talk: CallTalk): number {
  const ms = talk.endedAt ? Date.parse(talk.endedAt) - Date.parse(talk.startedAt) : 0
  return Number.isFinite(ms) ? Math.max(0, ms) : 0
}
