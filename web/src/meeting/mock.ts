import { ApiError } from '../api/types'
import type { MeetingApiClient } from './api'
import {
  normalizeCaption,
  normalizeMeeting,
  type Meeting,
  type MeetingCaption,
} from './types'

type MeetingListener = (frame: { type: 'meeting'; data: Meeting } | { type: 'meeting_caption'; data: MeetingCaption }) => void

const listeners = new Set<MeetingListener>()
let current: Meeting | null = null
let captions: MeetingCaption[] = []
const timers = new Set<ReturnType<typeof setTimeout>>()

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

export function subscribeMockMeeting(fn: MeetingListener): () => void {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

export function resetMockMeeting(): void {
  clearTimers()
  current = null
  captions = []
}

export function pushMockMeetingState(m: Meeting | null, nextCaptions?: MeetingCaption[]): void {
  clearTimers()
  current = m ? normalizeMeeting(m) : null
  if (nextCaptions) {
    captions = nextCaptions.map(normalizeCaption).filter((c): c is MeetingCaption => c !== null)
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
