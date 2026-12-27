import { create } from 'zustand'
import { MOCK_MODE } from '../api'
import { ApiError } from '../api/types'
import { getMeetingApi } from './api'
import { subscribeMockMeeting } from './mock'
import { isMeetingLive, normalizeCaption, normalizeMeeting, type JoinMeetingInput, type Meeting, type MeetingCaption } from './types'

export interface MeetingStoreState {
  meeting: Meeting | null
  captions: MeetingCaption[]
  lastCaptionSeq: number
  sheetOpen: boolean
  setupBotId: string | null
  setupBotName: string | null
  pendingGate: { listen?: boolean; speak?: boolean } | null
  limitMinutes: number | null
  busy: boolean
  sentWishIds: Record<string, true>
  sendingWishId: string | null
  localErrorCode: string | null
  statusErrorCode: string | null
}

const INITIAL: MeetingStoreState = {
  meeting: null,
  captions: [],
  lastCaptionSeq: 0,
  sheetOpen: false,
  setupBotId: null,
  setupBotName: null,
  pendingGate: null,
  limitMinutes: null,
  busy: false,
  sentWishIds: {},
  sendingWishId: null,
  localErrorCode: null,
  statusErrorCode: null,
}

export const useMeetingStore = create<MeetingStoreState>(() => ({ ...INITIAL }))

function mergeCaptions(prev: MeetingCaption[], incoming: MeetingCaption[]): { captions: MeetingCaption[]; lastSeq: number } {
  if (incoming.length === 0) {
    return { captions: prev, lastSeq: prev.reduce((acc, c) => Math.max(acc, c.seq), 0) }
  }
  const bySeq = new Map<number, MeetingCaption>()
  for (const c of prev) bySeq.set(c.seq, c)
  for (const c of incoming) bySeq.set(c.seq, c)
  const merged = [...bySeq.values()].sort((a, b) => a.seq - b.seq)
  return { captions: merged, lastSeq: merged[merged.length - 1]?.seq ?? 0 }
}

function applyServerMeeting(next: Meeting | null): void {
  useMeetingStore.setState((s) => {
    if (!next) {
      if (s.setupBotId) return { meeting: null, pendingGate: null }
      return { ...INITIAL }
    }
    const sameId = s.meeting?.id === next.id
    const pendingGate =
      s.pendingGate &&
      ((s.pendingGate.listen === undefined || s.pendingGate.listen === next.listen) &&
        (s.pendingGate.speak === undefined || s.pendingGate.speak === next.speak))
        ? null
        : next.state !== 'in_meeting'
          ? null
          : s.pendingGate
    const openOnEnd =
      sameId && isMeetingLive(s.meeting?.state) && (next.state === 'ended' || next.state === 'failed')
        ? true
        : s.sheetOpen
    return {
      meeting: next,
      captions: sameId ? s.captions : [],
      lastCaptionSeq: sameId ? s.lastCaptionSeq : 0,
      pendingGate,
      limitMinutes: sameId ? s.limitMinutes : null,
      sentWishIds: sameId ? s.sentWishIds : {},
      sheetOpen: openOnEnd,
      localErrorCode: next.state === 'failed' ? null : s.localErrorCode,
      statusErrorCode: sameId && next.state === 'in_meeting' ? s.statusErrorCode : null,
    }
  })
}

export function handleMeetingFrame(frame: { type: string; data?: unknown }): boolean {
  if (frame.type === 'meeting') {
    applyServerMeeting(normalizeMeeting(frame.data))
    return true
  }
  if (frame.type === 'meeting_caption') {
    const cap = normalizeCaption(frame.data)
    if (cap) {
      useMeetingStore.setState((s) => {
        const merged = mergeCaptions(s.captions, [cap])
        return { captions: merged.captions, lastCaptionSeq: Math.max(s.lastCaptionSeq, merged.lastSeq) }
      })
    }
    return true
  }
  return false
}

if (MOCK_MODE) {
  subscribeMockMeeting((frame) => {
    handleMeetingFrame(frame)
  })
}

export async function syncMeetingFromServer(): Promise<void> {
  try {
    const serverMeeting = await getMeetingApi().get()
    applyServerMeeting(serverMeeting)
    if (serverMeeting && isMeetingLive(serverMeeting.state)) {
      const after = useMeetingStore.getState().lastCaptionSeq
      const extra = await getMeetingApi().captions(after)
      if (extra.length > 0) {
        useMeetingStore.setState((s) => {
          const merged = mergeCaptions(s.captions, extra)
          return { captions: merged.captions, lastCaptionSeq: Math.max(s.lastCaptionSeq, merged.lastSeq) }
        })
      }
    }
  } catch {
  }
}

function errorCodeOf(e: unknown, fallback: string): string {
  if (e instanceof ApiError) {
    const body = e.body as { code?: unknown; error?: unknown } | undefined
    if (typeof body?.code === 'string' && body.code) return body.code
    if (typeof body?.error === 'string' && body.error) return body.error
  }
  if (e && typeof e === 'object' && 'code' in e && typeof (e as { code?: unknown }).code === 'string') {
    const code = (e as { code: string }).code
    if (code) return code
  }
  return fallback
}

