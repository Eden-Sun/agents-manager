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
  if (!current.presentation) delete current.presentation
  if (!current.repeat_seq) delete current.repeat_seq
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
      const closes = (current.listen && !listen) || current.speak !== speak
      emitMeeting({ ...current, listen, speak, ...(closes ? { presentation: undefined, qa_until: null, follow_up_until: null, repeat_seq: undefined } : {}) })
    }, 120)
    return current
  },

  async setPresentation(action, qaSeconds = 180) {
    if (!current || current.state !== 'in_meeting' || !current.ready || (action !== 'end' && current.speak === 'off')) {
      throw new ApiError(409, { error: 'meeting_state' }, '409')
    }
    const id = current.id
    const qaUntil = action === 'qa' ? new Date(Date.now() + qaSeconds * 1000).toISOString() : null
    const presentation = action === 'start' ? 'presenting' : action === 'qa' ? 'qa' : undefined
    emitMeeting({ ...current, presentation, qa_until: qaUntil, follow_up_until: null })
    if (qaUntil) {
      later(() => {
        if (!current || current.id !== id || current.qa_until !== qaUntil) return
        emitMeeting({ ...current, presentation: undefined, qa_until: null })
      }, qaSeconds * 1000)
    }
    return current ? { ...current } : null
  },

  async repeat(seen, seq) {
    if (!current || current.id !== seen.id || current.state !== 'in_meeting' || !current.ready) {
      throw new ApiError(409, { error: 'meeting_state' }, '409')
    }
    if (current.speak === 'off') throw new ApiError(409, { error: 'repeat_speak_off' }, '409')
    if (current.repeat_seq) throw new ApiError(409, { error: 'repeat_waiting' }, '409')
    emitMeeting({ ...current, repeat_seq: seq })
    later(() => {
      if (current?.id === seen.id) emitMeeting({ ...current, repeat_seq: undefined })
    }, 4000)
    return { ...current }
  },

  async leave() {
    if (!current) return null
    clearTimers()
    const id = current.id
    const leaving: Meeting = { ...current, state: 'leaving', ready: false, listen: false, speak: 'off', alone_until: null, reconnecting: false, presentation: undefined, qa_until: null, follow_up_until: null, repeat_seq: undefined }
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
