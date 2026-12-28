export type MeetingState = 'joining' | 'in_meeting' | 'leaving' | 'ended' | 'failed'
export type MeetingSpeakMode = 'off' | 'called' | 'free'
export type MeetingRoleId = 'a' | 'b'

export interface MeetingRole {
  id: MeetingRoleId
  name: string
  style: string
}

export const DEFAULT_MEETING_NAME = '弱雞'
export const DEFAULT_MEETING_STYLE = '請用台灣的說法'
export const DEFAULT_MEETING_ROLES: [MeetingRole, MeetingRole] = [
  { id: 'a', name: '弱雞', style: '請用台灣的說法' },
  { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
]

export interface MeetingError {
  code: string
  message: string
}

export interface Meeting {
  id: string
  bot_id: string
  state: MeetingState
  ready: boolean
  participants: number | null
  listen: boolean
  speak: MeetingSpeakMode
  gate?: number
  name?: string
  met?: boolean
  reconnecting?: boolean
  joined_at: string | null
  alone_until: string | null
  error?: MeetingError | null
  end_reason?: string | null
}

export interface MeetingCaption {
  seq: number
  who: 'user' | 'claude'
  text: string
  at: string
  unheard?: boolean
  speaker?: string
}

export interface JoinMeetingInput {
  link: string
  password: string
  role?: MeetingRoleId
}

const VALID_STATES = new Set<MeetingState>(['joining', 'in_meeting', 'leaving', 'ended', 'failed'])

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
  const gate = typeof raw.gate === 'number' ? raw.gate : 0
  const name = typeof raw.name === 'string' && raw.name.trim() ? raw.name.trim() : undefined
  const met = typeof raw.met === 'boolean' ? raw.met : undefined
  const reconnecting = raw.reconnecting === true
  const joinedAt = typeof raw.joined_at === 'string' && raw.joined_at ? raw.joined_at : null
  const aloneUntil = typeof raw.alone_until === 'string' && raw.alone_until ? raw.alone_until : null
  const endReason =
    typeof raw.end_reason === 'string' && raw.end_reason
      ? raw.end_reason
      : typeof raw.leave_reason === 'string' && raw.leave_reason
        ? raw.leave_reason
        : null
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
    ready: raw.ready === true,
    participants,
    listen,
    speak,
    ...(gate ? { gate } : {}),
    ...(name !== undefined ? { name } : {}),
    ...(met !== undefined ? { met } : {}),
    ...(reconnecting ? { reconnecting: true } : {}),
    joined_at: joinedAt,
    alone_until: aloneUntil,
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
  const speaker = who === 'user' && typeof raw.speaker === 'string' && raw.speaker.trim() ? raw.speaker.trim() : undefined
  if (seq === null || who === null || !text) return null
  return { seq, who, text, at, ...(unheard ? { unheard: true } : {}), ...(speaker ? { speaker } : {}) }
}

export function isMeetingLive(state: MeetingState | null | undefined): boolean {
  return state === 'joining' || state === 'in_meeting' || state === 'leaving'
}

export function isMeetingPreparing(meeting: Meeting | null | undefined): boolean {
  return meeting?.state === 'joining' || (meeting?.state === 'in_meeting' && !meeting.ready)
}

export function meetingHadJoined(meeting: Meeting | null | undefined, captionCount = 0, joinedInSession = false): boolean {
  if (!meeting) return false
  return Boolean(joinedInSession || meeting.joined_at || meeting.alone_until || captionCount > 0)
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
