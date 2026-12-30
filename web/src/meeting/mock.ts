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
const slideMock = { armed: false, sharing: false, slide: 1 }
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
  slideMock.armed = false
  slideMock.sharing = false
  slideMock.slide = 1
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
  async slides(command, label) {
    if (!current?.slide_trial) {
      throw new ApiError(404, { error: 'not_found' }, '404')
    }
    switch (command) {
      case 'arm':
        slideMock.armed = true
        return true
      case 'share':
        if (label !== '分享畫面') return { ok: false, reason: 'not_found' }
        slideMock.armed = false
        slideMock.sharing = true
        return { ok: true }
      case 'next':
        if (slideMock.slide < 2) slideMock.slide++
        return true
      case 'previous':
        if (slideMock.slide > 1) slideMock.slide--
        return true
      case 'stop':
        slideMock.armed = false
        slideMock.sharing = false
        return true
      case 'state':
        return { sharing: slideMock.sharing, slide: slideMock.slide }
      case 'buttons':
        return ['分享畫面']
      default:
        return false
    }
  },
}
