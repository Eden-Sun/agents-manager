export type MeetingState = 'briefing' | 'ready' | 'joining' | 'in_meeting' | 'leaving' | 'ended' | 'failed'
export type MeetingSpeakMode = 'off' | 'called' | 'free'

export const DEFAULT_MEETING_NAME = '弱雞'

export interface MeetingError {
  code: string
  message: string
}

export interface MeetingWish {
  id: string
  index: number
  text: string
}

export interface Meeting {
  id: string
  bot_id: string
  state: MeetingState
  participants: number | null
  listen: boolean
  speak: MeetingSpeakMode
  name?: string
  met?: boolean
  reconnecting?: boolean
  joined_at: string | null
  alone_until: string | null
  briefing?: string
  wishes?: MeetingWish[]
  wishes_handled?: number[]
  error?: MeetingError | null
  end_reason?: string | null
}

export interface MeetingCaption {
  seq: number
  who: 'user' | 'claude'
  text: string
  at: string
  unheard?: boolean
}

export interface JoinMeetingInput {
  link: string
  password: string
  briefing: string
}

const VALID_STATES = new Set<MeetingState>(['briefing', 'ready', 'joining', 'in_meeting', 'leaving', 'ended', 'failed'])

function isRec(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null
}

export function normalizeSpeakMode(raw: unknown): MeetingSpeakMode {
  if (raw === 'off' || raw === 'called' || raw === 'free') return raw
  if (raw === true) return 'free'
  return 'off'
}

export function meetingAssistantName(meeting: Pick<Meeting, 'name'> | null | undefined): string {
  const n = meeting?.name?.trim()
  return n ? n : DEFAULT_MEETING_NAME
}

export function normalizeMeeting(raw: unknown): Meeting | null {
  if (!isRec(raw)) return null
  const id = typeof raw.id === 'string' ? raw.id : ''
  const botId = typeof raw.bot_id === 'string' ? raw.bot_id : ''
  const state = typeof raw.state === 'string' && VALID_STATES.has(raw.state as MeetingState) ? (raw.state as MeetingState) : null
  if (!id || !botId || !state) return null
  const participants = typeof raw.participants === 'number' && Number.isFinite(raw.participants) ? raw.participants : null
  const listen = raw.listen === true
  const speak = normalizeSpeakMode(raw.speak)
  const name = typeof raw.name === 'string' && raw.name.trim() ? raw.name.trim() : undefined
  const met = typeof raw.met === 'boolean' ? raw.met : undefined
  const reconnecting = raw.reconnecting === true
  const joinedAt = typeof raw.joined_at === 'string' && raw.joined_at ? raw.joined_at : null
  const aloneUntil = typeof raw.alone_until === 'string' && raw.alone_until ? raw.alone_until : null
  const briefing = typeof raw.briefing === 'string' ? raw.briefing : undefined
  const endReason =
    typeof raw.end_reason === 'string' && raw.end_reason
      ? raw.end_reason
      : typeof raw.leave_reason === 'string' && raw.leave_reason
        ? raw.leave_reason
        : null
  let wishes: MeetingWish[] | undefined
  if (Array.isArray(raw.wishes)) {
    wishes = raw.wishes
      .map((item, idx): MeetingWish | null => {
        if (typeof item === 'string') {
          const text = item.trim()
          return text ? { id: `wish-${idx + 1}`, index: idx, text } : null
        }
        if (isRec(item) && typeof item.text === 'string' && item.text.trim()) {
          const wid = typeof item.id === 'string' && item.id ? item.id : `wish-${idx + 1}`
          const widx = typeof item.index === 'number' && Number.isInteger(item.index) && item.index >= 0 ? item.index : idx
          return { id: wid, index: widx, text: item.text }
        }
        return null
      })
      .filter((w): w is MeetingWish => w !== null)
  }
  let wishesHandled: number[] | undefined
  if (Array.isArray(raw.wishes_handled)) {
    const seen = new Set<number>()
    wishesHandled = []
    for (const v of raw.wishes_handled) {
      if (typeof v === 'number' && Number.isInteger(v) && v >= 0 && !seen.has(v)) {
        seen.add(v)
        wishesHandled.push(v)
      }
    }
  }
  let error: MeetingError | null | undefined
  if (isRec(raw.error)) {
    error = {
      code: typeof raw.error.code === 'string' ? raw.error.code : 'unknown',
      message: typeof raw.error.message === 'string' ? raw.error.message : '',
    }
  } else if (raw.error === null) {
    error = null
  }
  return {
    id,
    bot_id: botId,
    state,
    participants,
    listen,
    speak,
    ...(name !== undefined ? { name } : {}),
    ...(met !== undefined ? { met } : {}),
    ...(reconnecting ? { reconnecting: true } : {}),
    joined_at: joinedAt,
    alone_until: aloneUntil,
    ...(briefing !== undefined ? { briefing } : {}),
    ...(wishes !== undefined ? { wishes } : {}),
    ...(wishesHandled !== undefined ? { wishes_handled: wishesHandled } : {}),
    ...(error !== undefined ? { error } : {}),
    ...(endReason !== null ? { end_reason: endReason } : {}),
  }
}

export function normalizeCaption(raw: unknown): MeetingCaption | null {
  if (!isRec(raw)) return null
  const seq = typeof raw.seq === 'number' && Number.isFinite(raw.seq) ? raw.seq : null
  const who = raw.who === 'user' || raw.who === 'claude' ? raw.who : null
  const text = typeof raw.text === 'string' ? raw.text : ''
  const at = typeof raw.at === 'string' ? raw.at : new Date().toISOString()
  const unheard = raw.unheard === true
  if (seq === null || who === null || !text) return null
  return unheard ? { seq, who, text, at, unheard: true } : { seq, who, text, at }
}

export function isMeetingLive(state: MeetingState | null | undefined): boolean {
  return state === 'joining' || state === 'in_meeting' || state === 'leaving'
}

export function openWishesCount(meeting: Meeting | null | undefined): number {
  if (!meeting || !meeting.wishes || meeting.wishes.length === 0) return 0
  const handled = new Set(meeting.wishes_handled ?? [])
  let count = 0
  for (const w of meeting.wishes) {
    if (!handled.has(w.index)) count += 1
  }
  return count
}

export function meetingHadJoined(meeting: Meeting | null | undefined, captionCount = 0, joinedInSession = false): boolean {
  if (!meeting) return false
  return Boolean(joinedInSession || meeting.joined_at || meeting.alone_until || captionCount > 0 || (meeting.wishes?.length ?? 0) > 0)
}

export function isHttpsLink(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed) return false
  try {
    const u = new URL(trimmed)
    return u.protocol === 'https:' && Boolean(u.hostname)
  } catch {
    return false
  }
}
