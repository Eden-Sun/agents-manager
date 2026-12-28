import { ApiError } from '../api/types'
import type { MeetingApiClient } from './api'
import { getMeetingSettingsApi } from './settingsApi'
import {
  DEFAULT_MEETING_NAME,
  isMeetingLive,
  normalizeCaption,
  normalizeMeeting,
  type JoinMeetingInput,
  type Meeting,
  type MeetingCaption,
} from './types'

type MeetingListener = (frame: { type: 'meeting'; data: Meeting } | { type: 'meeting_caption'; data: MeetingCaption }) => void

const listeners = new Set<MeetingListener>()
let current: Meeting | null = null
let captions: MeetingCaption[] = []
let seq = 0
let seqId = 1
const timers = new Set<ReturnType<typeof setTimeout>>()

const READY_MS = 900
const SLOW_READY_MS = 6000

function clearTimers(): void {
  for (const t of timers) clearTimeout(t)
  timers.clear()
}

function later(fn: () => void, ms: number): void {
  const id = setTimeout(() => {
    timers.delete(id)
    fn()
  }, ms)
  timers.add(id)
}

function emitMeeting(m: Meeting): void {
  current = { ...m }
  for (const fn of listeners) fn({ type: 'meeting', data: current })
}

function emitCaption(who: 'user' | 'claude', text: string): void {
  seq += 1
  const c: MeetingCaption = { seq, who, text, at: new Date().toISOString() }
  captions = [...captions, c]
  for (const fn of listeners) fn({ type: 'meeting_caption', data: c })
}

export function subscribeMockMeeting(fn: MeetingListener): () => void {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

export function resetMockMeeting(): void {
  clearTimers()
  current = null
  captions = []
  seq = 0
}

export function pushMockMeetingState(m: Meeting | null, nextCaptions?: MeetingCaption[]): void {
  clearTimers()
  current = m ? normalizeMeeting(m) : null
  if (nextCaptions) {
    captions = nextCaptions.map(normalizeCaption).filter((c): c is MeetingCaption => c !== null)
    seq = captions.reduce((acc, c) => Math.max(acc, c.seq), 0)
  }
  if (current) {
    for (const fn of listeners) fn({ type: 'meeting', data: current })
  }
  if (nextCaptions) {
    for (const c of captions) {
      for (const fn of listeners) fn({ type: 'meeting_caption', data: c })
    }
  }
}

export function setMockMeetingReconnecting(reconnecting: boolean): void {
  if (!current || current.state !== 'in_meeting') return
  emitMeeting({ ...current, reconnecting })
}

export const mockMeetingClient: MeetingApiClient = {
  async prepare() {},

  async join(botId, input: JoinMeetingInput) {
    if (!input.password.trim()) {
      throw new ApiError(400, { code: 'bad_password', message: '' }, '400')
    }
    clearTimers()
    const settings = await getMeetingSettingsApi().get().catch(() => null)
    const roleId = input.role === 'b' ? 'b' : 'a'
    const role = settings?.roles?.find((r) => r.id === roleId)
    const name = role?.name || settings?.name || DEFAULT_MEETING_NAME
    const id = `mtg-${seqId++}`
    captions = []
    seq = 0
    const joining: Meeting = {
      id,
      bot_id: botId,
      state: 'joining',
      ready: false,
      participants: null,
      listen: false,
      speak: 'off',
      name,
      joined_at: null,
      alone_until: null,
    }
    const step = (ms: number, fn: (now: Meeting) => void) =>
      later(() => {
        if (current?.id === id && isMeetingLive(current.state)) fn(current)
      }, ms)
    const fail = (now: Meeting, code: string) => {
      clearTimers()
      emitMeeting({ ...now, state: 'failed', ready: false, participants: null, listen: false, speak: 'off', alone_until: null, error: { code, message: '' } })
    }
    emitMeeting(joining)
    step(400, (now) => {
      if (input.link.includes('fail-page')) return fail(now, 'refused')
      emitMeeting({ ...now, state: 'in_meeting', participants: 2, met: true, joined_at: new Date().toISOString() })
    })
    const readyMs = input.link.includes('slow-ready') ? SLOW_READY_MS : READY_MS
    step(readyMs, (now) => {
      if (input.link.includes('fail-voice')) return fail(now, 'call_not_connected')
      emitMeeting({ ...now, ready: true })
    })
    step(readyMs + 300, () => emitCaption('user', `嗨${name}，今天來核對一下會議頁面的驗收清單。`))
    step(readyMs + 750, () => emitCaption('claude', '收到，我先把清單打開，核對完會直接更新。'))
    return joining
  },

  async get() {
    return current ? { ...current } : null
  },

  async setGates(listen, speak) {
    if (!current || current.state !== 'in_meeting') return current
    if (!current.ready) {
      throw new ApiError(409, { error: 'meeting_state' }, '409')
    }
    const id = current.id
    later(() => {
      if (!current || current.id !== id || current.state !== 'in_meeting') return
      emitMeeting({ ...current, listen, speak })
    }, 120)
    return current
  },

  async leave() {
    if (!current) return null
    clearTimers()
    const id = current.id
    const leaving: Meeting = { ...current, state: 'leaving', ready: false, listen: false, speak: 'off', alone_until: null, reconnecting: false }
    emitMeeting(leaving)
    later(() => {
      if (!current || current.id !== id) return
      emitMeeting({
        ...current,
        state: 'ended',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        end_reason: 'left_by_user',
      })
    }, 300)
    return leaving
  },

  async captions(after) {
    return captions.filter((c) => c.seq > after)
  },
}
