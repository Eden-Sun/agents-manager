import type { Message } from '../api/types'

export interface ScheduledNote {
  text: string
  scheduledTaskId: string | null
  at: string | null
}

const isRec = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)
const text = (v: unknown): string | null => (typeof v === 'string' && v !== '' ? v : null)

const parsed = new WeakMap<object, ScheduledNote | null>()

function read(content: string): ScheduledNote | null {
  let raw: unknown
  try {
    raw = JSON.parse(content)
  } catch {
    return null
  }
  if (!isRec(raw) || raw.type !== 'scheduled') return null
  const said = text(raw.text)
  if (!said) return null
  return { text: said, scheduledTaskId: text(raw.scheduled_task_id), at: text(raw.at) }
}

export function parseScheduledNote(msg: Pick<Message, 'role' | 'id' | 'content'>): ScheduledNote | null {
  if (msg.role !== 'system') return null
  const known = parsed.get(msg)
  if (known !== undefined) return known
  const note = read(msg.content)
  parsed.set(msg, note)
  return note
}