export function openMeetingSetup(botId: string, botName: string): void {
  const cur = useMeetingStore.getState()
  if (cur.meeting && (cur.meeting.state === 'ended' || cur.meeting.state === 'failed') && (cur.meeting.wishes?.length ?? 0) > 0) {
    useMeetingStore.setState({ sheetOpen: true, localErrorCode: null })
    return
  }
  if (cur.meeting && cur.meeting.bot_id === botId && isMeetingLive(cur.meeting.state)) {
    useMeetingStore.setState({ sheetOpen: true, setupBotId: botId, setupBotName: botName })
    return
  }
  useMeetingStore.setState({
    ...INITIAL,
    sheetOpen: true,
    setupBotId: botId,
    setupBotName: botName,
  })
  void getMeetingApi().requestBriefing(botId).catch((e: unknown) => {
    const code = errorCodeOf(e, 'briefing_failed')
    if (code === 'meeting_wishes_open') {
      useMeetingStore.setState({ localErrorCode: 'meeting_wishes_open' })
      return
    }
    useMeetingStore.setState((s) =>
      s.setupBotId === botId && (!s.meeting || s.meeting.state === 'briefing')
        ? {
            meeting: {
              id: s.meeting?.id ?? 'briefing-failed',
              bot_id: botId,
              state: 'ready',
              participants: null,
              listen: false,
              speak: false,
              ends_at: null,
              briefing: '',
              error: { code, message: '' },
            },
          }
        : {},
    )
  })
}

export async function openPendingWishesCard(): Promise<void> {
  useMeetingStore.setState({ localErrorCode: null, setupBotId: null, setupBotName: null })
  await syncMeetingFromServer()
  useMeetingStore.setState({ sheetOpen: true })
}

export function openMeetingSheet(): void {
  useMeetingStore.setState({ sheetOpen: true })
}

export function minimizeMeetingSheet(): void {
  const cur = useMeetingStore.getState()
  if (isMeetingLive(cur.meeting?.state)) {
    useMeetingStore.setState({ sheetOpen: false })
  } else {
    useMeetingStore.setState({ sheetOpen: false, setupBotId: null, setupBotName: null, localErrorCode: null })
  }
}

export async function joinMeetingAction(botId: string, input: JoinMeetingInput): Promise<boolean> {
  const clampedMinutes = Math.min(120, Math.max(5, Math.round(input.minutes || 30)))
  useMeetingStore.setState({ busy: true, localErrorCode: null, statusErrorCode: null })
  try {
    const m = await getMeetingApi().join(botId, { ...input, minutes: clampedMinutes })
    if (m) applyServerMeeting(m)
    useMeetingStore.setState({ busy: false, sheetOpen: true, limitMinutes: clampedMinutes })
    return true
  } catch (e) {
    useMeetingStore.setState({ busy: false, localErrorCode: errorCodeOf(e, '') })
    return false
  }
}

export async function toggleMeetingGate(which: 'listen' | 'speak'): Promise<void> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  if (!m || m.state !== 'in_meeting') return
  const nextListen = which === 'listen' ? !m.listen : m.listen
  const nextSpeak = which === 'speak' ? !m.speak : m.speak
  useMeetingStore.setState({ pendingGate: { listen: nextListen, speak: nextSpeak }, localErrorCode: null, statusErrorCode: null })
  try {
    const updated = await getMeetingApi().setGates(nextListen, nextSpeak)
    if (updated) applyServerMeeting(updated)
  } catch (e) {
    useMeetingStore.setState({ pendingGate: null, statusErrorCode: errorCodeOf(e, 'meeting_state') })
  }
}

export async function updateMeetingLimit(minutes: number): Promise<void> {
  const cur = useMeetingStore.getState()
  if (!cur.meeting || !isMeetingLive(cur.meeting.state)) return
  const clamped = Math.min(120, Math.max(5, Math.round(minutes)))
  useMeetingStore.setState({ statusErrorCode: null })
  try {
    const updated = await getMeetingApi().setLimit(clamped)
    if (updated) applyServerMeeting(updated)
    useMeetingStore.setState({ limitMinutes: clamped })
  } catch (e) {
    useMeetingStore.setState({ statusErrorCode: errorCodeOf(e, 'meeting_state') })
  }
}

export async function leaveMeetingAction(): Promise<void> {
  const cur = useMeetingStore.getState()
  if (!cur.meeting || !isMeetingLive(cur.meeting.state)) return
  useMeetingStore.setState({ busy: true, statusErrorCode: null })
  try {
    const updated = await getMeetingApi().leave()
    if (updated) applyServerMeeting(updated)
  } finally {
    useMeetingStore.setState({ busy: false })
  }
}

export async function markMeetingWishesHandled(): Promise<void> {
  const cur = useMeetingStore.getState()
  const id = cur.meeting?.id
  const hasWishes = (cur.meeting?.wishes?.length ?? 0) > 0
  useMeetingStore.setState({ busy: true })
  try {
    if (id && hasWishes) {
      await getMeetingApi().markWishesHandled(id)
    }
  } finally {
    useMeetingStore.setState({ ...INITIAL })
  }
}

export async function sendMeetingWishToBot(
  wishId: string,
  text: string,
  sendPrompt: (botId: string, text: string) => Promise<boolean>,
): Promise<boolean> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  const trimmed = text.trim()
  if (!m || !trimmed) return false
  useMeetingStore.setState({ sendingWishId: wishId })
  try {
    const ok = await sendPrompt(m.bot_id, trimmed)
    if (!ok) {
      useMeetingStore.setState({ sendingWishId: null })
      return false
    }
    const nextSent = { ...useMeetingStore.getState().sentWishIds, [wishId]: true as const }
    const allWishes = useMeetingStore.getState().meeting?.wishes ?? []
    const allDone = allWishes.length > 0 && allWishes.every((w) => nextSent[w.id])
    if (allDone) {
      await getMeetingApi().markWishesHandled(m.id).catch(() => {})
      useMeetingStore.setState({ ...INITIAL })
    } else {
      useMeetingStore.setState({ sentWishIds: nextSent, sendingWishId: null })
    }
    return true
  } catch {
    useMeetingStore.setState({ sendingWishId: null })
    return false
  }
}

export function resetMeetingStoreForTest(): void {
  useMeetingStore.setState({ ...INITIAL })
}
