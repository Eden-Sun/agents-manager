import { ApiError } from '../api/types'
import type { MeetingApiClient } from './api'
import {
  DEFAULT_MEETING_NAME,
  normalizeCaption,
  normalizeMeeting,
  type JoinMeetingInput,
  type Meeting,
  type MeetingCaption,
  type MeetingWish,
} from './types'

type MeetingListener = (frame: { type: 'meeting'; data: Meeting } | { type: 'meeting_caption'; data: MeetingCaption }) => void

const listeners = new Set<MeetingListener>()
let current: Meeting | null = null
let captions: MeetingCaption[] = []
let seq = 0
let seqId = 1
let clearedWishCount = 0
const timers = new Set<ReturnType<typeof setTimeout>>()

const MOCK_BRIEFING =
  '角色：專案顧問與技術助理，只回答問題與討論方案，不執行檔案修改、不派工、不對外送出。\n' +
  '目前進度：已完成語音通話與單次連線票證重構，正在確認下一階段的會議整合驗收條件。\n' +
  '專有名詞與人名：Robins Hub、WebSocket 單次票證、會前簡報、會後待辦。'

const MOCK_WISHES: MeetingWish[] = [
  { id: 'wish-1', index: 0, text: '補上會議離場倒數文案與測試' },
  { id: 'wish-2', index: 1, text: '整理今天討論的三個驗收項目並更新到專案文件' },
]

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
  clearedWishCount = 0
}

export function pushMockMeetingState(m: Meeting | null, nextCaptions?: MeetingCaption[]): void {
  clearTimers()
  clearedWishCount = 0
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
  async requestBriefing(botId) {
    clearTimers()
    const id = `mtg-${seqId++}`
    emitMeeting({
      id,
      bot_id: botId,
      state: 'briefing',
      participants: null,
      listen: false,
      speak: 'off',
      name: DEFAULT_MEETING_NAME,
      joined_at: null,
      alone_until: null,
      wishes_handled: [],
    })
    later(() => {
      if (!current || current.id !== id || current.state !== 'briefing') return
      emitMeeting({
        ...current,
        state: 'ready',
        briefing: MOCK_BRIEFING,
      })
    }, 350)
  },

  async join(botId, input: JoinMeetingInput) {
    if (!input.password.trim()) {
      throw new ApiError(400, { code: 'bad_password', message: '' }, '400')
    }
    if (!input.briefing.trim()) {
      throw new ApiError(400, { code: 'invalid_meeting', message: '' }, '400')
    }
    clearTimers()
    const id = current?.bot_id === botId && (current.state === 'briefing' || current.state === 'ready') ? current.id : `mtg-${seqId++}`
    captions = []
    seq = 0
    const joining: Meeting = {
      id,
      bot_id: botId,
      state: 'joining',
      participants: null,
      listen: false,
      speak: 'off',
      name: DEFAULT_MEETING_NAME,
      joined_at: null,
      alone_until: null,
      briefing: input.briefing,
      wishes_handled: [],
    }
    emitMeeting(joining)
    later(() => {
      if (!current || current.id !== id || current.state !== 'joining') return
      emitMeeting({
        ...current,
        state: 'in_meeting',
        participants: 2,
        listen: false,
        speak: 'off',
        joined_at: new Date().toISOString(),
        alone_until: null,
      })
      later(() => {
        if (!current || current.id !== id || current.state !== 'in_meeting') return
        emitCaption('user', '嗨 Claude，今天來核對一下會議頁面的驗收清單。')
        later(() => {
          if (!current || current.id !== id || current.state !== 'in_meeting') return
          emitCaption('claude', '收到，我只回答與記錄建議，不會改動檔案或派工。隨時可以開啟聽取與發言。')
        }, 450)
      }, 300)
    }, 400)
    return joining
  },

  async get() {
    return current ? { ...current } : null
  },

  async setGates(listen, speak) {
    if (!current || current.state !== 'in_meeting') return current
    if (current.alone_until) {
      throw new ApiError(409, { error: 'meeting_state' }, '409')
    }
    const id = current.id
    later(() => {
      if (!current || current.id !== id || current.state !== 'in_meeting' || current.alone_until) return
      emitMeeting({ ...current, listen, speak })
    }, 120)
    return current
  },

  async leave() {
    if (!current) return null
    clearTimers()
    const id = current.id
    const leaving: Meeting = { ...current, state: 'leaving', listen: false, speak: 'off', alone_until: null, reconnecting: false }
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
        wishes: MOCK_WISHES.map((w) => ({ ...w })),
        wishes_handled: [],
      })
    }, 300)
    return leaving
  },

  async captions(after) {
    return captions.filter((c) => c.seq > after)
  },

  async markWishesHandled(id, index) {
    if (!current || current.id !== id) return null
    const wishes = current.wishes ?? []
    const count = Math.max(wishes.length, clearedWishCount)
    if (count === 0 || (index === undefined && clearedWishCount > 0)) {
      throw new ApiError(409, { error: 'meeting_state' }, '409')
    }
    if (index !== undefined) {
      if (!Number.isInteger(index) || index < 0 || index >= count) {
        throw new ApiError(400, { error: 'invalid_meeting' }, '400')
      }
      if (clearedWishCount > 0 || (current.wishes_handled ?? []).includes(index)) {
        return { ...current }
      }
      const nextHandled = Array.from(new Set([...(current.wishes_handled ?? []), index])).sort((a, b) => a - b)
      const allDone = wishes.length > 0 && wishes.every((w) => nextHandled.includes(w.index))
      const updated: Meeting = allDone
        ? { ...current, wishes: [], wishes_handled: [] }
        : { ...current, wishes_handled: nextHandled }
      if (allDone) clearedWishCount = count
      emitMeeting(updated)
      return updated
    }
    clearedWishCount = count
    const updated: Meeting = { ...current, wishes: [], wishes_handled: [] }
    emitMeeting(updated)
    return updated
  },
}
